package storage

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func mustHash(t *testing.T, s string) origHash {
	t.Helper()
	h, ok := parseOrigHash(s)
	if !ok {
		t.Fatalf("bad hash %q", s)
	}
	return h
}

func openPacks(t *testing.T, dir string) *originalPacks {
	t.Helper()
	o, err := openOriginalPacks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func putBlob(t *testing.T, o *originalPacks, raw []byte) string {
	t.Helper()
	h := SHA256Hex(raw)
	if err := o.put(h, raw); err != nil {
		t.Fatal(err)
	}
	return h
}

func wantBlobs(t *testing.T, o *originalPacks, blobs map[string][]byte) {
	t.Helper()
	for h, want := range blobs {
		got, err := o.read(h)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("read(%s) = %d bytes, %v; want %d bytes", h, len(got), err, len(want))
		}
	}
}

func sampleBlobs(n int, seed int64) [][]byte {
	rng := rand.New(rand.NewSource(seed))
	out := [][]byte{}
	for i := range n {
		b := make([]byte, rng.Intn(3000))
		if i%2 == 0 {
			_, _ = rng.Read(b) // incompressible
		} else {
			b = bytes.Repeat([]byte(fmt.Sprintf("line %d-%d\n", seed, i)), 1+rng.Intn(200))
		}
		out = append(out, b)
	}
	return out
}

