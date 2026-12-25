package storage

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func TestReplaceAllBatchAtomicRollbackOnJournalFailure(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenFileStore(dir)
	if err != nil {
		t.Fatalf("OpenFileStore: %v", err)
	}

	oldDoc := domain.Document{ID: "doc-old", Title: "Old", Body: "original body"}
	seq1, err := st.ReplaceAllBatch([]domain.Document{oldDoc}, nil, map[string]string{"doc-old": "old.md"})
	if err != nil {
		t.Fatalf("initial ReplaceAllBatch: %v", err)
	}

	// Replace journal.jsonl with a directory so appending the journal entry fails.
	journalPath := filepath.Join(dir, "journal.jsonl")
	_ = os.Remove(journalPath)
	if err := os.Mkdir(journalPath, 0o755); err != nil {
		t.Fatalf("mkdir journal.jsonl: %v", err)
	}

	newDoc := domain.Document{ID: "doc-new", Title: "New", Body: "new body"}
	if _, err := st.ReplaceAllBatch([]domain.Document{newDoc}, nil, map[string]string{"doc-new": "new.md"}); err == nil {
		t.Fatal("expected ReplaceAllBatch to fail when journal.jsonl is a directory")
	}

	if got := st.CurrentSequence(); got != seq1 {
		t.Fatalf("sequence changed on failure: got %d, want %d", got, seq1)
	}
	if _, ok := st.GetDocument("doc-new"); ok {
		t.Fatal("failed batch document leaked into in-memory store")
	}
	gotOld, ok := st.GetDocument("doc-old")
	if !ok || gotOld.Body != "original body" {
		t.Fatalf("in-memory old document corrupted: ok=%v body=%q", ok, gotOld.Body)
	}

	// Remove the obstructing directory and verify reopened disk state is intact.
	_ = os.Remove(journalPath)
	reopened, err := OpenFileStore(dir)
	if err != nil {
		t.Fatalf("reopen OpenFileStore: %v", err)
	}
	if _, ok := reopened.GetDocument("doc-new"); ok {
		t.Fatal("failed batch document persisted on disk")
	}
	gotDiskOld, ok := reopened.GetDocument("doc-old")
	if !ok || gotDiskOld.Body != "original body" {
		t.Fatalf("on-disk old document corrupted: ok=%v body=%q", ok, gotDiskOld.Body)
	}
}

func TestReplaceAllBatchAtomicRollbackOnMetaFailure(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenFileStore(dir)
	if err != nil {
		t.Fatalf("OpenFileStore: %v", err)
	}

	oldDoc := domain.Document{ID: "doc-old", Title: "Old", Body: "stable body"}
	seq1, err := st.ReplaceAllBatch([]domain.Document{oldDoc}, nil, map[string]string{"doc-old": "old.md"})
	if err != nil {
		t.Fatalf("initial ReplaceAllBatch: %v", err)
	}

	// Save original meta bytes, then replace documents_meta.json.gz with a directory
	// so renaming the new metadata fails after documents_bodies.pack was staged/renamed.
	metaPath := filepath.Join(dir, "documents_meta.json.gz")
	origMeta, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("read meta: %v", err)
	}
	if err := os.Remove(metaPath); err != nil {
		t.Fatalf("remove meta: %v", err)
	}
	if err := os.Mkdir(metaPath, 0o755); err != nil {
		t.Fatalf("mkdir meta: %v", err)
	}

	newDoc := domain.Document{ID: "doc-new", Title: "New", Body: "should rollback"}
	if _, err := st.ReplaceAllBatch([]domain.Document{newDoc}, nil, map[string]string{"doc-new": "new.md"}); err == nil {
		t.Fatal("expected ReplaceAllBatch to fail when documents_meta.json.gz is a directory")
	}

	if got := st.CurrentSequence(); got != seq1 {
		t.Fatalf("sequence changed on failure: got %d, want %d", got, seq1)
	}
	if _, ok := st.GetDocument("doc-new"); ok {
		t.Fatal("failed batch document leaked into in-memory store")
	}
	gotOld, ok := st.GetDocument("doc-old")
	if !ok || gotOld.Body != "stable body" {
		t.Fatalf("in-memory old document corrupted: ok=%v body=%q", ok, gotOld.Body)
	}

	// Restore original meta file and confirm documents_bodies.pack was also rolled back.
	_ = os.Remove(metaPath)
	if err := os.WriteFile(metaPath, origMeta, 0o644); err != nil {
		t.Fatalf("restore meta: %v", err)
	}
	reopened, err := OpenFileStore(dir)
	if err != nil {
		t.Fatalf("reopen OpenFileStore: %v", err)
	}
	gotDiskOld, ok := reopened.GetDocument("doc-old")
	if !ok || gotDiskOld.Body != "stable body" {
		t.Fatalf("on-disk body pack was not rolled back: ok=%v body=%q", ok, gotDiskOld.Body)
	}
}
