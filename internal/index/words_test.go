package index

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// TestPhraseIndexMatchesTextSearch: for random texts and phrases cut out of
// them, the positional index accepts exactly the documents whose normalized
// text holds the phrase.
func TestPhraseIndexMatchesTextSearch(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	words := []string{"Dead", "tuples", "a", "value", "전환", "절차를", "write", "log", "x_1", "ÉCOLE", "İx", "e\u0301", strings.Repeat("long", 40), "\xff"}
	gaps := []string{" ", " ", " ", "\n\n ", "-", ".", ", ", " - ", "", "\u00a0", "/"}
	text := func(n int) string {
		var b strings.Builder
		for range n {
			b.WriteString(words[rng.Intn(len(words))])
			b.WriteString(gaps[rng.Intn(len(gaps))])
		}
		return b.String()
	}
	var docs []domain.Document
	for i := range 100 {
		docs = append(docs, makeTestDoc(fmt.Sprintf("d%03d", i), text(rng.Intn(5)), text(rng.Intn(120)), "guide", domain.PublicScope(), fmt.Sprintf("%d.md", i)))
	}
	for _, memory := range []int{0, runMemory} {
		s, err := buildSnapshot("", "g", 1, 1, analyzer.NewBuiltinEngine(), docs, nil, memory)
		if err != nil {
			t.Fatal(err)
		}
		quick, body := make([]string, len(s.Docs)), make([]string, len(s.Docs))
		for i := range s.Docs {
			quick[i] = normalizePhraseText(quickText(&s.Docs[i]))
			body[i] = normalizePhraseText(s.loadDocBody(uint32(i)))
		}
		answered, read := 0, 0
		for n := range 1500 {
			src := normalizePhraseText(docs[rng.Intn(len(docs))].Body)
			if n%5 == 0 {
				src = normalizePhraseText(text(4))
			}
			if src == "" {
				continue
			}
			lo := rng.Intn(len(src))
			phrase := normalizePhraseText(src[lo:min(len(src), lo+1+rng.Intn(24))]) // may cut words and runes
			m, ok := s.findPhrase(phrase)
			if !ok {
				continue
			}
			answered++
			for id := range s.Docs {
				want := strings.Contains(quick[id], phrase) || strings.Contains(body[id], phrase)
				if m.yes[id] && !want || want && !m.yes[id] && !m.check[id] {
					t.Fatalf("memory %d, phrase %q, doc %d: text search %v, index yes=%v check=%v", memory, phrase, id, want, m.yes[id], m.check[id])
				}
				if m.check[id] {
					read++
				}
			}
		}
		if answered < 1000 {
			t.Errorf("only %d phrases were answered from the index", answered)
		}
		t.Logf("memory %d: %d phrases answered, %d document reads", memory, answered, read)
	}
}

func TestPlainPhraseNeedsNoBody(t *testing.T) {
	docs := []domain.Document{
		makeTestDoc("a", "A", "the Write-Ahead  Log and dead\ntuples", "guide", domain.PublicScope(), "a.md"),
		makeTestDoc("b", "B", "write ahead log; dead, tuples", "guide", domain.PublicScope(), "b.md"),
	}
	s := BuildSnapshot("g", 1, 1, analyzer.NewBuiltinEngine(), docs)
	for phrase, want := range map[string][2]bool{"write-ahead log": {true, false}, "write ahead log": {false, true}, "dead tuple": {true, false}, "ead tuples": {true, false}, "absent words": {}} {
		m, ok := s.findPhrase(phrase)
		if !ok || m.check[0] || m.check[1] || m.yes[0] != want[0] || m.yes[1] != want[1] {
			t.Errorf("%q: ok=%v yes=%v check=%v, want %v without checks", phrase, ok, m.yes, m.check, want)
		}
	}
}
