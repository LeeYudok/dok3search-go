package indexmgr

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

func hits(m *Manager, q string) int {
	req := domain.DefaultSearchRequest()
	req.Query = q
	return m.Index().Search(domain.AnonymousPublic(), req).TotalHits
}

// TestUpdatesShareSegments: single changes reuse the big segment, whose
// directory survives while any generation uses it; a restart and a rollback
// work, and a store that moved on without the index forces a full build.
func TestUpdatesShareSegments(t *testing.T) {
	dir, eng := t.TempDir(), analyzer.NewBuiltinEngine()
	st, err := storage.OpenFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	doc := func(id, body string) domain.Document {
		return domain.Document{ID: id, SourceID: "s", Source: "s", Title: id, Body: body, AclScope: domain.PublicScope()}
	}
	var docs []domain.Document
	for i := range 60 {
		docs = append(docs, doc(fmt.Sprintf("d%02d", i), "common text"))
	}
	if _, err := st.ReplaceAllBatch(docs, nil, nil); err != nil {
		t.Fatal(err)
	}
	m, _, err := OpenManager(dir, eng, st)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { m.Close() }()
	first, err := m.RebuildAndActivate()
	if err != nil {
		t.Fatal(err)
	}
	put := func(id, body string) GenerationRecord {
		t.Helper()
		base := st.CurrentSequence()
		if _, err := st.UpsertDocument(doc(id, body), nil, ""); err != nil {
			t.Fatal(err)
		}
		rec, err := m.UpdateAndActivate(map[string]bool{id: true}, base)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	big := filepath.Join(m.root, first.GenerationID)
	words := []string{"apricot", "bulldozer", "cathedral", "dynamite", "elephant", "festival", "guillotine", "harmonica"}
	var last GenerationRecord
	for i := range 8 {
		last = put("d05", words[i])
		if hits(m, words[i]) != 1 || hits(m, "common") != 59 || i > 0 && hits(m, words[i-1]) != 0 {
			t.Fatalf("update %d is not served", i)
		}
		if _, err := os.Stat(filepath.Join(big, "index.dok3")); err != nil {
			t.Fatalf("update %d: the shared segment is gone: %v", i, err)
		}
		if fi, err := os.Stat(filepath.Join(m.root, last.GenerationID, "index.dok3")); err != nil || fi.Size() > 20_000 {
			t.Fatalf("update %d wrote a big segment: %v %v", i, fi, err)
		}
	}
	if _, kept := m.state.Generations[first.GenerationID]; kept {
		t.Fatal("the test must retire the first generation")
	}
	// Three generations are kept, plus the directory of the shared segment.
	if entries, _ := filepath.Glob(filepath.Join(m.root, "gen-*")); len(entries) != 4 {
		t.Fatalf("directories %v, want 4", entries)
	}

	m.Close()
	m2, recovered, err := OpenManager(dir, eng, st)
	if err != nil || !recovered {
		t.Fatalf("restart: recovered=%v err=%v", recovered, err)
	}
	m = m2
	if hits(m, words[7]) != 1 || hits(m, "common") != 59 {
		t.Fatal("the updated generation was not recovered")
	}
	var previous string
	for id, rec := range m.state.Generations {
		if rec.Epoch == last.Epoch-1 {
			previous = id
		}
	}
	if err := m.Rollback(previous); err != nil {
		t.Fatal(err)
	}
	if hits(m, words[6]) != 1 || hits(m, words[7]) != 0 {
		t.Fatal("rollback does not serve the previous generation")
	}

	// The rolled-back index is behind the store: nothing may be reused.
	last = put("d06", "after rollback")
	if hits(m, words[7]) != 1 || hits(m, "rollback") != 1 || hits(m, "common") != 58 {
		t.Fatal("the update kept documents of an older store state")
	}
	if fi, err := os.Stat(filepath.Join(m.root, last.GenerationID, "index.dok3")); err != nil || fi.Size() < 5_000 {
		t.Fatalf("expected a full build: %v %v", fi, err)
	}
}
