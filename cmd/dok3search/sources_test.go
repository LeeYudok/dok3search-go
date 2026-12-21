package main

import (
	"fmt"
	"os"
	"os/exec"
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

// TestRelationalIncrementalKeepsExistingRows: an incremental DB sync only
// returns rows past the cursor; the source's earlier rows must stay, and a
// small batch limit must still collect every row.
func TestRelationalIncrementalKeepsExistingRows(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("sqlite3 not installed")
	}
	db := filepath.Join(t.TempDir(), "kb.db")
	sql := func(q string) {
		t.Helper()
		if out, err := exec.Command("sqlite3", db, q).CombinedOutput(); err != nil {
			t.Fatalf("sqlite3 %q: %v %s", q, err, out)
		}
	}
	sql("CREATE TABLE kb(id INTEGER PRIMARY KEY, title TEXT, body TEXT);")
	for i := 1; i <= 5; i++ {
		sql(fmt.Sprintf("INSERT INTO kb VALUES(%d,'t%d','row body %d');", i, i, i))
	}
	rt, svc := openRuntime(t, t.TempDir())
	src, err := rt.CreateSource(domain.CreateSourceRequest{SourceID: "kb", Kind: domain.SourceSqlite, Path: db,
		Relational: &domain.RelationalSourceOptions{SelectQuery: "SELECT id, title, body FROM kb", IDColumn: "id",
			TitleColumn: "title", BodyColumn: "body", CursorMode: "integer_pk", CursorColumn: "id", BatchLimit: 2}})
	if err != nil {
		t.Fatal(err)
	}
	if src.DocumentCount != 5 {
		t.Fatalf("register collected %d rows, want 5 (batch limit 2 must page)", src.DocumentCount)
	}
	if _, err := rt.SyncAll("periodic", domain.IndexJobIncremental); err != nil {
		t.Fatal(err)
	}
	if got := sourceCounts(svc)["kb"]; got != 5 {
		t.Fatalf("unchanged incremental sync left %d rows, want 5", got)
	}
	sql("INSERT INTO kb VALUES(6,'t6','row body 6');")
	if _, err := rt.SyncAll("periodic", domain.IndexJobIncremental); err != nil {
		t.Fatal(err)
	}
	if got := sourceCounts(svc)["kb"]; got != 6 {
		t.Fatalf("incremental sync with one new row left %d rows, want 6", got)
	}
	if _, err := rt.SyncAll("manual", domain.IndexJobFull); err != nil {
		t.Fatal(err)
	}
	if got := sourceCounts(svc)["kb"]; got != 6 || svc.Index().DocCount() != 6 {
		t.Fatalf("full sync: store %d index %d, want 6", got, svc.Index().DocCount())
	}

	// A full sync of an empty table resets the cursor, so rows inserted
	// later with lower keys are still collected.
	sql("DELETE FROM kb;")
	if _, err := rt.SyncAll("manual", domain.IndexJobFull); err != nil {
		t.Fatal(err)
	}
	if got := sourceCounts(svc)["kb"]; got != 0 {
		t.Fatalf("full sync of an empty table left %d rows", got)
	}
	sql("INSERT INTO kb VALUES(1,'t1','row body 1'),(2,'t2','row body 2');")
	if _, err := rt.SyncAll("periodic", domain.IndexJobIncremental); err != nil {
		t.Fatal(err)
	}
	if got := sourceCounts(svc)["kb"]; got != 2 {
		t.Fatalf("rows re-inserted after an empty full sync: %d, want 2", got)
	}
}

// TestRelationalStalledCursorFails: when more rows remain but the cursor
// cannot advance, the job fails instead of indexing a partial source.
func TestRelationalStalledCursorFails(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("sqlite3 not installed")
	}
	db := filepath.Join(t.TempDir(), "kb.db")
	if out, err := exec.Command("sqlite3", db, "CREATE TABLE kb(id INTEGER PRIMARY KEY, k TEXT, title TEXT, body TEXT); INSERT INTO kb VALUES(1,'x','a','b'),(2,'y','c','d'),(3,'z','e','f');").CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v %s", err, out)
	}
	rt, svc := openRuntime(t, t.TempDir())
	_, err := rt.CreateSource(domain.CreateSourceRequest{SourceID: "kb", Kind: domain.SourceSqlite, Path: db,
		Relational: &domain.RelationalSourceOptions{SelectQuery: "SELECT id, k, title, body FROM kb", IDColumn: "id",
			TitleColumn: "title", BodyColumn: "body", CursorMode: "integer_pk", CursorColumn: "k", BatchLimit: 1}})
	if err == nil {
		t.Fatal("non-integer cursor values with more rows must fail the registration")
	}
	if got := sourceCounts(svc)["kb"]; got != 0 {
		t.Fatalf("failed registration indexed %d rows", got)
	}
	if len(rt.ListSources()) != 0 {
		t.Fatalf("failed registration stayed registered: %+v", rt.ListSources())
	}
}

