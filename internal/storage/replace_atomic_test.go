package storage

import (
	"errors"
	"fmt"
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
	// so renaming the new metadata fails after the new body pack was written.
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

	// Restore original meta file and confirm the old bodies are still in place.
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

func TestReplaceAllBatchAtomicRollbackOnBodyPackFailure(t *testing.T) {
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

	// A directory where the next pack goes makes its rename fail.
	packPath := filepath.Join(dir, fmt.Sprintf("documents_bodies-%08d.pack", st.nextPack))
	if err := os.Mkdir(packPath, 0o755); err != nil {
		t.Fatalf("mkdir pack: %v", err)
	}

	newDoc := domain.Document{ID: "doc-new", Title: "New", Body: "should fail"}
	if _, err := st.ReplaceAllBatch([]domain.Document{newDoc}, nil, map[string]string{"doc-new": "new.md"}); err == nil {
		t.Fatal("expected ReplaceAllBatch to fail when the body pack cannot be written")
	}

	if got := st.CurrentSequence(); got != seq1 {
		t.Fatalf("sequence changed on failure: got %d, want %d", got, seq1)
	}
	if _, ok := st.GetDocument("doc-new"); ok {
		t.Fatal("failed batch document leaked into in-memory store")
	}
	if _, ok := st.GetDocument("doc-old"); !ok {
		t.Fatal("in-memory old document missing after failure")
	}

	_ = os.Remove(packPath)
	gotOld, ok := st.GetDocument("doc-old")
	if !ok || gotOld.Body != "original body" {
		t.Fatalf("old document body corrupted: ok=%v body=%q", ok, gotOld.Body)
	}
	reopened, err := OpenFileStore(dir)
	if err != nil {
		t.Fatalf("reopen OpenFileStore: %v", err)
	}
	if reopened.CurrentSequence() != seq1 {
		t.Fatalf("reopened sequence changed: got %d, want %d", reopened.CurrentSequence(), seq1)
	}
	if _, ok := reopened.GetDocument("doc-new"); ok {
		t.Fatal("failed batch document persisted on disk")
	}
}

func TestReplaceAllBatchAtomicRollbackOnHookFailure(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenFileStore(dir)
	if err != nil {
		t.Fatalf("OpenFileStore: %v", err)
	}

	oldDoc := domain.Document{ID: "doc-old", Title: "Old", Body: "hook original"}
	seq1, err := st.ReplaceAllBatch([]domain.Document{oldDoc}, nil, map[string]string{"doc-old": "old.md"})
	if err != nil {
		t.Fatalf("initial ReplaceAllBatch: %v", err)
	}
	journalPath := filepath.Join(dir, "journal.jsonl")
	origJournal, err := os.ReadFile(journalPath)
	if err != nil {
		t.Fatalf("read journal: %v", err)
	}

	hookErr := errors.New("injected activation failure")
	newDoc := domain.Document{ID: "doc-new", Title: "New", Body: "should rollback"}
	if _, err := st.ReplaceAllBatchWithHook([]domain.Document{newDoc}, nil, map[string]string{"doc-new": "new.md"}, func() error {
		return hookErr
	}); !errors.Is(err, hookErr) {
		t.Fatalf("expected hook error, got %v", err)
	}

	if got := st.CurrentSequence(); got != seq1 {
		t.Fatalf("sequence changed on hook failure: got %d, want %d", got, seq1)
	}
	if _, ok := st.GetDocument("doc-new"); ok {
		t.Fatal("failed batch document leaked into in-memory store")
	}
	gotOld, ok := st.GetDocument("doc-old")
	if !ok || gotOld.Body != "hook original" {
		t.Fatalf("in-memory old document corrupted: ok=%v body=%q", ok, gotOld.Body)
	}
	afterJournal, err := os.ReadFile(journalPath)
	if err != nil {
		t.Fatalf("read journal after rollback: %v", err)
	}
	if string(afterJournal) != string(origJournal) {
		t.Fatalf("journal was not rolled back: got %q, want %q", string(afterJournal), string(origJournal))
	}

	reopened, err := OpenFileStore(dir)
	if err != nil {
		t.Fatalf("reopen OpenFileStore: %v", err)
	}
	if reopened.CurrentSequence() != seq1 {
		t.Fatalf("reopened sequence changed: got %d, want %d", reopened.CurrentSequence(), seq1)
	}
	if _, ok := reopened.GetDocument("doc-new"); ok {
		t.Fatal("failed batch document persisted on disk")
	}
	gotDiskOld, ok := reopened.GetDocument("doc-old")
	if !ok || gotDiskOld.Body != "hook original" {
		t.Fatalf("on-disk old document corrupted: ok=%v body=%q", ok, gotDiskOld.Body)
	}
}
