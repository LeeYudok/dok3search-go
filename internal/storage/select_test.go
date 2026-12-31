package storage

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// TestSelectDocumentsReadsBodiesAndReportsPackErrors: rebuild reads return
// metadata, the loader fills in bodies, and a damaged body pack is an error
// instead of documents with empty bodies.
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
	got, _ := st.SelectDocuments(func(d domain.Document) bool { return d.SourceID == "a" })
	load := st.BodyLoader()
	for i := range got {
		if got[i].Body != "" {
			t.Fatal("a persistent store must not return bodies here")
		}
		if err := load(&got[i]); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 20 || got[0].ID != "d00" || got[0].Body != "body 00" || got[19].Body != "body 38" {
		t.Fatalf("SelectDocuments = %d docs, first %+v", len(got), got[0])
	}
	pack := filepath.Join(dir, "documents_bodies.pack")
	info, err := os.Stat(pack)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(pack, info.Size()/2); err != nil {
		t.Fatal(err)
	}
	if err := st.BodyLoader()(&domain.Document{ID: "d39"}); err == nil {
		t.Fatal("BodyLoader must fail on a truncated body pack")
	}
	stash, err := st.NewBodyStash()
	if err != nil {
		t.Fatal(err)
	}
	defer stash.Close()
	if stash.Readable(domain.Document{ID: "d39"}) {
		t.Fatal("a damaged body must not be reported as readable")
	}
}
