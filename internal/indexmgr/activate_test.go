package indexmgr

import (
	"os"
	"runtime"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

// TestActivateStateWriteFailureKeepsPreviousGeneration: when the state file
// cannot be written, the manager state and the served snapshot stay on the
// previous generation.
func TestActivateStateWriteFailureKeepsPreviousGeneration(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a read-only directory that the test user cannot write")
	}
	dir := t.TempDir()
	st, err := storage.OpenFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	mgr, _, err := OpenManager(dir, analyzer.NewBuiltinEngine(), st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	doc := func(id string) domain.Document {
		return domain.Document{ID: id, SourceID: "s", Source: "s", Title: id, Body: "body " + id, AclScope: domain.PublicScope()}
	}
	gen1, err := mgr.RebuildAndActivateDocs([]domain.Document{doc("a")})
	if err != nil {
		t.Fatal(err)
	}
	prep, err := mgr.PrepareGeneration([]domain.Document{doc("a"), doc("b")}, nil, st.CurrentSequence())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(mgr.root, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(mgr.root, 0o755) })
	if _, err := mgr.Activate(prep); err == nil {
		t.Fatal("Activate must fail when the state file cannot be written")
	}
	if id, epoch := mgr.ActiveGeneration(); id != gen1.GenerationID || epoch != gen1.Epoch {
		t.Fatalf("state moved to %s/%d, want %s/%d", id, epoch, gen1.GenerationID, gen1.Epoch)
	}
	if _, ok := mgr.state.Generations[prep.id]; ok {
		t.Fatal("failed generation must not be recorded")
	}
	if mgr.Index().DocCount() != 1 {
		t.Fatalf("served %d docs, want the previous generation's 1", mgr.Index().DocCount())
	}
}
