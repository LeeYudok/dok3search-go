package index

import (
	"slices"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func TestSentenceFindsDocumentsWithSomeOfItsWords(t *testing.T) {
	idx := NewInMemory("gen-any", analyzer.NewBuiltinEngine())
	for _, d := range [][3]string{
		{"all", "Jobs", "Limit the number of jobs that run at the same time."},
		{"some", "Concurrency", "Limiting a job: one run per group."},
		{"one", "Time zones", "How to set the time and the same number for the clock."},
		{"none", "Colors", "How do I make the sky blue?"},
		{"filler1", "a", "run time"}, {"filler2", "b", "run time"}, {"filler3", "c", "run time"},
	} {
		idx.UpsertDocument(makeTestDoc(d[0], d[1], d[2], "guide", domain.PublicScope(), d[0]+".md"))
	}
	idx.Commit(nil)
	search := func(q string, fuzzy bool) []string {
		got := []string{}
		for _, h := range idx.Search(domain.AnonymousPublic(), domain.SearchRequest{Query: q, Fuzzy: &fuzzy, Limit: 10}).Hits {
			got = append(got, h.DocumentID)
		}
		return got
	}
	// "limiting" and "job" are other forms of the words; "how do I" finds nothing.
	got := search("how do I limit the concurrent jobs", true)
	if len(got) < 2 || slices.Contains(got, "none") || !slices.Contains(got, "all") || !slices.Contains(got, "some") {
		t.Errorf("sentence: got %v, want all and some, not none", got)
	}
	if got := search("limit number of jobs", true); len(got) == 0 || got[0] != "all" {
		t.Errorf("all words: got %v, want all first", got)
	}
	if got := search("concurency limit", true); len(got) == 0 || got[0] != "some" {
		t.Errorf("misspelled: got %v, want some first", got)
	}
	if got := search("how do I limit the concurrent jobs", false); len(got) != 0 {
		t.Errorf("exact: got %v, want nothing", got)
	}
}
