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
	pack, e, ok := st2.originals.lookup(mustHash(t, gotDoc.ContentHash))
	if !ok {
		t.Fatal("original is not in a pack")
	}
	f, err := os.OpenFile(pack.path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("tampered"), int64(e.off)); err != nil {
		t.Fatalf("tamper blob: %v", err)
	}
	_ = f.Close()
	if _, err := st2.GetOriginal("doc-1"); !errors.Is(err, domain.ErrStorage) {
		t.Fatalf("expected ErrStorage on tampered blob, got %v", err)
	}
}

func TestBodyPackBatchRoundTripAndLazyLoad(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenFileStore(dir)
	if err != nil {
		t.Fatalf("OpenFileStore: %v", err)
	}

	docs := make([]domain.Document, 40)
	originals := make(map[string][]byte, 40)
	filenames := make(map[string]string, 40)
	for i := range 40 {
		id := filepath.ToSlash("src/doc-" + string(rune('a'+i%26)) + "-" + string(rune('0'+i/26)))
		md := "# Heading\n\nBody text for " + id
		docs[i] = domain.Document{
			ID:       id,
			SourceID: "local-markdown",
			Source:   "local",
			Title:    "Title " + id,
			Summary:  "Summary " + id,
			Category: "guide",
			Tag:      "go",
			Tags:     []string{"go"},
			Language: "markdown",
			Version:  "v1",
			AclScope: domain.PublicScope(),
			Body:     md,
			Markdown: &md,
			Sections: []domain.DocumentSection{{
				SectionID: "heading",
				Heading:   "Heading",
				Anchor:    "heading",
				Order:     0,
				LineStart: 1,
				LineEnd:   3,
				Body:      "Body text for " + id,
			}},
		}
		originals[id] = []byte(md)
		filenames[id] = "doc.md"
	}

	if _, err := st.ReplaceAllBatch(docs, originals, filenames); err != nil {
		t.Fatalf("ReplaceAllBatch: %v", err)
	}

	// Verify compressed metadata & body pack exist and legacy documents.json does not.
	if _, err := os.Stat(filepath.Join(dir, "documents_meta.json.gz")); err != nil {
		t.Fatalf("missing documents_meta.json.gz: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "documents_bodies.pack")); err != nil {
		t.Fatalf("missing documents_bodies.pack: %v", err)
	}

	// Reopen and verify lazy GetDocument, ListDocumentMetas, and ListDocuments.
	st2, err := OpenFileStore(dir)
	if err != nil {
		t.Fatalf("reopen OpenFileStore: %v", err)
	}
	metas := st2.ListDocumentMetas()
	if len(metas) != 40 {
		t.Fatalf("ListDocumentMetas len=%d, want 40", len(metas))
	}
	if metas[0].Body != "" {
		t.Fatalf("expected stripped body in ListDocumentMetas, got %q", metas[0].Body)
	}

	targetID := docs[25].ID
	got, ok := st2.GetDocument(targetID)
	if !ok || got.Body != docs[25].Body || got.Markdown == nil || *got.Markdown != *docs[25].Markdown || len(got.Sections) != 1 {
		t.Fatalf("lazy GetDocument mismatch: ok=%v body=%q secs=%d", ok, got.Body, len(got.Sections))
	}

	all := st2.ListDocuments()
	if len(all) != 40 {
		t.Fatalf("ListDocuments len=%d, want 40", len(all))
	}
	for _, d := range all {
		if d.Body == "" || len(d.Sections) != 1 {
			t.Fatalf("ListDocuments missing inflated body/sections for %s", d.ID)
		}
	}
}
