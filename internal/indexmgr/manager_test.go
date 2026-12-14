package indexmgr

import (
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
