package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/indexmgr"
	"github.com/LeeYudok/dok3search-go/internal/parser"
	"github.com/LeeYudok/dok3search-go/internal/search"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

// TestSourceSyncCarriesOverUnscannedDocuments guards a regression found by the
// shared conformance suite: registering a second source and running a
// source-scoped incremental job rebuilt the index from that source alone,
// dropping the unchanged default source and documents written through
// PUT /api/v1/documents.
func TestSourceSyncCarriesOverUnscannedDocuments(t *testing.T) {
	mainDir := t.TempDir()
	extraDir := t.TempDir()
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(mainDir, "a.md"), []byte("# Alpha\n\nalphaword\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extraDir, "util.js"), []byte("function extraword() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	eng := analyzer.NewBuiltinEngine()
	st, err := storage.OpenFileStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	mgr, _, err := indexmgr.OpenManager(dataDir, eng, st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	svc := search.NewService(mgr.Index(), st)
	rt := newAdminRuntime(svc, mgr, parser.NewRegistry(), dataDir, mainDir, 0, nil)
	if _, err := rt.SyncAll("startup", domain.IndexJobFull); err != nil {
		t.Fatal(err)
	}
	scope, err := domain.TryInternalScope("security")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.UpsertDocument("memo", domain.UpsertDocumentRequest{Title: "Memo", Body: "# Memo\n\nmemoword\n", AclScope: &scope}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.CreateSource(domain.CreateSourceRequest{SourceID: "extra", Path: extraDir}); err != nil {
		t.Fatal(err)
	}
	only := "extra"
	rec, err := rt.TriggerIndexJob(domain.TriggerIndexJobRequest{SourceID: &only})
	if err != nil {
		t.Fatal(err)
	}
	if rec.SourceID == nil || *rec.SourceID != "extra" {
		t.Fatalf("job record should name its source, got %+v", rec.SourceID)
	}

	for _, id := range []string{"local-markdown:a.md", "memo", "extra:util.js"} {
		if _, ok := st.GetDocument(id); !ok {
			t.Fatalf("document %s missing after source-scoped sync", id)
		}
	}
	if got := mgr.Index().DocCount(); got != 3 {
		t.Fatalf("index doc count = %d, want 3", got)
	}

	// Deleting a source drops its documents on the next rebuild.
	if err := rt.DeleteSource("extra"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainDir, "b.md"), []byte("# Beta\n\nbetaword\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SyncAll("test", domain.IndexJobIncremental); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.GetDocument("extra:util.js"); ok {
		t.Fatal("deleted source's document should be dropped")
	}
	if _, ok := st.GetDocument("memo"); !ok {
		t.Fatal("API document should survive a rebuild")
	}
}
