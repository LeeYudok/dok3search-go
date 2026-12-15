package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/indexmgr"
	"github.com/LeeYudok/dok3search-go/internal/parser"
	"github.com/LeeYudok/dok3search-go/internal/search"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

// TestIncrementalSyncKeepsOriginals guards the original-file download path across an
// incremental rescan: unchanged (cache-hit) documents must keep serving the exact
// bytes of their source file, not their normalized body text.
func TestIncrementalSyncKeepsOriginals(t *testing.T) {
	src := t.TempDir()
	dataDir := t.TempDir()
	unchanged := "# Title A\r\n\r\nSome **bold** body for A.\r\n"
	if err := os.WriteFile(filepath.Join(src, "a.md"), []byte(unchanged), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "b.md"), []byte("# Title B\n\nbody B v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	eng := analyzer.NewBuiltinEngine()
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
	rt := newAdminRuntime(svc, mgr, parser.NewRegistry(), dataDir, src, 0, nil)
	if _, err := rt.SyncAll("test", domain.IndexJobFull); err != nil {
		t.Fatal(err)
	}

	// Change only b.md, then run an incremental sync: a.md is a scan-cache hit.
	if err := os.WriteFile(filepath.Join(src, "b.md"), []byte("# Title B\n\nbody B v2 longer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SyncAll("test", domain.IndexJobIncremental); err != nil {
		t.Fatal(err)
	}

	for id, want := range map[string]string{
		"local-markdown:a.md": unchanged,
		"local-markdown:b.md": "# Title B\n\nbody B v2 longer\n",
	} {
		orig, err := st.GetOriginal(id)
		if err != nil {
			t.Fatalf("GetOriginal(%s): %v", id, err)
		}
		if string(orig.Bytes) != want {
			t.Fatalf("GetOriginal(%s) = %q, want the source file %q", id, orig.Bytes, want)
		}
	}
}
