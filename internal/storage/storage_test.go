package storage

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func TestFileStoreRoundTripIntegrityAndClassification(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenFileStore(dir)
	if err != nil {
		t.Fatalf("OpenFileStore: %v", err)
	}

	raw := []byte("# Airgap Guide\n\nPure Go search.\n")
	doc := domain.Document{
		ID:       "doc-1",
		SourceID: "local-markdown",
		Source:   "local",
		Title:    "Airgap Guide",
		Summary:  "Pure Go search.",
		Category: "guide",
		Tag:      "go",
		Tags:     []string{"go"},
		Language: "markdown",
		Version:  "v1",
		AclScope: domain.PublicScope(),
		Body:     string(raw),
	}
	seq, err := st.UpsertDocument(doc, raw, "airgap.md")
	if err != nil || seq != 1 {
		t.Fatalf("UpsertDocument = (%d, %v)", seq, err)
	}

	// Reopen from disk and verify persistence + SHA-256 original check.
	st2, err := OpenFileStore(dir)
	if err != nil {
		t.Fatalf("reopen OpenFileStore: %v", err)
	}
	if st2.DocumentCount() != 1 || st2.CurrentSequence() != 1 {
		t.Fatalf("reopened count=%d seq=%d", st2.DocumentCount(), st2.CurrentSequence())
	}
	orig, err := st2.GetOriginal("doc-1")
	if err != nil || orig.Filename != "airgap.md" || string(orig.Bytes) != string(raw) {
		t.Fatalf("GetOriginal = %+v, %v", orig, err)
	}

	// Update classification without altering original bytes.
	newCat := "manual"
	cls, _, err := st2.UpdateClassification("doc-1", domain.UpdateClassificationRequest{Category: &newCat})
	if err != nil || cls.Category != "manual" || !cls.ManualLocked {
		t.Fatalf("UpdateClassification = %+v, %v", cls, err)
	}

	// Corrupt original blob and confirm integrity error.
	gotDoc, _ := st2.GetDocument("doc-1")
	blobPath := filepath.Join(dir, "originals", gotDoc.ContentHash[:2], gotDoc.ContentHash)
	if err := os.WriteFile(blobPath, []byte("tampered"), 0o644); err != nil {
		t.Fatalf("tamper blob: %v", err)
	}
	if _, err := st2.GetOriginal("doc-1"); !errors.Is(err, domain.ErrStorage) {
		t.Fatalf("expected ErrStorage on tampered blob, got %v", err)
	}
}
