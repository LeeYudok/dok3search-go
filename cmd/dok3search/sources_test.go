package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/indexmgr"
	"github.com/LeeYudok/dok3search-go/internal/parser"
	"github.com/LeeYudok/dok3search-go/internal/search"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func openRuntime(t *testing.T, dataDir string) (*adminRuntime, *search.Service) {
	t.Helper()
	st, err := storage.OpenFileStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	mgr, _, err := indexmgr.OpenManager(dataDir, analyzer.NewBuiltinEngine(), st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	svc := search.NewService(mgr.Index(), st)
	return newAdminRuntime(svc, mgr, parser.NewRegistry(), dataDir, "", 0, nil), svc
}

func sourceCounts(svc *search.Service) map[string]int {
	out := map[string]int{}
	for _, d := range svc.Store().ListDocumentMetas() {
		out[d.SourceID]++
	}
	return out
}

// TestSourceLifecycleKeepsOtherDocuments covers the dok3search-rs source
// contract: register indexes at once (with opt-in xml), registering or
// reindexing one source keeps every other document, and delete drops only the
// deleted source.
func TestSourceLifecycleKeepsOtherDocuments(t *testing.T) {
	dataDir := t.TempDir()
	pt, bt := t.TempDir(), t.TempDir()
	// Neither tree has a file the scanner skips, so an unchanged source takes
	// the scan fast path that used to lose its documents.
	writeFiles(t, pt, map[string]string{
		"web/view/P_A_01_view.jsp":                 "<div>pt view CALLS_SVC</div>",
		"web/WEB-INF/svc/xml/WSVC.P_SVC_01.xml":    "<svc id=\"P_SVC_01\"/>",
		"web/WEB-INF/svc/xml/config/settings.yaml": "skipped: true",
	})
	writeFiles(t, bt, map[string]string{"web/biz/BT_B_01_biz.jsp": "<% bt biz %>"})
	rt, svc := openRuntime(t, dataDir)

	src, err := rt.CreateSource(domain.CreateSourceRequest{SourceID: "pt", Path: pt, ExtraExtensions: []string{" .XML ", "xml", "js"}})
	if err != nil {
		t.Fatal(err)
	}
	if src.DocumentCount != 2 || strings.Join(src.ExtraExtensions, ",") != "xml" {
		t.Fatalf("register pt = %+v, want 2 docs (jsp + xml) and extra_extensions [xml]", src)
	}
	files := svc.LookupFiles(domain.AnonymousPublic(), domain.FileBatchRequest{SvcIDs: []string{"P_SVC_01"}})
	if len(files.Files) != 1 || files.Files[0].Path != "web/WEB-INF/svc/xml/WSVC.P_SVC_01.xml" {
		t.Fatalf("xml not searchable right after register: %+v", files)
	}

	if _, err := rt.CreateSource(domain.CreateSourceRequest{SourceID: "bt", Path: bt}); err != nil {
		t.Fatal(err)
	}
	if got := sourceCounts(svc); got["pt"] != 2 || got["bt"] != 1 {
		t.Fatalf("after registering bt: %v, want pt 2 bt 1", got)
	}

	if _, err := rt.UpsertDocument("api-note", domain.UpsertDocumentRequest{Title: "note", Body: "api body"}); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, bt, map[string]string{"web/biz/BT_B_02_biz.jsp": "<% bt biz 2 %>"})
	id := "bt"
	rec, err := rt.TriggerIndexJob(domain.TriggerIndexJobRequest{SourceID: &id})
	if err != nil {
		t.Fatal(err)
	}
	if rec.SourceID == nil || *rec.SourceID != "bt" {
		t.Fatalf("job record must keep source_id: %+v", rec)
	}
	if got := sourceCounts(svc); got["pt"] != 2 || got["bt"] != 2 || got["api"] != 1 {
		t.Fatalf("after bt reindex: %v, want pt 2 bt 2 api 1", got)
	}
	missing := "nope"
	if _, err := rt.TriggerIndexJob(domain.TriggerIndexJobRequest{SourceID: &missing}); err == nil {
		t.Fatal("unknown source_id must fail")
	}

	// A periodic incremental sync where pt is unchanged (scan fast path) and
	// bt changed must still keep pt.
	writeFiles(t, bt, map[string]string{"web/biz/BT_B_03_biz.jsp": "<% bt biz 3 %>"})
	if _, err := rt.SyncAll("periodic", domain.IndexJobIncremental); err != nil {
		t.Fatal(err)
	}
	if got := sourceCounts(svc); got["pt"] != 2 || got["bt"] != 3 || got["api"] != 1 {
		t.Fatalf("after periodic sync: %v, want pt 2 bt 3 api 1", got)
	}
	for _, s := range rt.ListSources() {
		if want := map[string]int{"pt": 2, "bt": 3}[s.SourceID]; s.DocumentCount != want {
			t.Fatalf("source %s document_count = %d, want %d", s.SourceID, s.DocumentCount, want)
		}
	}

	if err := rt.DeleteSource("pt"); err != nil {
		t.Fatal(err)
	}
	if got := sourceCounts(svc); got["pt"] != 0 || got["bt"] != 3 || got["api"] != 1 {
		t.Fatalf("after deleting pt: %v, want pt 0 bt 3 api 1", got)
	}
	if svc.Index().DocCount() != 4 {
		t.Fatalf("index still serves %d docs, want 4", svc.Index().DocCount())
	}

	// A restart rebuilds from sources.json and must keep the same documents.
	if _, err := rt.SyncAll("startup", domain.IndexJobFull); err != nil {
		t.Fatal(err)
	}
	if got := sourceCounts(svc); got["bt"] != 3 || got["api"] != 1 || len(got) != 2 {
		t.Fatalf("after full sync: %v", got)
	}
}

