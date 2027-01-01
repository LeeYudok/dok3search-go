package main

import (
	"os"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/indexmgr"
	"github.com/LeeYudok/dok3search-go/internal/parser"
	"github.com/LeeYudok/dok3search-go/internal/search"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

// TestIndexProfileCorpus measures cold full indexing of a real corpus.
// It runs only when DOK3_PROFILE_CORPUS points at a directory:
//
//	DOK3_PROFILE_CORPUS=/path/to/docs go test ./cmd/dok3search -run TestIndexProfileCorpus -v
//
// Optional DOK3_PROFILE_CPU / DOK3_PROFILE_MEM write pprof profiles, and
// DOK3_PROFILE_DATA_DIR keeps the generated data directory for inspection.
// DOK3_PROFILE_DICT names a Korean dictionary to analyze with (nori-discard).
func TestIndexProfileCorpus(t *testing.T) {
	corpus := strings.TrimSpace(os.Getenv("DOK3_PROFILE_CORPUS"))
	if corpus == "" {
		t.Skip("DOK3_PROFILE_CORPUS not set")
	}
	dataDir := strings.TrimSpace(os.Getenv("DOK3_PROFILE_DATA_DIR"))
	if dataDir == "" {
		dataDir = t.TempDir()
	}
	eng, err := analyzer.NewBuiltinEngine(), error(nil)
	if p := os.Getenv("DOK3_PROFILE_DICT"); p != "" {
		var dict *analyzer.KodicDictionary
		if dict, err = analyzer.LoadKodicDictionary(p); err == nil {
			eng, err = analyzer.NewEngine(analyzer.ProfileNoriDiscard, dict, nil)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	st, err := storage.OpenFileStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	mgr, _, err := indexmgr.OpenManager(dataDir, eng, st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close) // unmap before t.TempDir cleanup (required on Windows)
	svc := search.NewService(mgr.Index(), st)
	rt := newAdminRuntime(svc, mgr, parser.NewRegistry(), dataDir, corpus, 0, nil)

	if p := os.Getenv("DOK3_PROFILE_CPU"); p != "" {
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := pprof.StartCPUProfile(f); err != nil {
			t.Fatal(err)
		}
		defer func() {
			pprof.StopCPUProfile()
			_ = f.Close()
		}()
	}

	// Sample the live heap during the build and keep a heap profile taken at the peak.
	peakPath := os.Getenv("DOK3_PROFILE_PEAK_HEAP")
	stopSampler := make(chan struct{})
	samplerDone := make(chan struct{})
	var peakHeap uint64
	go func() {
		defer close(samplerDone)
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stopSampler:
				return
			case <-tick.C:
				var ms runtime.MemStats
				runtime.ReadMemStats(&ms)
				if ms.HeapAlloc > peakHeap+(32<<20) || (peakHeap == 0 && ms.HeapAlloc > 0) {
					peakHeap = ms.HeapAlloc
					if peakPath != "" {
						if f, err := os.Create(peakPath); err == nil {
							_ = pprof.Lookup("heap").WriteTo(f, 0)
							_ = f.Close()
						}
					}
				} else if ms.HeapAlloc > peakHeap {
					peakHeap = ms.HeapAlloc
				}
			}
		}
	}()

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	rec, err := rt.SyncAll("profile", domain.IndexJobFull)
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	close(stopSampler)
	<-samplerDone
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	runtime.GC()
	debug.FreeOSMemory()
	var steady runtime.MemStats
	runtime.ReadMemStats(&steady)

	if p := os.Getenv("DOK3_PROFILE_MEM"); p != "" {
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		_ = pprof.Lookup("allocs").WriteTo(f, 0)
		_ = f.Close()
	}

	mb := func(v uint64) float64 { return float64(v) / (1 << 20) }
	t.Logf("docs=%d skipped=%d elapsed=%s docs/s=%.1f", rec.IndexedDocuments, len(rec.SkippedFiles), elapsed, float64(rec.IndexedDocuments)/elapsed.Seconds())
	t.Logf("alloc_total=%.1fMB mallocs=%d numGC=%d gcPause=%s", mb(after.TotalAlloc-before.TotalAlloc), after.Mallocs-before.Mallocs, after.NumGC-before.NumGC, time.Duration(after.PauseTotalNs-before.PauseTotalNs))
	t.Logf("sampled_peak_heap_alloc=%.1fMB", mb(peakHeap))
	t.Logf("heap_sys_peak=%.1fMB heap_inuse_end=%.1fMB steady_heap_inuse=%.1fMB steady_heap_alloc=%.1fMB", mb(after.HeapSys), mb(after.HeapInuse), mb(steady.HeapInuse), mb(steady.HeapAlloc))
	// Keep the serving state alive so the steady-state numbers reflect a running server.
	runtime.KeepAlive(rt)
	runtime.KeepAlive(mgr)
	if raw, err := os.ReadFile("/proc/self/status"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "VmHWM") || strings.HasPrefix(line, "VmRSS") {
				t.Log(strings.Join(strings.Fields(line), " "))
			}
		}
	}
}
