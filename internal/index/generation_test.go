package index

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// updateCorpus is a random document set that changes step by step.
type updateCorpus struct {
	rng  *rand.Rand
	docs map[string]domain.Document
	ops  domain.AclScope
}

var corpusWords = []string{"connectionPool", "maxThreads", "goroutine", "goroutines", "schedule", "세대", "전환", "절차를", "폐쇄망", "배포",
	"검색엔진", "ORA-00904", "x_1", "verifyUser", "preVerifyUser", "write-ahead", "log", "timeout", "연결", "network"}

func (c *updateCorpus) text(n int) string {
	var b strings.Builder
	for range n {
		b.WriteString(corpusWords[c.rng.Intn(len(corpusWords))])
		b.WriteString([]string{" ", " ", " ", "\n", "-", ", "}[c.rng.Intn(6)])
	}
	return b.String()
}

func (c *updateCorpus) put(id string) {
	scope := domain.PublicScope()
	if c.rng.Intn(6) == 0 {
		scope = c.ops
	}
	d := makeTestDoc(id, c.text(1+c.rng.Intn(4)), c.text(c.rng.Intn(80)), []string{"guide", "code", "policy"}[c.rng.Intn(3)], scope, fmt.Sprintf("d%d/%s.md", c.rng.Intn(3), id))
	d.Summary = c.text(c.rng.Intn(6))
	d.Tags = []string{corpusWords[c.rng.Intn(5)], "t" + id[len(id)-1:]}
	date := fmt.Sprintf("2026-%02d-01", 1+c.rng.Intn(12))
	d.Date = &date
	for i := range c.rng.Intn(3) {
		d.Sections = append(d.Sections, domain.DocumentSection{SectionID: fmt.Sprintf("s%d", i), Heading: c.text(2), LineStart: i + 1, Body: c.text(10)})
	}
	c.docs[id] = d
}

func (c *updateCorpus) ids() []string {
	out := make([]string, 0, len(c.docs))
	for id := range c.docs {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func (c *updateCorpus) list() []domain.Document {
	out := make([]domain.Document, 0, len(c.docs))
	for _, id := range c.ids() {
		out = append(out, c.docs[id])
	}
	return out
}

func (c *updateCorpus) requests() []domain.SearchRequest {
	var out []domain.SearchRequest
	queries := []string{"", "goroutine", "connectionPool timeout", "전환절차", "세대 전환", "verifyUser", "gorotine", "schedul", "ㅍㅅㅁ",
		`"write-ahead log"`, `"세대 전환"`, `timeout "x_1"`, "path:d1/ log", "ext:md", "ORA-00904", "에어갭", "nothinglikethis", "symbol:verifyuser",
		c.text(1), c.text(2), `"` + strings.TrimSpace(c.text(2)) + `"`}
	for i, q := range queries {
		for _, mode := range []domain.SearchMode{domain.ModeKeyword, domain.ModeHybrid, domain.ModeSemantic, domain.ModeIdent} {
			r := domain.DefaultSearchRequest()
			r.Query, r.SearchMode, r.Limit = q, mode, 50
			r.Page = 1 + i%2
			if mode == domain.ModeHybrid && i%2 == 0 {
				r.Fusion = domain.FusionRRF
			}
			switch i % 5 {
			case 1:
				r.Sort = domain.SortDateDesc
			case 2:
				r.Sort = domain.SortTitleAsc
			case 3:
				cat := "guide"
				r.Filters.Category = &cat
			}
			out = append(out, r)
		}
	}
	return out
}

// sameResults compares every kind of search on two snapshots of one corpus.
func sameResults(t *testing.T, step string, c *updateCorpus, got, want *Snapshot) {
	t.Helper()
	eng := analyzer.NewBuiltinEngine()
	admin := domain.Principal{Subject: "op", AllowedScopes: []domain.AclScope{domain.PublicScope(), c.ops}}
	if got.DocCount() != want.DocCount() || got.AvgFieldLen != want.AvgFieldLen {
		t.Fatalf("%s: %d docs avg %v, want %d avg %v", step, got.DocCount(), got.AvgFieldLen, want.DocCount(), want.AvgFieldLen)
	}
	for _, p := range []domain.Principal{domain.AnonymousPublic(), admin} {
		for _, r := range c.requests() {
			a, b := got.Search(eng, p, r), want.Search(eng, p, r)
			a.Snapshot, b.Snapshot = domain.SearchSnapshotMeta{}, domain.SearchSnapshotMeta{}
			if !reflect.DeepEqual(a, b) {
				t.Fatalf("%s: %q mode %v differs from a full build:\n got %d %+v\nwant %d %+v", step, r.Query, r.SearchMode, a.TotalHits, a.Hits, b.TotalHits, b.Hits)
			}
		}
		withBody := true
		files := domain.FileBatchRequest{Names: []string{"n003.md", "n010.md", "n200.md"}, Paths: []string{"d0/n001.md", "d1/n002.md"}, IncludeBody: &withBody}
		if a, b := got.LookupFiles(p, files), want.LookupFiles(p, files); !reflect.DeepEqual(a, b) {
			t.Fatalf("%s: LookupFiles %+v, want %+v", step, a, b)
		}
	}
}

// TestUpdatesMatchFullBuild is the contract of incremental indexing: after any
// series of additions, changes and deletions, the segmented generation returns
// exactly what one built from scratch returns, also after a restart.
func TestUpdatesMatchFullBuild(t *testing.T) {
	for seed := range int64(3) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			eng, root := analyzer.NewBuiltinEngine(), t.TempDir()
			ops, _ := domain.TryInternalScope("ops")
			c := &updateCorpus{rng: rand.New(rand.NewSource(seed)), docs: map[string]domain.Document{}, ops: ops}
			for i := range 120 {
				c.put(fmt.Sprintf("n%03d", i))
			}
			idx := NewInMemory("boot", eng)
			defer idx.Close()
			maxParts, reused := 0, 0
			for step := range 25 {
				changed := map[string]bool{}
				if step > 0 {
					for range []int{1, 1, 2, 5, 40}[c.rng.Intn(5)] {
						id := fmt.Sprintf("n%03d", c.rng.Intn(220))
						if _, ok := c.docs[id]; ok && c.rng.Intn(3) == 0 {
							delete(c.docs, id)
							delete(changed, id)
							continue
						}
						c.put(id)
						changed[id] = true
					}
				}
				gen := fmt.Sprintf("gen-%d", step)
				s, err := idx.BuildNext(filepath.Join(root, gen), gen, uint64(step), uint64(step), c.list(), changed, nil)
				if err != nil {
					t.Fatal(err)
				}
				for i := range s.parts {
					if !strings.HasPrefix(s.parts[i].file, gen+"/") {
						reused++
					}
				}
				maxParts = max(maxParts, len(s.parts))
				idx.SwapSnapshot(s)
				if step%4 == 0 || step == 24 {
					want := BuildSnapshot(gen, 1, 1, eng, c.list())
					sameResults(t, gen, c, s, want)
					loaded, err := LoadFromDir(filepath.Join(root, gen), eng)
					if err != nil {
						t.Fatal(err)
					}
					if loaded.Meta != s.Meta {
						t.Fatalf("loaded meta %+v, want %+v", loaded.Meta, s.Meta)
					}
					sameResults(t, gen+" reloaded", c, loaded, want)
					_ = loaded.Close()
				}
			}
			if maxParts < 3 || maxParts > 9 || reused == 0 {
				t.Errorf("at most %d segments, %d reused; the updates were not incremental", maxParts, reused)
			}
		})
	}
}

