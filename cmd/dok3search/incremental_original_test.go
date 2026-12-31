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

func TestIncrementalScanCachesSkippedFilesAndAutoTagsSubdir(t *testing.T) {
	src := t.TempDir()
	corpusDir := filepath.Join(src, "nginx-docs")
	if err := os.MkdirAll(corpusDir, 0o755); err != nil {
		t.Fatal(err)
	}
	validPath := filepath.Join(corpusDir, "ssl.md")
	emptyPath := filepath.Join(corpusDir, "empty.md")
	if err := os.WriteFile(validPath, []byte("# SSL\n\nTLS config guide.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(emptyPath, []byte("   \n"), 0o644); err != nil {
		t.Fatal(err)
	}

	reg := parser.NewRegistry()
	folder := domain.RegisteredSource{SourceID: "local-markdown", Label: "Local Documents", Path: src, DefaultCategory: "guide", DefaultTag: "local"}
	res1, err := scanDirectory(folder, false, reg, nil, nil, false, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res1.Changed {
		t.Fatal("first scan must report Changed=true")
	}
	if len(res1.Docs) != 1 || len(res1.Skipped) != 1 {
		t.Fatalf("first scan docs=%d skipped=%d, want 1 and 1", len(res1.Docs), len(res1.Skipped))
	}
	doc := res1.Docs[0]
	if doc.Tag != "nginx-docs" {
		t.Fatalf("doc.Tag = %q, want nginx-docs", doc.Tag)
	}
	hasLocal := false
	hasSub := false
	for _, tg := range doc.Tags {
		if tg == "local" {
			hasLocal = true
		}
		if tg == "nginx-docs" {
			hasSub = true
		}
	}
	if !hasLocal || !hasSub {
		t.Fatalf("doc.Tags = %v, want both nginx-docs and local", doc.Tags)
	}

	// Second incremental scan with unchanged empty file must be a fast no-op.
	lookup := func(id string) (domain.Document, bool) {
		if id == doc.ID {
			return doc, true
		}
		return domain.Document{}, false
	}
	res2, err := scanDirectory(folder, false, reg, nil, res1.NextCache, false, nil, lookup, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Changed {
		t.Fatalf("second incremental scan with unchanged skipped file must have Changed=false")
	}
	if len(res2.Skipped) != 1 {
		t.Fatalf("second scan skipped=%v, want cached skip reason preserved", res2.Skipped)
	}

	// Modifying the skipped file must invalidate its cache entry and re-index it.
	if err := os.WriteFile(emptyPath, []byte("# Now Valid\n\nFilled content.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res3, err := scanDirectory(folder, false, reg, nil, res2.NextCache, false, nil, lookup, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res3.Changed || len(res3.Docs) != 2 || len(res3.Skipped) != 0 {
		t.Fatalf("third scan after fix got changed=%v docs=%d skipped=%v", res3.Changed, len(res3.Docs), res3.Skipped)
	}
}
