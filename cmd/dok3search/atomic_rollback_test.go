package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/search"
)

// TestSourceMutationsRollbackOnStorageAndGenerationFailures verifies issue #26:
// when any of the new body pack, journal.jsonl, documents_meta.json.gz, or
// generations/generation_state.json cannot be written, both CreateSource and
// DeleteSource leave the store, served generation, source registry, and
// restart state exactly as they were before the failed operation.
func TestSourceMutationsRollbackOnStorageAndGenerationFailures(t *testing.T) {
	cases := []struct {
		name    string
		relPath string
	}{
		{name: "body_pack", relPath: "documents_bodies-00000001.pack"},
		{name: "meta", relPath: "documents_meta.json.gz"},
		{name: "journal", relPath: "journal.jsonl"},
		{name: "generation_state", relPath: filepath.Join("generations", "generation_state.json")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			pt := t.TempDir()
			bt := t.TempDir()
			writeFiles(t, pt, map[string]string{"web/pt.jsp": "<% pt original %>"})
			writeFiles(t, bt, map[string]string{"web/bt.jsp": "<% bt new %>"})

			rt, svc := openRuntime(t, dataDir)
			if _, err := rt.CreateSource(domain.CreateSourceRequest{SourceID: "pt", Path: pt}); err != nil {
				t.Fatalf("seed CreateSource pt: %v", err)
			}

			seqBefore := svc.Store().CurrentSequence()
			genBefore, epochBefore := rt.mgr.ActiveGeneration()
			countsBefore := sourceCounts(svc)
			regsBefore := registered2(rt)

			target := filepath.Join(dataDir, tc.relPath)
			origBytes, err := os.ReadFile(target)
			newFile := tc.name == "body_pack" // does not exist before the operation
			if err != nil && !newFile {
				t.Fatalf("read %s: %v", tc.relPath, err)
			}
			obstruct := func() {
				if err := os.Remove(target); err != nil && !newFile {
					t.Fatalf("remove %s: %v", tc.relPath, err)
				}
				if err := os.Mkdir(target, 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", tc.relPath, err)
				}
			}
			restore := func() {
				if err := os.Remove(target); err != nil {
					t.Fatalf("remove dir %s: %v", tc.relPath, err)
				}
				if newFile {
					return
				}
				if err := os.WriteFile(target, origBytes, 0o644); err != nil {
					t.Fatalf("restore %s: %v", tc.relPath, err)
				}
			}

			assertUnchanged := func(label string, curRT *adminRuntime, curSvc *search.Service) {
				t.Helper()
				if got := curSvc.Store().CurrentSequence(); got != seqBefore {
					t.Fatalf("%s: sequence changed: got %d, want %d", label, got, seqBefore)
				}
				gotGen, gotEpoch := curRT.mgr.ActiveGeneration()
				if gotGen != genBefore {
					t.Fatalf("%s: active generation changed: got %q, want %q", label, gotGen, genBefore)
				}
				if gotEpoch != epochBefore {
					t.Fatalf("%s: active epoch changed: got %d, want %d", label, gotEpoch, epochBefore)
				}
				gotCounts := sourceCounts(curSvc)
				if gotCounts["pt"] != countsBefore["pt"] || gotCounts["bt"] != 0 {
					t.Fatalf("%s: doc counts changed: got %v, want %v", label, gotCounts, countsBefore)
				}
				gotRegs := registered2(curRT)
				if gotRegs["pt"] != regsBefore["pt"] || gotRegs["bt"] {
					t.Fatalf("%s: registry changed: got %v, want %v", label, gotRegs, regsBefore)
				}
			}

			// 1) CreateSource failure
			obstruct()
			if _, err := rt.CreateSource(domain.CreateSourceRequest{SourceID: "bt", Path: bt}); err == nil {
				t.Fatalf("CreateSource bt unexpectedly succeeded with obstructed %s", tc.relPath)
			}
			assertUnchanged("after failed CreateSource", rt, svc)

			// 2) DeleteSource failure
			if !newFile { // deleting writes no bodies
				if err := rt.DeleteSource("pt"); err == nil {
					t.Fatalf("DeleteSource pt unexpectedly succeeded with obstructed %s", tc.relPath)
				}
			}
			assertUnchanged("after failed DeleteSource", rt, svc)

			// 3) Restart state after restoring the obstructed file
			restore()
			rt2, svc2 := openRuntime(t, dataDir)
			assertUnchanged("after restart", rt2, svc2)
		})
	}
}
