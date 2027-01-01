package index

import (
	"math"
	"slices"
	"unicode/utf8"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
)

const (
	// minWordShare is the share of a query, by the weight of its words, that a
	// document must contain.
	minWordShare = 0.3
	// formBoost ranks another inflection of a word below the word itself.
	formBoost = 0.8
	// phrasingBoost is for words such as "how" and 방법.
	phrasingBoost = 0.5
)

// scoreAnyWords returns the allowed documents that contain a good part of a
// query of two or more words. Rare words weigh more, and a document ranks by
// its scores for the words times the share of the query it contains, so those
// with all words come first. It returns nil for a single word.
func (s *Snapshot) scoreAnyWords(eng *analyzer.Engine, sc *scoreScratch, words []string, allowed []bool) []scoredDoc {
	type step struct {
		clause wordClause
		weight float64
		cost   int
	}
	var steps []step
	var phrasing []wordClause
	seen := make(map[string]bool)
	for _, q := range eng.QueryWords(words) {
		c := newWordClause(eng, q)
		c.english = 1 // the share of the words orders the documents here
		if seen[c.whole] {
			continue
		}
		seen[c.whole] = true
		if q.Optional || analyzer.IsEnglishPhrasing(c.whole) {
			phrasing = append(phrasing, c)
			continue
		}
		steps = append(steps, step{clause: c})
	}
	if len(steps) < 2 {
		return nil
	}
	total := 0.0
	for i := range steps {
		st := &steps[i]
		s.addForms(&st.clause)
		st.cost = s.postings(st.clause)
		df := float64(min(st.cost, s.live))
		st.weight = math.Log(1 + (float64(s.live)-df+0.5)/(df+0.5))
		total += st.weight
	}
	slices.SortStableFunc(steps, func(a, b step) int { return a.cost - b.cost })

	need := total*minWordShare - 1e-9
	sums, shares := s.getScratch(), s.getScratch()
	defer s.putScratch(sums)
	defer s.putScratch(shares)
	defer sums.restart(1)
	defer shares.restart(1)
	rest := total
	var found []bool
	for _, st := range steps {
		mask := allowed
		if rest < need {
			// A document with none of the words so far cannot reach need, so
			// the common words are only scored for the documents found.
			if found == nil {
				found = make([]bool, s.total)
				for _, id := range shares.dirty {
					found[id] = true
				}
			}
			mask = found
		}
		list := s.scoreClause(sc, st.clause, mask)
		if st.cost == 0 {
			list = s.scoreSynonyms(sc, st.clause, mask)
		}
		for _, d := range list {
			sums.add(d.docID, d.score)
			shares.add(d.docID, st.weight)
		}
		rest -= st.weight
	}
	if len(phrasing) > 0 {
		if found == nil {
			found = make([]bool, s.total)
		}
		for _, id := range shares.dirty {
			found[id] = shares.scores[id] >= need
		}
		for _, c := range phrasing {
			for _, d := range s.scoreClause(sc, c, found) {
				sums.add(d.docID, phrasingBoost*d.score)
			}
		}
	}
	var out []scoredDoc
	for _, id := range shares.dirty {
		if share := shares.scores[id]; share >= need {
			out = append(out, scoredDoc{docID: id, score: sums.scores[id] * share / total})
		}
	}
	return out
}

// addForms adds the inflections of an English word that the index has, or
// words of similar spelling for a word it does not have.
func (s *Snapshot) addForms(c *wordClause) {
	if len(c.dict) > 0 {
		return
	}
	for _, f := range analyzer.EnglishForms(c.whole) {
		if s.termPostings(f) > 0 {
			c.forms = append(c.forms, f)
		}
	}
	if len(c.synonyms) == 0 && s.postings(*c) == 0 {
		c.forms = s.similarTerms(c.whole)
	}
}

// similarTerms returns terms within one or two edits of a word of four or more
// letters.
func (s *Snapshot) similarTerms(word string) []string {
	n := utf8.RuneCountInString(word)
	if n < 4 {
		return nil
	}
	maxDist := 1
	if n >= 7 {
		maxDist = 2
	}
	var out []string
	for _, field := range [...]int{fieldTitle, fieldSymbols, fieldBody} {
		for _, t := range s.fuzzyLookupTerms(field, word, maxDist, 12) {
			if !slices.Contains(out, t) {
				out = append(out, t)
			}
		}
	}
	return out
}
