package index

import (
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func buildSavedSnapshot(t *testing.T, eng *analyzer.Engine, genID string, docs int) (*Snapshot, string) {
	t.Helper()
	all := make([]domain.Document, 0, docs)
	for i := range docs {
		all = append(all, makeTestDoc(fmt.Sprintf("doc-%d", i), fmt.Sprintf("Title %d", i), "폐쇄망 검색 엔진 lifecycle 테스트 본문", "guide", domain.PublicScope(), fmt.Sprintf("docs/%d.md", i)))
	}
	snap := BuildSnapshot(genID, 1, 0, eng, all)
	dir := filepath.Join(t.TempDir(), genID)
	if err := snap.SaveToDir(dir); err != nil {
		t.Fatalf("SaveToDir: %v", err)
	}
	return snap, dir
}

func TestUseSavedSegmentServesIdenticalResults(t *testing.T) {
	eng := analyzer.NewBuiltinEngine()
	snap, dir := buildSavedSnapshot(t, eng, "gen-remap-1", 40)
	req := domain.DefaultSearchRequest()
	req.Query = "폐쇄망 lifecycle"
	before := snap.Search(eng, domain.AnonymousPublic(), req)
	heapSeg := snap.segData
	if err := snap.UseSavedSegment(dir); err != nil {
		t.Fatalf("UseSavedSegment: %v", err)
	}
	after := snap.Search(eng, domain.AnonymousPublic(), req)
	if before.TotalHits != after.TotalHits || len(before.Hits) != len(after.Hits) {
		t.Fatalf("hits changed after remap: %d -> %d", before.TotalHits, after.TotalHits)
	}
	for i := range before.Hits {
		if before.Hits[i].DocumentID != after.Hits[i].DocumentID || before.Hits[i].Snippet != after.Hits[i].Snippet {
			t.Fatalf("hit %d changed after remap: %+v vs %+v", i, before.Hits[i], after.Hits[i])
		}
	}
	if snap.unmapFn != nil && &snap.segData[0] == &heapSeg[0] {
		t.Fatalf("mmap platform still serving the heap segment")
	}
	_ = snap.Close()
}

func TestSwapDefersUnmapUntilReadersFinish(t *testing.T) {
	eng := analyzer.NewBuiltinEngine()
	idx := NewInMemory("gen-life", eng)

	_, dirA := buildSavedSnapshot(t, eng, "gen-life-a", 10)
	snapA, err := LoadFromDir(dirA, eng)
	if err != nil {
		t.Fatalf("LoadFromDir: %v", err)
	}
	var closedA atomic.Bool
	if inner := snapA.unmapFn; inner != nil {
		snapA.unmapFn = func() error { closedA.Store(true); return inner() }
	} else {
		snapA.unmapFn = func() error { closedA.Store(true); return nil }
	}
	idx.SwapSnapshot(snapA)

	reader := idx.acquire()
	if reader != snapA {
		t.Fatalf("acquire returned a different snapshot")
	}
	snapB, _ := buildSavedSnapshot(t, eng, "gen-life-b", 5)
	idx.SwapSnapshot(snapB)
	if closedA.Load() {
		t.Fatalf("snapshot unmapped while a reader still holds it")
	}
	if reader.tryAcquire() != true {
		t.Fatalf("a retired snapshot with live readers should still be readable by them")
	}
	reader.release()
	reader.release()
	if !closedA.Load() {
		t.Fatalf("retired snapshot was not unmapped after its last reader left")
	}
	if snapA.tryAcquire() {
		t.Fatalf("released snapshot accepted a new reader")
	}
	if got := idx.DocCount(); got != 5 {
		t.Fatalf("active doc count = %d, want 5", got)
	}
}

func TestConcurrentSearchDuringMappedSwaps(t *testing.T) {
	eng := analyzer.NewBuiltinEngine()
	idx := NewInMemory("gen-race", eng)
	_, dir := buildSavedSnapshot(t, eng, "gen-race-a", 64)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	var searches atomic.Int64
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := domain.DefaultSearchRequest()
			req.Query = "폐쇄망"
			for {
				select {
				case <-stop:
					return
				default:
				}
				resp := idx.Search(domain.AnonymousPublic(), req)
				for _, h := range resp.Hits {
					_ = len(h.Snippet)
				}
				searches.Add(1)
			}
		}()
	}
	for range 30 {
		snap, err := LoadFromDir(dir, eng)
		if err != nil {
			t.Fatalf("LoadFromDir: %v", err)
		}
		idx.SwapSnapshot(snap)
	}
	close(stop)
	wg.Wait()
	idx.Close() // unmap the last generation before t.TempDir cleanup (required on Windows)
	if searches.Load() == 0 {
		t.Fatalf("no searches ran")
	}
}
