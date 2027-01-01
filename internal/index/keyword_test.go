package index

import (
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func scoresOf(list []scoredDoc) map[uint32]float64 {
	m := make(map[uint32]float64, len(list))
	for _, d := range list {
		m[d.docID] = d.score
	}
	return m
}

// A query of several words finds the documents that every word finds alone,
// with exactly the sum of their scores, whatever order the words are scored in.
func TestQueryEqualsIntersectionOfItsWords(t *testing.T) {
	eng := analyzer.NewBuiltinEngine()
	rng := rand.New(rand.NewSource(7))
	// "error" and "장애" are synonyms; "db" occurs only as its synonym "database".
	words := []string{"the", "the", "the", "timeout", "schedule", "error", "장애", "database", "connectionPool", "connection", "pool", "세대", "전환", "세대전환", "절차를", "x_1", "rare"}
	idx := NewInMemory("gen-words", eng)
	for i := range 300 {
		var b strings.Builder
		for range 1 + rng.Intn(12) {
			b.WriteString(words[rng.Intn(len(words)-1+rng.Intn(2))] + " ")
		}
		idx.UpsertDocument(makeTestDoc(fmt.Sprintf("d%03d", i), words[rng.Intn(len(words))], b.String(), "guide", domain.PublicScope(), fmt.Sprintf("%d.md", i)))
	}
	idx.Commit(nil)
	s := idx.acquire()
	defer s.release()
	asked := append([]string{"db", "missing", "세대전환절차"}, words[2:]...)
	found := 0
	for n := range 3000 {
		q := make([]string, 2+rng.Intn(4))
		for i := range q {
			q[i] = asked[rng.Intn(len(asked))]
		}
		var allowed []bool
		if n%2 == 1 {
			allowed = make([]bool, s.total)
			for i := range allowed {
				allowed[i] = rng.Intn(4) > 0
			}
		}
		want := scoresOf(s.scoreBM25Candidates(eng, q[0], false, allowed, nil))
		for _, w := range q[1:] {
			one := scoresOf(s.scoreBM25Candidates(eng, w, false, allowed, nil))
			for id := range want {
				if score, ok := one[id]; ok {
					want[id] += score
				} else {
					delete(want, id)
				}
			}
		}
		got := s.scoreBM25Candidates(eng, strings.Join(q, " "), false, allowed, nil)
		if len(got) != len(want) || !reflect.DeepEqual(scoresOf(got), want) {
			t.Fatalf("%q: got %v, want %v", q, scoresOf(got), want)
		}
		if len(want) > 0 {
			found++
		}
	}
	if found < 300 {
		t.Fatalf("only %d queries had results", found)
	}
	sc := s.getScratch()
	for id, left := range sc.within {
		if left {
			t.Fatalf("document %d is still marked after the searches", id)
		}
	}
}

// Synonyms stand in for a word that is found nowhere. A word that is only
// missing in the documents matching the other words has no synonyms.
func TestSynonymsOnlyForWordsFoundNowhere(t *testing.T) {
	idx := NewInMemory("gen-syn", analyzer.NewBuiltinEngine())
	for i, body := range []string{"timeout 장애", "error", "error", "timeout database"} {
		idx.UpsertDocument(makeTestDoc(fmt.Sprint("d", i), "title", body, "guide", domain.PublicScope(), fmt.Sprint(i, ".md")))
	}
	idx.Commit(nil)
	off := false
	for q, want := range map[string]int{"timeout error": 0, "error timeout": 0, "timeout db": 1, "db timeout": 1, "db error": 0} {
		if got := idx.Search(domain.AnonymousPublic(), domain.SearchRequest{Query: q, Fuzzy: &off}).TotalHits; got != want {
			t.Errorf("%q finds %d documents, want %d", q, got, want)
		}
	}
}

// A phrase with punctuation is decided by the text, not by its words alone.
func TestPhraseWithPunctuation(t *testing.T) {
	idx := NewInMemory("gen-punct", analyzer.NewBuiltinEngine())
	for i, body := range []string{"alpha: beta", "alpha, beta", "beta alpha", "x alpha: beta y"} {
		idx.UpsertDocument(makeTestDoc(fmt.Sprint("d", i), "title", body, "guide", domain.PublicScope(), fmt.Sprint(i, ".md")))
	}
	idx.Commit(nil)
	resp := idx.Search(domain.AnonymousPublic(), domain.SearchRequest{Query: `"alpha: beta"`})
	if resp.TotalHits != 2 || resp.Hits[0].DocumentID != "d0" || resp.Hits[1].DocumentID != "d3" {
		t.Fatalf("hits = %+v", resp.Hits)
	}
}

func TestScratchStampsWrapAround(t *testing.T) {
	for before := range uint32(12) {
		// Document 4 carries an old stamp that comes up again after the wrap.
		sc := &scoreScratch{scores: make([]float64, 5), seen: []uint32{0, 0, 0, 0, 1}, gen: math.MaxUint32 - before}
		for range 12 {
			got := scoresOf(sc.intersect([][]scoredDoc{{{0, 1}, {1, 2}, {2, 4}}, {{2, 8}, {1, 16}, {4, 1}}, {{3, 1}, {1, 32}, {4, 1}}}))
			if want := map[uint32]float64{1: 50}; !reflect.DeepEqual(got, want) {
				t.Fatalf("intersect at stamp %d = %v, want %v", sc.gen, got, want)
			}
			if len(sc.take()) != 0 {
				t.Fatal("scores left after intersect")
			}
			sc.add(3, 1)
			sc.add(3, 2)
			if got := sc.take(); !reflect.DeepEqual(got, []scoredDoc{{3, 3}}) {
				t.Fatalf("take = %v", got)
			}
		}
	}
}

// Facet counts equal a count over the documents themselves, also when
// documents of older segments are replaced.
func TestFacetCountsMatchDocuments(t *testing.T) {
	c := &updateCorpus{rng: rand.New(rand.NewSource(3)), docs: map[string]domain.Document{}, ops: domain.PublicScope()}
	for i := range 120 {
		id := fmt.Sprintf("doc%03d", i)
		c.put(id)
		if i%2 == 0 { // the same facets except for the topic
			d := c.docs[id]
			topic := []string{"", "db", "ops"}[i%3]
			d.Topic, d.Category, d.Tags = &topic, "guide", []string{"same"}
			c.docs[id] = d
		}
	}
	eng := analyzer.NewBuiltinEngine()
	root := t.TempDir()
	idx := NewInMemory("", eng)
	first, err := BuildSnapshotInDir(filepath.Join(root, "g1"), "g1", 1, 1, eng, c.list(), nil)
	if err != nil {
		t.Fatal(err)
	}
	idx.SwapSnapshot(first)
	changed := map[string]bool{}
	for i := 0; i < 120; i += 17 {
		id := fmt.Sprintf("doc%03d", i)
		c.put(id)
		changed[id] = true
	}
	next, err := idx.BuildNext(filepath.Join(root, "g2"), "g2", 2, 2, c.list(), changed, nil)
	if err != nil {
		t.Fatal(err)
	}
	idx.SwapSnapshot(next)
	defer idx.Close()
	if len(next.parts) < 2 {
		t.Fatal("the update did not add a segment")
	}
	var docs []scoredDoc
	want := newFacetCounts()
	for id := range uint32(next.total) {
		if next.liveMask[id] && id%3 > 0 {
			docs = append(docs, scoredDoc{docID: id})
			want.add(next.doc(id), 1)
		}
	}
	c.rng.Shuffle(len(docs), func(i, j int) { docs[i], docs[j] = docs[j], docs[i] })
	got := newFacetCounts()
	next.addIndexed(got, docs)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("facets = %v, want %v", got, want)
	}
	if len(want.tag) < 3 || len(want.category) < 3 || len(want.topic) < 2 {
		t.Fatalf("too few facets to compare: %v", want)
	}
}

func TestCheckSegmentFile(t *testing.T) {
	eng := analyzer.NewBuiltinEngine()
	dir := t.TempDir()
	s, err := BuildSnapshotInDir(dir, "g", 1, 1, eng, []domain.Document{makeTestDoc("a", "A", "body", "guide", domain.PublicScope(), "a.md")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, segmentFileName)
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	try := func(name string, data []byte, ok bool) {
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := checkSegmentFile(path); (err == nil) != ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	try("intact", good, true)
	for _, at := range []int{0, len(good) / 2, len(good) - 5, len(good) - 1} {
		bad := append([]byte(nil), good...)
		bad[at] ^= 1
		try(fmt.Sprintf("byte %d changed", at), bad, false)
	}
	try("last byte missing", good[:len(good)-1], false)
	try("header only", good[:segHeaderSize], false)
	try("empty", nil, false)
}