// TestLargeBuildIsSplit: a corpus over the segment bound becomes several
// segments with the same results.
func TestLargeBuildIsSplit(t *testing.T) {
	old := maxSegmentDocs
	maxSegmentDocs = 30
	defer func() { maxSegmentDocs = old }()
	c := &updateCorpus{rng: rand.New(rand.NewSource(9)), docs: map[string]domain.Document{}, ops: domain.PublicScope()}
	for i := range 100 {
		c.put(fmt.Sprintf("n%03d", i))
	}
	eng, dir := analyzer.NewBuiltinEngine(), filepath.Join(t.TempDir(), "gen-1")
	split, err := BuildSnapshotInDir(dir, "gen-1", 1, 1, eng, c.list(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = split.Close() }()
	maxSegmentDocs = old
	if len(split.parts) != 4 {
		t.Fatalf("%d segments, want 4", len(split.parts))
	}
	sameResults(t, "split", c, split, BuildSnapshot("g", 1, 1, eng, c.list()))
}

func TestDamagedSegmentListIsRejected(t *testing.T) {
	eng, dir := analyzer.NewBuiltinEngine(), filepath.Join(t.TempDir(), "gen-1")
	s, err := BuildSnapshotInDir(dir, "gen-1", 1, 1, eng, buildTestDocs(3), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	path := filepath.Join(dir, manifestFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{strings.Replace(string(raw), `"docs":3`, `"docs":2`, 1), string(raw[:len(raw)/2]), ""} {
		if err := os.WriteFile(path, []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadFromDir(dir, eng); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	m := manifest{AnalyzerVersion: eng.Version(), Segments: []manifestSegment{{File: "../outside.dok3"}}}
	if err := writeManifest(dir, m); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFromDir(dir, eng); err == nil {
		t.Error("accepted a segment outside the generations directory")
	}
}

// A misspelled word must not be corrected to terms that only deleted
// documents hold: they would use up the limited number of corrections.
func TestFuzzySkipsDeadTerms(t *testing.T) {
	eng, root := analyzer.NewBuiltinEngine(), t.TempDir()
	idx := NewInMemory("boot", eng)
	defer idx.Close()
	var docs []domain.Document
	for i := range 40 {
		docs = append(docs, makeTestDoc(fmt.Sprintf("d%02d", i), "T", fmt.Sprintf("plain text %d", i), "guide", domain.PublicScope(), fmt.Sprintf("%d.md", i)))
	}
	for i, pair := range [][2]string{{"schedulaa", "schedulzz"}, {"폐쇄만", "폐쇄맘"}} {
		docs[i].Body, docs[i].Summary = pair[0], ""
		docs[i+2].Body, docs[i+2].Summary = pair[1], ""
	}
	for step, list := range [][]domain.Document{docs, docs[2:]} {
		gen := fmt.Sprintf("gen-%d", step)
		s, err := idx.BuildNext(filepath.Join(root, gen), gen, uint64(step), 1, list, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		idx.SwapSnapshot(s)
	}
	s := idx.Snapshot()
	if s.parts[0].deadN != 2 {
		t.Fatalf("%d dead documents, want 2", s.parts[0].deadN)
	}
	for target, want := range map[string]string{"schedulxx": "schedulzz", "폐쇄망": "폐쇄맘"} {
		if got := s.fuzzyLookupTerms(fieldBody, target, 2, 1); len(got) != 1 || got[0] != want {
			t.Errorf("%s: corrections %q, want %q", target, got, want)
		}
	}
}
