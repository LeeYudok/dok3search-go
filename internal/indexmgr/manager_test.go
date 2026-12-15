package indexmgr

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

func TestBlueGreenRebuildRecoveryAndRollback(t *testing.T) {
	dir := t.TempDir()
	eng := analyzer.NewBuiltinEngine()
	st, err := storage.OpenFileStore(dir)
	if err != nil {
		t.Fatalf("OpenFileStore: %v", err)
	}
	_, err = st.UpsertDocument(domain.Document{
		ID: "d1", SourceID: "local", Source: "local", Title: "Gen1",
		Category: "guide", Tag: "g1", Tags: []string{"g1"},
		Language: "markdown", Version: "v1", AclScope: domain.PublicScope(),
		Body: "first generation content",
	}, []byte("first generation content"), "d1.md")
	if err != nil {
		t.Fatalf("UpsertDocument: %v", err)
	}

	mgr, recovered, err := OpenManager(dir, eng, st)
	if err != nil || recovered {
		t.Fatalf("initial OpenManager: recovered=%v err=%v", recovered, err)
	}
	t.Cleanup(mgr.Close) // unmap before t.TempDir cleanup (required on Windows)
	gen1, err := mgr.RebuildAndActivate()
	if err != nil {
		t.Fatalf("RebuildAndActivate gen1: %v", err)
	}
	if mgr.Index().DocCount() != 1 {
		t.Fatalf("doc count = %d, want 1", mgr.Index().DocCount())
	}

	// Add second doc and activate gen2.
	_, err = st.UpsertDocument(domain.Document{
		ID: "d2", SourceID: "local", Source: "local", Title: "Gen2",
		Category: "guide", Tag: "g2", Tags: []string{"g2"},
		Language: "markdown", Version: "v1", AclScope: domain.PublicScope(),
		Body: "second generation content",
	}, []byte("second generation content"), "d2.md")
	if err != nil {
		t.Fatalf("UpsertDocument d2: %v", err)
	}
	gen2, err := mgr.RebuildAndActivate()
	if err != nil || gen2.GenerationID == gen1.GenerationID {
		t.Fatalf("RebuildAndActivate gen2 = %+v, %v", gen2, err)
	}
	if mgr.Index().DocCount() != 2 {
		t.Fatalf("doc count = %d, want 2", mgr.Index().DocCount())
	}

	// Reopen manager and verify crash/restart recovery of gen2.
	mgr2, recovered2, err := OpenManager(dir, eng, st)
	if err != nil || !recovered2 {
		t.Fatalf("restart OpenManager: recovered=%v err=%v", recovered2, err)
	}
	t.Cleanup(mgr2.Close)
	if mgr2.Index().DocCount() != 2 {
		t.Fatalf("recovered doc count = %d, want 2", mgr2.Index().DocCount())
	}

	// Rollback to gen1 and verify active doc count reverts to 1.
	if err := mgr2.Rollback(gen1.GenerationID); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if mgr2.Index().DocCount() != 1 {
		t.Fatalf("after rollback doc count = %d, want 1", mgr2.Index().DocCount())
	}
}

// TestOrphanGenerationDirsAreRemoved covers deletions that could not finish
// earlier (a segment still mapped on Windows, or a crash mid-build): directories
// the state no longer references are removed on the next rebuild and at startup.
func TestOrphanGenerationDirsAreRemoved(t *testing.T) {
	dir := t.TempDir()
	eng := analyzer.NewBuiltinEngine()
	st, err := storage.OpenFileStore(dir)
	if err != nil {
		t.Fatalf("OpenFileStore: %v", err)
	}
	if _, err := st.UpsertDocument(domain.Document{
		ID: "d1", SourceID: "local", Source: "local", Title: "Doc",
		Category: "guide", Tag: "g", Tags: []string{"g"},
		Language: "markdown", Version: "v1", AclScope: domain.PublicScope(),
		Body: "orphan cleanup content",
	}, []byte("orphan cleanup content"), "d1.md"); err != nil {
		t.Fatalf("UpsertDocument: %v", err)
	}
	mgr, _, err := OpenManager(dir, eng, st)
	if err != nil {
		t.Fatalf("OpenManager: %v", err)
	}
	t.Cleanup(mgr.Close)
	if _, err := mgr.RebuildAndActivate(); err != nil {
		t.Fatalf("RebuildAndActivate: %v", err)
	}

	genRoot := filepath.Join(dir, "generations")
	orphan := filepath.Join(genRoot, "gen-999999-1")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "index.dok3"), []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	notGeneration := filepath.Join(genRoot, "keep-me")
	if err := os.MkdirAll(notGeneration, 0o755); err != nil {
		t.Fatal(err)
	}

	// Startup with a trusted state removes it.
	mgr2, recovered, err := OpenManager(dir, eng, st)
	if err != nil || !recovered {
		t.Fatalf("reopen: recovered=%v err=%v", recovered, err)
	}
	t.Cleanup(mgr2.Close)
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphan generation dir still present after startup: %v", err)
	}
	if _, err := os.Stat(notGeneration); err != nil {
		t.Fatalf("non-generation dir must be left alone: %v", err)
	}

	// A rebuild removes one too.
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr2.RebuildAndActivate(); err != nil {
		t.Fatalf("RebuildAndActivate: %v", err)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphan generation dir still present after rebuild: %v", err)
	}
	if gen, _ := mgr2.ActiveGeneration(); gen == "" {
		t.Fatal("active generation lost")
	}
	if _, err := os.Stat(filepath.Join(genRoot, mustActive(t, mgr2), "index.dok3")); err != nil {
		t.Fatalf("active generation files removed: %v", err)
	}
}

func mustActive(t *testing.T, m *Manager) string {
	t.Helper()
	gen, _ := m.ActiveGeneration()
	return gen
}