func TestCreateSourceRejectsBadExtraExtensions(t *testing.T) {
	rt, _ := openRuntime(t, t.TempDir())
	dir := t.TempDir()
	seventeen := make([]string, maxExtraExtensions+1)
	for i := range seventeen {
		seventeen[i] = "xml"
	}
	for name, req := range map[string]domain.CreateSourceRequest{
		"unsupported": {SourceID: "a", Path: dir, ExtraExtensions: []string{"css"}},
		"not alnum":   {SourceID: "b", Path: dir, ExtraExtensions: []string{"x-ml"}},
		"too many":    {SourceID: "c", Path: dir, ExtraExtensions: seventeen},
		// A default extension must not slip through on a database source.
		"non local": {SourceID: "d", Kind: domain.SourceSqlite, ExtraExtensions: []string{"js"},
			Relational: &domain.RelationalSourceOptions{SelectQuery: "SELECT 1"}},
	} {
		if _, err := rt.CreateSource(req); err == nil {
			t.Errorf("%s: CreateSource(%+v) must fail", name, req.ExtraExtensions)
		}
	}
	sixteen := seventeen[:maxExtraExtensions]
	if _, err := rt.CreateSource(domain.CreateSourceRequest{SourceID: "ok", Path: dir, ExtraExtensions: sixteen}); err != nil {
		t.Fatalf("%d entries must pass: %v", maxExtraExtensions, err)
	}
	if len(rt.ListSources()) != 1 {
		t.Fatalf("rejected sources must not stay registered: %+v", rt.ListSources())
	}
}

// TestAPIDocumentsSurviveReindex: an API document survives a full rescan of
// a source with the same source_id, and document writes racing index jobs
// are never overwritten by a rebuild.
func TestAPIDocumentsSurviveReindex(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"web/a.jsp": "<% a %>"})
	rt, svc := openRuntime(t, t.TempDir())
	if _, err := rt.CreateSource(domain.CreateSourceRequest{SourceID: "pt", Path: dir}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.UpsertDocument("note", domain.UpsertDocumentRequest{Title: "note", Body: "api body", SourceID: "pt"}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SyncAll("manual", domain.IndexJobFull); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.Store().GetDocument("note"); !ok {
		t.Fatal("API document with source_id pt was dropped by a full pt rescan")
	}

	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, err := rt.UpsertDocument(fmt.Sprintf("race-%02d", i), domain.UpsertDocumentRequest{Title: "r", Body: "race body"}); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			writeFiles(t, dir, map[string]string{fmt.Sprintf("web/f%02d.jsp", i): "<% f %>"})
			if _, err := rt.SyncAll("periodic", domain.IndexJobIncremental); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if _, err := rt.SyncAll("periodic", domain.IndexJobIncremental); err != nil {
		t.Fatal(err)
	}
	if got := sourceCounts(svc); got["api"] != 12 || got["pt"] != 14 {
		t.Fatalf("after racing writes and syncs: %v, want api 12 pt 14 (13 files + note)", got)
	}
	if svc.Index().DocCount() != 26 {
		t.Fatalf("index serves %d docs, want 26", svc.Index().DocCount())
	}
}