func packFiles(t *testing.T, dir string) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "pack-*.dok3"))
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func TestOriginalPacksRoundTripConcurrent(t *testing.T) {
	dir := t.TempDir()
	o := openPacks(t, dir)
	blobs := map[string][]byte{}
	list := append(sampleBlobs(200, 1), []byte{}, bytes.Repeat([]byte{7}, origMaxDeflate+1))
	for _, b := range list {
		blobs[SHA256Hex(b)] = b
	}
	var wg sync.WaitGroup
	for range 4 { // every worker stores the same blobs
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, b := range list {
				if err := o.put(SHA256Hex(b), b); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	if err := o.commit(); err != nil {
		t.Fatal(err)
	}
	wantBlobs(t, o, blobs)
	again := openPacks(t, dir)
	wantBlobs(t, again, blobs)
	if n := len(again.packs[0].entries); len(again.packs) != 1 || n != len(blobs) {
		t.Fatalf("packs=%d entries=%d, want 1 pack with %d", len(again.packs), n, len(blobs))
	}
}

// Single-document updates must not leave one file each, and readers must keep
// working while packs are merged under them.
func TestOriginalPacksMergeWhileReading(t *testing.T) {
	dir := t.TempDir()
	o := openPacks(t, dir)
	first := []byte("the first original")
	h := putBlob(t, o, first)
	if err := o.commit(); err != nil {
		t.Fatal(err)
	}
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
			if got, err := o.read(h); err != nil || !bytes.Equal(got, first) {
				t.Errorf("read during merge = %q, %v", got, err)
				return
			}
		}
	}()
	blobs := map[string][]byte{h: first}
	for _, b := range sampleBlobs(60, 2) {
		blobs[putBlob(t, o, b)] = b
		if err := o.commit(); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
	wantBlobs(t, o, blobs)
	o = openPacks(t, dir)
	wantBlobs(t, o, blobs)
	if n := len(packFiles(t, dir)); n > 12 {
		t.Fatalf("%d pack files after 61 commits", n)
	}
}

// Whatever was staged when the process died is gone, and nothing else is.
func TestOriginalPacksInterruptedBeforeCommit(t *testing.T) {
	dir := t.TempDir()
	o := openPacks(t, dir)
	kept := []byte("committed")
	blobs := map[string][]byte{putBlob(t, o, kept): kept}
	if err := o.commit(); err != nil {
		t.Fatal(err)
	}
	lost := putBlob(t, o, []byte("staged only"))
	if !o.has(lost) {
		t.Fatal("staged blob is unknown")
	}
	_ = o.file.Close() // the process ends here

	o = openPacks(t, dir)
	if o.has(lost) {
		t.Fatal("a blob that was never committed is reported as stored")
	}
	wantBlobs(t, o, blobs)
	if left, _ := filepath.Glob(filepath.Join(dir, ".pack.tmp.*")); len(left) > 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}

func TestOriginalPacksRecoverDamagedTable(t *testing.T) {
	for _, damage := range []string{"flip", "cut"} {
		dir := t.TempDir()
		o := openPacks(t, dir)
		blobs := map[string][]byte{}
		for _, b := range sampleBlobs(50, 3) {
			blobs[putBlob(t, o, b)] = b
		}
		if err := o.commit(); err != nil {
			t.Fatal(err)
		}
		p := o.packs[0]
		raw, err := os.ReadFile(p.path)
		if err != nil {
			t.Fatal(err)
		}
		if damage == "flip" {
			raw[p.dataEnd+5] ^= 0xff
		} else {
			raw = raw[:p.dataEnd+100]
		}
		if err := os.WriteFile(p.path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		o = openPacks(t, dir)
		wantBlobs(t, o, blobs)
		// The next commit that merges the pack writes a sound table again.
		for _, b := range sampleBlobs(200, 4) {
			blobs[putBlob(t, o, b)] = b
		}
		if err := o.commit(); err != nil {
			t.Fatal(err)
		}
		wantBlobs(t, openPacks(t, dir), blobs)
	}
}

// A merged pack that could not be deleted is removed at the next start.
func TestOriginalPacksDropLeftover(t *testing.T) {
	dir := t.TempDir()
	o := openPacks(t, dir)
	blobs := map[string][]byte{}
	a := []byte("a")
	blobs[putBlob(t, o, a)] = a
	if err := o.commit(); err != nil {
		t.Fatal(err)
	}
	old := o.packs[0].path
	raw, err := os.ReadFile(old)
	if err != nil {
		t.Fatal(err)
	}
	b := bytes.Repeat([]byte("b"), 500)
	blobs[putBlob(t, o, b)] = b
	if err := o.commit(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	o = openPacks(t, dir)
	if n := len(packFiles(t, dir)); n != 1 {
		t.Fatalf("%d pack files, want 1", n)
	}
	wantBlobs(t, o, blobs)
}

// Data written by 0.4.1 and earlier keeps working without a migration.
func TestOriginalsReadLooseFiles(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte("stored by an older version")
	h := SHA256Hex(raw)
	if err := AtomicWrite(filepath.Join(dir, "originals", h[:2], h), raw); err != nil {
		t.Fatal(err)
	}
	if got, err := st.PutOriginal(raw); err != nil || got != h {
		t.Fatalf("PutOriginal = %s, %v", got, err)
	}
	doc := domain.Document{ID: "d", Title: "t", Body: "parsed text", ContentHash: h, Assets: map[string]string{"a.png": h}}
	if _, err := st.ReplaceAllBatch([]domain.Document{doc}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if n := len(packFiles(t, filepath.Join(dir, "originals"))); n != 0 {
		t.Fatalf("an already stored blob was written again (%d packs)", n)
	}
	if o, err := st.GetOriginal("d"); err != nil || !bytes.Equal(o.Bytes, raw) {
		t.Fatalf("GetOriginal = %q, %v", o.Bytes, err)
	}
	if a, err := st.GetAsset("d", "a.png"); err != nil || !bytes.Equal(a.Bytes, raw) {
		t.Fatalf("GetAsset = %q, %v", a.Bytes, err)
	}
}

// The metadata must not be replaced when the originals could not be saved.
func TestReplaceAllStopsWhenOriginalsFail(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReplaceAllBatch([]domain.Document{{ID: "old", Body: "old"}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	h, err := st.PutOriginal([]byte("new"))
	if err != nil {
		t.Fatal(err)
	}
	_ = st.originals.file.Close() // every later write to the pack fails
	docs := []domain.Document{{ID: "new", Body: "new", ContentHash: h}}
	if _, err := st.ReplaceAllBatch(docs, nil, nil); err == nil {
		t.Fatal("ReplaceAllBatch succeeded without its originals")
	}
	again, err := OpenFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if o, err := again.GetOriginal("old"); err != nil || string(o.Bytes) != "old" || again.DocumentCount() != 1 {
		t.Fatalf("old state damaged: %q, %v", o.Bytes, err)
	}
	// The same store recovers once the blob is put again.
	if _, err := st.PutOriginal([]byte("new")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReplaceAllBatch(docs, nil, nil); err != nil {
		t.Fatal(err)
	}
	if o, err := st.GetOriginal("new"); err != nil || string(o.Bytes) != "new" {
		t.Fatalf("GetOriginal = %q, %v", o.Bytes, err)
	}
}
