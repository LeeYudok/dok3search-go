package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// TestIncrementalSyncRepairsDamagedBodies: stored text that cannot be read
// must not survive as an empty document, nor make index jobs fail for good.
func TestIncrementalSyncRepairsDamagedBodies(t *testing.T) {
	for _, read := range []bool{true, false} {
		t.Run(fmt.Sprintf("noticed=%v", read), func(t *testing.T) {
			dataDir, src := t.TempDir(), t.TempDir()
			files := map[string]string{}
			for i := range 6 {
				files[fmt.Sprintf("f%d.md", i)] = fmt.Sprintf("# F%d\n\nuniqueword%d body\n", i, i)
			}
			writeFiles(t, src, files)
			rt, svc := openRuntime(t, dataDir)
			if _, err := rt.CreateSource(domain.CreateSourceRequest{SourceID: "s", Path: src}); err != nil {
				t.Fatal(err)
			}
			packs, _ := filepath.Glob(filepath.Join(dataDir, "documents_bodies*.pack"))
			if len(packs) != 1 {
				t.Fatalf("packs %v", packs)
			}
			raw, err := os.ReadFile(packs[0])
			if err != nil {
				t.Fatal(err)
			}
			for i := len(raw) - 60; i < len(raw); i++ {
				raw[i] = 0xff
			}
			if err := os.WriteFile(packs[0], raw, 0o644); err != nil {
				t.Fatal(err)
			}
			if read {
				if d, ok := svc.Store().GetDocument("s:f1.md"); !ok || d.Body != "" {
					t.Fatalf("the pack is not damaged: %q", d.Body)
				}
			}
			// Enough changes to merge the damaged pack.
			for i := range 4 {
				files[fmt.Sprintf("f%d.md", i)] = fmt.Sprintf("# F%d\n\nuniqueword%d changed body\n", i, i)
			}
			writeFiles(t, src, files)
			if _, err := rt.SyncAll("manual", domain.IndexJobIncremental); err != nil {
				t.Fatal(err)
			}
			for i := range 6 {
				d, ok := svc.Store().GetDocument(fmt.Sprintf("s:f%d.md", i))
				if !ok || !strings.Contains(d.Body, fmt.Sprintf("uniqueword%d", i)) {
					t.Errorf("f%d: body %q", i, d.Body)
				}
			}
			if svc.Store().BodiesDamaged() {
				t.Error("the damage is still reported after the repair")
			}
		})
	}
}
