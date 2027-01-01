package index

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func buildTestDocs(n int) []domain.Document {
	docs := make([]domain.Document, 0, n)
	for i := range n {
		body := strings.Repeat(fmt.Sprintf("세대 전환 절차 %d connectionPool shared%d 폐쇄망 배포\n", i, i%7), 1+i%40)
		d := makeTestDoc(fmt.Sprintf("doc-%04d", i), fmt.Sprintf("Title %d", i), body, "guide", domain.PublicScope(), fmt.Sprintf("docs/%d.md", i))
		d.Sections = []domain.DocumentSection{{SectionID: "s1", Heading: fmt.Sprintf("Heading %d", i), Body: body}}
		docs = append(docs, d)
	}
	return docs
}

// testSnapshot builds docs into one segment with a given memory budget.
func testSnapshot(dir, genID string, epoch, seq uint64, docs []domain.Document, load LoadBody, memory int) (*Snapshot, error) {
	eng, meta := analyzer.NewBuiltinEngine(), snapshotMeta(genID, epoch, seq)
	segs, err := buildSegments(dir, meta, eng, docs, load, memory)
	if err != nil {
		return nil, err
	}
	return newSnapshot(meta, eng.Version(), liveParts(segs))
}

// saveToDir writes a one-segment snapshot the way 0.4.1 stored a generation.
func saveToDir(s *Snapshot, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, segmentFileName), s.parts[0].segData, 0o644)
}

// TestBuildIsIndependentOfMemoryBudget: a build that spills postings after
// every block and loads bodies on demand writes the same bytes as one that
// keeps everything in memory.
func TestBuildIsIndependentOfMemoryBudget(t *testing.T) {
	eng := analyzer.NewBuiltinEngine()
	docs := buildTestDocs(500)
	want := BuildSnapshot("gen-x", 1, 2, eng, docs)

	full := make(map[string]domain.Document, len(docs))
	metas := make([]domain.Document, 0, len(docs))
	for _, d := range docs {
		full[d.ID] = d
		d.Body, d.Markdown, d.Sections = "", nil, nil
		metas = append(metas, d)
	}
	load := func(d *domain.Document) error {
		f := full[d.ID]
		d.Body, d.Markdown, d.Sections = f.Body, f.Markdown, f.Sections
		return nil
	}
	for _, memory := range []int{0, 64 << 10, runMemory} {
		dir := t.TempDir()
		got, err := testSnapshot(dir, "gen-x", 1, 2, metas, load, memory)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(want.parts[0].segData, got.parts[0].segData) {
			t.Errorf("memory %d: segment differs from the in-memory build", memory)
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 1 || entries[0].Name() != segmentFileName {
			t.Errorf("memory %d: files left in the generation directory: %v %v", memory, entries, err)
		}
		if err := got.Close(); err != nil {
			t.Fatal(err)
		}
		loaded, err := LoadFromDir(dir, eng) // verifies the CRC footer
		if err != nil {
			t.Fatal(err)
		}
		_ = loaded.Close()
	}
}

func TestBuildReportsUnreadableBody(t *testing.T) {
	dir := t.TempDir()
	broken := errors.New("damaged body")
	_, err := BuildSnapshotInDir(dir, "gen-x", 1, 0, analyzer.NewBuiltinEngine(), buildTestDocs(100), func(d *domain.Document) error {
		if d.ID == "doc-0050" {
			return broken
		}
		return nil
	})
	if !errors.Is(err, broken) {
		t.Fatalf("err = %v, want the load error", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("a failed build left %v", entries)
	}
}
