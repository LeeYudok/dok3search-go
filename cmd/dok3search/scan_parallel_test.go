package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/parser"
)

func TestEachParallelCallsEveryIndexOnce(t *testing.T) {
	for _, n := range []int{0, 1, 255, 256, 257, 5000} {
		calls := make([]atomic.Int32, n)
		eachParallel(n, func(i int) { calls[i].Add(1) })
		for i := range calls {
			if c := calls[i].Load(); c != 1 {
				t.Fatalf("n=%d: index %d was called %d times", n, i, c)
			}
		}
	}
}

// A rescan of more files than one worker takes at a time reads only the
// changed ones and keeps the documents in path order.
func TestRescanFindsChangesAmongManyFiles(t *testing.T) {
	dir := t.TempDir()
	const n = 700
	name := func(i int) string { return fmt.Sprintf("f%04d.md", i) }
	write := func(i int, text string, at time.Time) {
		p := filepath.Join(dir, name(i))
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Unix(1_700_000_000, 0)
	for i := range n {
		write(i, fmt.Sprintf("# Title %d\n\nbody %d\n", i, i), start)
	}
	src := domain.RegisteredSource{SourceID: "s", Label: "s", Path: dir, Kind: domain.SourceLocalDir}
	docs := map[string]domain.Document{}
	kept := atomic.Int32{}
	existing := func(id string) (domain.Document, bool) {
		d, ok := docs[id]
		if ok {
			kept.Add(1)
		}
		return d, ok
	}
	scan := func(cache map[string]cachedFileEntry) scanResult {
		kept.Store(0)
		res, err := scanDirectory(src, false, parser.NewRegistry(), nil, cache, false, nil, existing, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	first := scan(nil)
	if len(first.Docs) != n || !first.Changed {
		t.Fatalf("first scan: %d documents, changed %v", len(first.Docs), first.Changed)
	}
	for _, d := range first.Docs {
		docs[d.ID] = d
	}
	if again := scan(first.NextCache); again.Changed || len(again.NextCache) != n {
		t.Fatalf("unchanged scan: changed %v, %d cached", again.Changed, len(again.NextCache))
	}

	for _, i := range []int{0, 300, n - 1} {
		write(i, fmt.Sprintf("# New %d\n\nother text\n", i), start.Add(time.Hour))
	}
	if err := os.Remove(filepath.Join(dir, name(400))); err != nil {
		t.Fatal(err)
	}
	res := scan(first.NextCache)
	if !res.Changed || len(res.Docs) != n-1 || kept.Load() != n-4 {
		t.Fatalf("rescan: changed %v, %d documents, %d of them kept", res.Changed, len(res.Docs), kept.Load())
	}
	at := 0
	for i := range n {
		if i == 400 {
			continue
		}
		want := fmt.Sprintf("Title %d", i)
		if i == 0 || i == 300 || i == n-1 {
			want = fmt.Sprintf("New %d", i)
		}
		d := res.Docs[at]
		if d.ID != "s:"+name(i) || d.Title != want || res.Filenames[d.ID] != name(i) {
			t.Fatalf("document %d = %s %q (file %q), want %s %q", at, d.ID, d.Title, res.Filenames[d.ID], name(i), want)
		}
		at++
	}
}
