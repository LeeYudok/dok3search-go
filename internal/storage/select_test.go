package storage

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// TestSelectDocumentsReadsBodiesAndReportsPackErrors: rebuild reads return
// full bodies for the selected documents only, and a damaged body pack is an
// error instead of documents with empty bodies.
func TestSelectDocumentsReadsBodiesAndReportsPackErrors(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var docs []domain.Document
	for i := range 40 {
		docs = append(docs, domain.Document{
			ID: fmt.Sprintf("d%02d", i), SourceID: map[bool]string{true: "a", false: "b"}[i%2 == 0],
			Title: "t", Body: fmt.Sprintf("body %02d", i), AclScope: domain.PublicScope(),
		})
	}
	if _, err := st.ReplaceAllBatch(docs, nil, nil); err != nil {
		t.Fatal(err)
	}
	got, _, err := st.SelectDocuments(func(d domain.Document) bool { return d.SourceID == "a" })
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 20 || got[0].ID != "d00" || got[0].Body != "body 00" || got[19].Body != "body 38" {
		t.Fatalf("SelectDocuments = %d docs, first %+v", len(got), got[0])
	}
	if d, ok, err := st.GetDocumentStrict("d07"); err != nil || !ok || d.Body != "body 07" {
		t.Fatalf("GetDocumentStrict = %q %v %v", d.Body, ok, err)
	}

	pack := filepath.Join(dir, "documents_bodies.pack")
	info, err := os.Stat(pack)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(pack, info.Size()/2); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SelectDocuments(func(domain.Document) bool { return true }); err == nil {
		t.Fatal("SelectDocuments must fail on a truncated body pack")
	}
	if _, _, err := st.GetDocumentStrict("d39"); err == nil {
		t.Fatal("GetDocumentStrict must fail on a truncated body pack")
	}
}
