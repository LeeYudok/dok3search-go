package storage

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// TestBodyStash: a job stores one new and one unchanged document without
// holding their text, and removes its temporary file.
func TestBodyStash(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	md := "# old"
	old := domain.Document{ID: "old", Title: "old", Body: "old body", Markdown: &md, AclScope: domain.PublicScope(),
		Sections: []domain.DocumentSection{{SectionID: "a", Heading: "h", Anchor: "x", Order: 1, LineStart: 2, LineEnd: 3, Body: "s"}}}
	replaced := domain.Document{ID: "new", Title: "new", Body: "stale body", AclScope: domain.PublicScope()}
	if _, err := st.ReplaceAllBatch([]domain.Document{old, replaced}, nil, nil); err != nil {
		t.Fatal(err)
	}

	stash, err := st.NewBodyStash()
	if err != nil {
		t.Fatal(err)
	}
	// An empty new text must win over the stored one.
	fresh := domain.Document{ID: "new", Title: "new", AclScope: domain.PublicScope()}
	if err := stash.Put(&fresh); err != nil {
		t.Fatal(err)
	}
	third := domain.Document{ID: "third", Title: "third", Body: "third body", AclScope: domain.PublicScope()}
	if err := stash.Put(&third); err != nil {
		t.Fatal(err)
	}
	if third.Body != "" {
		t.Fatal("Put must release the text")
	}
	kept, _ := st.SelectDocuments(func(d domain.Document) bool { return d.ID == "old" })
	stash.Keep(&kept[0])
	if _, err := st.ReplaceAllLoaded(append(kept, fresh, third), stash.Load, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	stash.Close()

	again, err := OpenFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for id, body := range map[string]string{"old": "old body", "new": "", "third": "third body"} {
		if d, ok := again.GetDocument(id); !ok || d.Body != body {
			t.Errorf("%s: body = %q, %v; want %q", id, d.Body, ok, body)
		}
	}
	if d, _ := again.GetDocument("old"); d.Markdown == nil || *d.Markdown != md || !reflect.DeepEqual(d.Sections, old.Sections) {
		t.Errorf("unchanged document lost its Markdown or sections: %+v", d)
	}
	if o, err := again.GetOriginal("third"); err != nil || string(o.Bytes) != "third body" {
		t.Errorf("original of a document without a source file: %+v %v", o, err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp.") {
			t.Errorf("temporary file left: %s", e.Name())
		}
	}
}

// TestUpsertKeepsOtherBodies: rewriting the pack for one document keeps the
// others, and a damaged pack fails instead of dropping their text.
func TestUpsertKeepsOtherBodies(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b", "a"} {
		if _, err := st.UpsertDocument(domain.Document{ID: id, Title: id, Body: "body " + id, AclScope: domain.PublicScope()}, nil, ""); err != nil {
			t.Fatal(err)
		}
	}
	if d, _ := st.GetDocument("b"); d.Body != "body b" {
		t.Fatalf("b = %q", d.Body)
	}
	pack := st.packs[0]
	info, err := os.Stat(pack.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(pack.path, 40); err != nil {
		t.Fatal(err)
	}
	// The damaged pack is left alone as long as nothing has to be merged.
	failed := false
	for _, id := range []string{"c", "d", "e"} {
		if _, err := st.UpsertDocument(domain.Document{ID: id, Title: id, Body: "body " + id, AclScope: domain.PublicScope()}, nil, ""); err != nil {
			failed = true
			break
		}
	}
	if !failed {
		t.Fatal("an unreadable pack was merged into one with empty bodies")
	}
	if now, err := os.Stat(pack.path); err != nil || now.Size() != 40 || info.Size() <= 40 {
		t.Fatalf("the damaged pack was replaced: %v %v", now, err)
	}
	if !st.BodiesDamaged() {
		t.Fatal("the store did not notice the damage")
	}
}