// TestDocumentCountFollowsAPIWrites: document_count includes API documents
// that carry a source's ID and follows their writes.
func TestDocumentCountFollowsAPIWrites(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"web/a.jsp": "<% a %>"})
	rt, _ := openRuntime(t, t.TempDir())
	if _, err := rt.CreateSource(domain.CreateSourceRequest{SourceID: "pt", Path: dir}); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		for _, s := range rt.ListSources() {
			if s.SourceID == "pt" {
				return s.DocumentCount
			}
		}
		return -1
	}
	if _, err := rt.UpsertDocument("note", domain.UpsertDocumentRequest{Title: "n", Body: "b", SourceID: "pt"}); err != nil {
		t.Fatal(err)
	}
	if count() != 2 {
		t.Fatalf("after API upsert document_count = %d, want 2", count())
	}
	if _, err := rt.DeleteDocument("note"); err != nil {
		t.Fatal(err)
	}
	if count() != 1 {
		t.Fatalf("after API delete document_count = %d, want 1", count())
	}
}

// failRegistryWrites makes writes of the named registry file fail until the
// test ends.
func failRegistryWrites(t *testing.T, name string) {
	t.Helper()
	orig := writeRegistryFile
	writeRegistryFile = func(path string, raw []byte) error {
		if filepath.Base(path) == name {
			return fmt.Errorf("injected write failure: %s", name)
		}
		return orig(path, raw)
	}
	t.Cleanup(func() { writeRegistryFile = orig })
}

// TestRegistryWriteFailureKeepsServedState: when the registry cannot be
// saved after the new generation is active, the in-memory registry keeps
// matching what is served, and a source that comes back without documents
// (restart with the old registry) is read again in full.
func TestRegistryWriteFailureKeepsServedState(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("sqlite3 not installed")
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"web/a.jsp": "<% a %>", "web/b.jsp": "<% b %>"})
	db := filepath.Join(t.TempDir(), "kb.db")
	if out, err := exec.Command("sqlite3", db, "CREATE TABLE kb(id INTEGER PRIMARY KEY, title TEXT, body TEXT); INSERT INTO kb VALUES(1,'a','x'),(2,'b','y'),(3,'c','z');").CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v %s", err, out)
	}
	data := t.TempDir()
	rt, svc := openRuntime(t, data)
	if _, err := rt.CreateSource(domain.CreateSourceRequest{SourceID: "pt", Path: dir}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.CreateSource(domain.CreateSourceRequest{SourceID: "kb", Kind: domain.SourceSqlite, Path: db,
		Relational: &domain.RelationalSourceOptions{SelectQuery: "SELECT id, title, body FROM kb", IDColumn: "id",
			TitleColumn: "title", BodyColumn: "body", CursorMode: "integer_pk", CursorColumn: "id"}}); err != nil {
		t.Fatal(err)
	}
	registered := func() map[string]bool {
		m := map[string]bool{}
		for _, s := range rt.ListSources() {
			m[s.SourceID] = true
		}
		return m
	}

	// Registration whose registry write fails: the documents are served, so
	// the source stays registered in memory.
	dir2 := t.TempDir()
	writeFiles(t, dir2, map[string]string{"x.jsp": "<% x %>"})
	failRegistryWrites(t, "sources.json")
	if _, err := rt.CreateSource(domain.CreateSourceRequest{SourceID: "bt", Path: dir2}); err == nil {
		t.Fatal("registration must report the failed registry write")
	}
	if !registered()["bt"] || sourceCounts(svc)["bt"] != 1 {
		t.Fatalf("served bt docs %d, registered %v: memory must match the served index", sourceCounts(svc)["bt"], registered())
	}

	// Deletion whose registry write fails: the deletion stands in memory.
	// For kb the cursor file write fails, so the old cursor stays on disk.
	for _, id := range []string{"pt", "kb"} {
		if id == "kb" {
			failRegistryWrites(t, "source_cursors.json")
		}
		if err := rt.DeleteSource(id); err == nil {
			t.Fatalf("deleting %s must report the failed registry write", id)
		}
		if registered()[id] || sourceCounts(svc)[id] != 0 {
			t.Fatalf("after failed save of deleting %s: registered %v, docs %d", id, registered(), sourceCounts(svc)[id])
		}
	}

	// A restart reads the old sources.json, which still lists pt and kb (kb
	// with its old cursor) but their documents are gone; the next sync reads
	// them again in full. bt is not listed, so its documents are dropped.
	writeRegistryFile = storage.AtomicWrite
	rt2, svc2 := openRuntime(t, data)
	if !registered2(rt2)["pt"] || !registered2(rt2)["kb"] {
		t.Fatalf("restart registry: %v", registered2(rt2))
	}
	if _, err := rt2.SyncAll("periodic", domain.IndexJobIncremental); err != nil {
		t.Fatal(err)
	}
	if got := sourceCounts(svc2); got["pt"] != 2 || got["kb"] != 3 || got["bt"] != 0 {
		t.Fatalf("sources restored after restart: %v, want pt 2 kb 3 bt 0", got)
	}
}

func registered2(rt *adminRuntime) map[string]bool {
	m := map[string]bool{}
	for _, s := range rt.ListSources() {
		m[s.SourceID] = true
	}
	return m
}
