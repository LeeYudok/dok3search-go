package storage

import (
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func bodyFiles(t *testing.T, dir string) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "documents_bodies*"))
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func wantBodies(t *testing.T, st *Store, want map[string]string) {
	t.Helper()
	if st.DocumentCount() != len(want) {
		t.Fatalf("%d documents, want %d", st.DocumentCount(), len(want))
	}
	for id, body := range want {
		if d, ok := st.GetDocument(id); !ok || d.Body != body {
			t.Fatalf("%s: body %q, %v; want %q", id, d.Body, ok, body)
		}
	}
	if st.BodiesDamaged() {
		t.Fatal("intact bodies are reported as damaged")
	}
}

// TestBodyPacksFollowUpdates: after any series of batches, single writes,
// deletions and failed batches, every body is the latest one, also after a
// restart, and the number of files stays small.
func TestBodyPacksFollowUpdates(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(1))
	want := map[string]string{}
	failure := errors.New("activation failed")
	for step := range 80 {
		switch op := rng.Intn(5); {
		case op == 0 && len(want) > 0: // delete one
			for id := range want {
				if _, _, err := st.DeleteDocument(id); err != nil {
					t.Fatal(err)
				}
				delete(want, id)
				break
			}
		case op == 1: // write one
			id, body := fmt.Sprintf("d%03d", rng.Intn(150)), fmt.Sprintf("single %d", step)
			if _, err := st.UpsertDocument(domain.Document{ID: id, Title: id, Body: body}, nil, ""); err != nil {
				t.Fatal(err)
			}
			want[id] = body
		default: // a batch that changes, adds and drops some; every fourth fails
			stash, err := st.NewBodyStash()
			if err != nil {
				t.Fatal(err)
			}
			next := map[string]string{}
			var docs []domain.Document
			for id, body := range want {
				if rng.Intn(20) == 0 {
					continue
				}
				d := domain.Document{ID: id, Title: id}
				stash.Keep(&d)
				docs = append(docs, d)
				next[id] = body
			}
			for i := range 1 + rng.Intn([]int{2, 60}[rng.Intn(2)]) {
				id, body := fmt.Sprintf("d%03d", rng.Intn(150)), fmt.Sprintf("batch %d/%d", step, i)
				if _, dup := next[id]; dup {
					continue
				}
				d := domain.Document{ID: id, Title: id, Body: body}
				if err := stash.Put(&d); err != nil {
					t.Fatal(err)
				}
				docs = append(docs, d)
				next[id] = body
			}
			fail := step%4 == 3
			_, err = st.ReplaceChanged(docs, stash.Changed(), stash.Load, nil, nil, func() error {
				if fail {
					return failure
				}
				return nil
			})
			stash.Close()
			if fail != errors.Is(err, failure) {
				t.Fatalf("step %d: %v", step, err)
			}
			if !fail {
				want = next
			}
		}
		wantBodies(t, st, want)
		if n := len(bodyFiles(t, dir)); n != len(st.packs) || n > 9 {
			t.Fatalf("step %d: %d files for %d packs", step, n, len(st.packs))
		}
		if step%7 == 0 {
			if st, err = OpenFileStore(dir); err != nil {
				t.Fatal(err)
			}
			wantBodies(t, st, want)
		}
	}
}

// A data directory of 0.4.1 is used as it is; files of a write that was not
// committed are removed and do not hide the stored bodies.
func TestBodyPacksOpenLegacyAndUncommitted(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var docs []domain.Document
	want := map[string]string{}
	for i := range 40 {
		id := fmt.Sprintf("d%02d", i)
		docs = append(docs, domain.Document{ID: id, Title: id, Body: "old " + id})
		want[id] = "old " + id
	}
	if _, err := st.ReplaceAllBatch(docs, nil, nil); err != nil {
		t.Fatal(err)
	}
	// Turn it into the old layout: one pack with a fixed name, no list.
	if err := os.Rename(st.packs[0].path, filepath.Join(dir, legacyBodyPack)); err != nil {
		t.Fatal(err)
	}
	raw, err := encodeMetaBytes(st.seq, st.ListDocumentMetas(), st.filenames, st.classifications, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := AtomicWrite(filepath.Join(dir, "documents_meta.json.gz"), raw); err != nil {
		t.Fatal(err)
	}
	stray := filepath.Join(dir, "documents_bodies-00000007.pack")
	if err := os.WriteFile(stray, []byte("interrupted"), 0o644); err != nil {
		t.Fatal(err)
	}
	if st, err = OpenFileStore(dir); err != nil {
		t.Fatal(err)
	}
	wantBodies(t, st, want)
	if files := bodyFiles(t, dir); len(files) != 1 {
		t.Fatalf("files %v, want the old pack only", files)
	}
	if _, err := st.UpsertDocument(domain.Document{ID: "d03", Title: "d03", Body: "new"}, nil, ""); err != nil {
		t.Fatal(err)
	}
	want["d03"] = "new"
	wantBodies(t, st, want)
	if st, err = OpenFileStore(dir); err != nil {
		t.Fatal(err)
	}
	wantBodies(t, st, want)
	if len(st.packs) != 2 {
		t.Fatalf("%d packs, want the old one and the change", len(st.packs))
	}
}

func TestGetDocumentDuringMerges(t *testing.T) {
	st, err := OpenFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	put := func(id, body string) {
		if _, err := st.UpsertDocument(domain.Document{ID: id, Title: id, Body: body}, nil, ""); err != nil {
			t.Error(err)
		}
	}
	put("fixed", "fixed body")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if d, ok := st.GetDocument("fixed"); !ok || d.Body != "fixed body" {
				t.Errorf("read %q, %v during a merge", d.Body, ok)
				return
			}
		}
	}()
	for i := range 60 {
		put(fmt.Sprintf("d%d", i), "x")
	}
	close(stop)
	wg.Wait()
}

func TestLargeReplaceIsSplit(t *testing.T) {
	old := maxPackDocs
	maxPackDocs = 30
	defer func() { maxPackDocs = old }()
	st, err := OpenFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var docs []domain.Document
	want := map[string]string{}
	for i := range 100 {
		id := fmt.Sprintf("d%03d", i)
		docs = append(docs, domain.Document{ID: id, Body: "body " + id})
		want[id] = "body " + id
	}
	if _, err := st.ReplaceAllBatch(docs, nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(st.packs) != 4 {
		t.Fatalf("%d packs, want 4", len(st.packs))
	}
	wantBodies(t, st, want)
}
