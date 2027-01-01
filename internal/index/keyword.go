package index

import (
	"encoding/binary"
	"math"
	"slices"
	"strings"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
)

// scoreScratch adds up scores by document number. It holds one slot for every
// document, so adding is an array access and starting over costs nothing: a
// slot counts only while its stamp is the current one.
type scoreScratch struct {
	scores []float64
	seen   []uint32
	dirty  []uint32 // documents with a score, in no particular order
	gen    uint32
	within []bool // see keepWithin; all false between uses
}

func (s *Snapshot) getScratch() *scoreScratch {
	select {
	case sc := <-s.scratchPool:
		if len(sc.scores) == s.total {
			sc.restart(1)
			return sc
		}
	default:
	}
	return &scoreScratch{
		scores: make([]float64, s.total),
		seen:   make([]uint32, s.total),
		dirty:  make([]uint32, 0, 64),
		gen:    1,
	}
}

func (s *Snapshot) putScratch(sc *scoreScratch) {
	select {
	case s.scratchPool <- sc:
	default:
	}
}

// restart forgets all scores and reserves n consecutive stamps from sc.gen.
func (sc *scoreScratch) restart(n int) {
	if sc.gen > math.MaxUint32-uint32(n)-1 {
		clear(sc.seen)
		sc.gen = 0
	}
	sc.gen++
	sc.dirty = sc.dirty[:0]
}

func (sc *scoreScratch) add(docID uint32, score float64) {
	if sc.seen[docID] != sc.gen {
		sc.seen[docID] = sc.gen
		sc.scores[docID] = score
		sc.dirty = append(sc.dirty, docID)
	} else {
		sc.scores[docID] += score
	}
}

// raise sets the score of a document to score if it is lower.
func (sc *scoreScratch) raise(docID uint32, score float64) {
	if sc.seen[docID] != sc.gen {
		sc.add(docID, score)
	} else {
		sc.scores[docID] = max(sc.scores[docID], score)
	}
}

func (sc *scoreScratch) addAll(list []scoredDoc) {
	for _, d := range list {
		sc.add(d.docID, d.score)
	}
}

// take returns the scores and starts over.
func (sc *scoreScratch) take() []scoredDoc {
	out := make([]scoredDoc, len(sc.dirty))
	for i, docID := range sc.dirty {
		out[i] = scoredDoc{docID: docID, score: sc.scores[docID]}
	}
	sc.restart(1)
	return out
}

// intersect returns the documents found in every list with their scores added
// up in list order.
func (sc *scoreScratch) intersect(lists [][]scoredDoc) []scoredDoc {
	if len(lists) == 0 {
		return nil
	}
	if len(lists) == 1 {
		return lists[0]
	}
	sc.restart(len(lists))
	// A document of the first i lists carries the i-th stamp.
	for _, d := range lists[0] {
		sc.seen[d.docID] = sc.gen
		sc.scores[d.docID] = d.score
	}
	var out []scoredDoc
	for i, list := range lists[1:] {
		last := i == len(lists)-2
		for _, d := range list {
			if sc.seen[d.docID] != sc.gen {
				continue
			}
			sc.seen[d.docID] = sc.gen + 1
			sc.scores[d.docID] += d.score
			if last {
				out = append(out, scoredDoc{docID: d.docID, score: sc.scores[d.docID]})
			}
		}
		sc.gen++
	}
	sc.restart(1)
	return out
}

// keepWithin returns a mask of the documents in list. The caller clears it
// with dropWithin.
func (sc *scoreScratch) keepWithin(list []scoredDoc) []bool {
	if sc.within == nil {
		sc.within = make([]bool, len(sc.scores))
	}
	for _, d := range list {
		sc.within[d.docID] = true
	}
	return sc.within
}

func (sc *scoreScratch) dropWithin(list []scoredDoc) {
	for _, d := range list {
		sc.within[d.docID] = false
	}
}

// keywordFields are the fields a query word is looked up in.
var keywordFields = [...]int{fieldTitle, fieldSymbols, fieldTagsText, fieldPathText, fieldSummary, fieldBody}

// scoreWord adds the scores of an indexed term in all keyword fields.
func (s *Snapshot) scoreWord(sc *scoreScratch, term string, boost float64, allowed []bool) {
	for _, field := range keywordFields {
		s.scoreTerm(sc, field, term, boost, allowed)
	}
}

// scoreTerm adds the BM25 score of term in field for every allowed document.
// allowed is never nil when the snapshot has dead documents, and never allows
// a dead document.
func (s *Snapshot) scoreTerm(sc *scoreScratch, field int, term string, boost float64, allowed []bool) {
	var buf [8][]byte
	posts := buf[:0]
	df := 0
	for i := range s.parts {
		p := &s.parts[i]
		n, post, _ := p.lookupTerm(field, term)
		posts = append(posts, post)
		df += int(n)
		if p.dead != nil {
			// The document frequency must not count dead documents.
			df -= p.deadPostings(post)
		}
	}
	if df == 0 {
		return
	}
	idf := math.Log(1.0 + (float64(s.live)-float64(df)+0.5)/(float64(df)+0.5))
	avgLen := s.AvgFieldLen[field]
	weight := fieldWeights[field] * boost
	for i, post := range posts {
		if len(post) == 0 {
			continue
		}
		p := &s.parts[i]
		base, n := p.base, len(p.docs)
		lens := p.segData[int(p.fieldLensOff)+field*n*4:][:n*4]
		mask := allowed
		if mask != nil {
			mask = mask[base:][:n]
		}
		// This is the hot loop of a keyword search: the postings are decoded
		// in place instead of through forEachPosting.
		var id uint32
		for len(post) > 0 {
			delta, k := uint64(post[0]), 1
			if delta >= 0x80 {
				if delta, k = binary.Uvarint(post); k <= 0 {
					break
				}
			}
			post = post[k:]
			id += uint32(delta >> 1)
			freq := uint64(1)
			if delta&1 == 0 {
				if len(post) == 0 {
					break
				}
				if freq, k = uint64(post[0]), 1; freq >= 0x80 {
					if freq, k = binary.Uvarint(post); k <= 0 {
						break
					}
				}
				post = post[k:]
			}
			if mask != nil && !mask[id] {
				continue
			}
			tf := float64(uint32(freq))
			dl := float64(binary.LittleEndian.Uint32(lens[id*4:]))
			denom := tf + bm25K1*(1.0-bm25B+bm25B*(dl/avgLen))
			sc.add(base+id, weight*idf*((tf*(bm25K1+1.0))/denom))
		}
	}
}

// deadPostings counts the dead documents in a posting list.
func (p *segPart) deadPostings(post []byte) int {
	n := 0
	forEachPosting(post, func(id, _ uint32) {
		if p.dead.has(id) {
			n++
		}
	})
	return n
}

// wordClause is a query word with the other forms it may be written in.
type wordClause struct {
	whole string
	// parts are the components of an identifier: all must occur.
	parts []string
	// stem is a Korean word without its ending; koParts are the words of a
	// Korean compound: all must occur.
	stem    string
	koParts []string
	// dict are the parts a dictionary found in a Korean word: all must occur,
	// each in Korean or in English.
	dict     []analyzer.QueryPart
	english  float64 // boost of the English forms in dict
	optional bool
	// forms are other inflections or spellings of an English word.
	forms []string
	// synonyms count only for a word that is found in no other form.
	synonyms []string
}

func newWordClause(eng *analyzer.Engine, q analyzer.QueryWord) wordClause {
	w := q.Word
	c := wordClause{whole: strings.ToLower(w), dict: q.Parts, english: englishBoost, optional: q.Optional}
	c.synonyms = eng.Synonyms().Expand(c.whole)
	if len(c.dict) > 0 {
		return c
	}
	if comps := analyzer.IdentifierComponents(w); len(comps) > 1 {
		for _, comp := range comps {
			c.parts = append(c.parts, strings.ToLower(comp))
		}
	}
	ko := analyzer.KoreanExpansions(c.whole)
	switch {
	case len(ko) == 1:
		c.stem = ko[0]
	case len(ko) >= 3 && strings.HasPrefix(c.whole, ko[0]):
		c.stem, c.koParts = ko[0], ko[1:]
	case len(ko) > 1:
		c.koParts = ko
	}
	return c
}

// postings estimates the work of scoring the clause from its posting lists.
func (s *Snapshot) postings(c wordClause) int {
	rarest := func(terms []string) int {
		n := 0
		for i, t := range terms {
			if df := s.termPostings(t); i == 0 || df < n {
				n = df
			}
		}
		return n
	}
	n := s.termPostings(c.whole) + rarest(c.parts) + rarest(c.koParts)
	for _, f := range c.forms {
		n += s.termPostings(f)
	}
	if c.stem != "" {
		n += s.termPostings(c.stem)
	}
	for i, p := range c.dict {
		if df := s.partPostings(p); i == 0 || df < n {
			n = df
		}
	}
	return n
}

// scoreClause returns the allowed documents that match the clause without its
// synonyms.
func (s *Snapshot) scoreClause(sc *scoreScratch, c wordClause, allowed []bool) []scoredDoc {
	all := func(terms []string) []scoredDoc {
		lists := make([][]scoredDoc, len(terms))
		for i, t := range terms {
			s.scoreWord(sc, t, 0.9, allowed)
			if lists[i] = sc.take(); len(lists[i]) == 0 {
				return nil
			}
		}
		return sc.intersect(lists)
	}
	if len(c.dict) > 0 {
		return s.scoreDictClause(sc, c, allowed)
	}
	parts, koParts := all(c.parts), all(c.koParts)
	s.scoreWord(sc, c.whole, 1.0, allowed)
	for _, f := range c.forms {
		s.scoreWord(sc, f, formBoost, allowed)
	}
	sc.addAll(parts)
	if c.stem != "" {
		s.scoreWord(sc, c.stem, 0.95, allowed)
	}
	sc.addAll(koParts)
	return sc.take()
}

// englishBoost ranks a document in the language of the query above one that has
// only the English words for it.
const englishBoost = 0.6

func (s *Snapshot) scoreDictClause(sc *scoreScratch, c wordClause, allowed []bool) []scoredDoc {
	// The rarest part comes first, so that the others only have to score the
	// documents that are left.
	order := make([]int, len(c.dict))
	for i := range order {
		order[i] = i
	}
	if len(order) > 1 {
		cost := make([]int, len(order))
		for i, p := range c.dict {
			cost[i] = s.partPostings(p)
		}
		slices.SortStableFunc(order, func(a, b int) int { return cost[a] - cost[b] })
	}
	lists := make([][]scoredDoc, len(c.dict))
	// The caller may use the mask of sc, so this one is separate.
	var left []bool
	for n, i := range order {
		mask := allowed
		if n > 0 {
			if left == nil {
				left = make([]bool, len(sc.scores))
			} else {
				clear(left)
			}
			for _, d := range lists[order[n-1]] {
				left[d.docID] = true
			}
			mask = left
		}
		if lists[i] = s.scorePart(sc, c.dict[i], c.english, c.optional, mask); len(lists[i]) == 0 {
			lists = nil
			break
		}
	}
	parts := sc.intersect(lists)
	if len(c.dict) == 1 && c.dict[0].Text == c.whole {
		return parts
	}
	s.scoreWord(sc, c.whole, 1.0, allowed)
	sc.addAll(parts)
	return sc.take()
}

// scorePart scores the documents with a part of a Korean word. The English forms
// are one word to the reader, so only the best of them counts. Those of an
// optional word are not looked up in the body, where words such as "use" are in
// almost every document.
func (s *Snapshot) scorePart(sc *scoreScratch, p analyzer.QueryPart, english float64, optional bool, allowed []bool) []scoredDoc {
	fields := keywordFields[:]
	if optional {
		fields = fields[:len(fields)-1]
	}
	var best []scoredDoc
	for _, en := range p.English {
		for _, field := range fields {
			s.scoreTerm(sc, field, en, english, allowed)
		}
		found := sc.take()
		if len(best) == 0 {
			best = found
			continue
		}
		sc.addAll(best)
		for _, d := range found {
			sc.raise(d.docID, d.score)
		}
		best = sc.take()
	}
	s.scoreWord(sc, p.Text, 0.95, allowed)
	sc.addAll(best)
	return sc.take()
}

func (s *Snapshot) partPostings(p analyzer.QueryPart) int {
	n := s.termPostings(p.Text)
	for _, en := range p.English {
		n += s.termPostings(en)
	}
	return n
}

// termPostings returns the number of postings of term in all keyword fields,
// without those of dead documents: scores must not depend on them.
func (s *Snapshot) termPostings(term string) int {
	n := 0
	for _, field := range keywordFields {
		for i := range s.parts {
			p := &s.parts[i]
			df, post, _ := p.lookupTerm(field, term)
			n += int(df)
			if p.dead != nil {
				n -= p.deadPostings(post)
			}
		}
	}
	return n
}

func (s *Snapshot) scoreSynonyms(sc *scoreScratch, c wordClause, allowed []bool) []scoredDoc {
	for _, syn := range c.synonyms {
		s.scoreWord(sc, syn, 0.55, allowed)
	}
	return sc.take()
}

// scoreWords returns the allowed documents that match every word. The rarest
// words go first, so the common ones are scored only for the documents that
// are still in question.
func (s *Snapshot) scoreWords(eng *analyzer.Engine, sc *scoreScratch, words []string, allowed []bool) []scoredDoc {
	type step struct {
		clause wordClause
		cost   int
		word   int
	}
	var steps []step
	var optional []wordClause
	query := eng.QueryWords(words)
	for _, q := range query {
		clause := newWordClause(eng, q)
		if q.Optional {
			optional = append(optional, clause)
			continue
		}
		st := step{clause: clause, word: len(steps)}
		if len(query) > 1 {
			st.cost = s.postings(clause)
		}
		steps = append(steps, st)
	}
	slices.SortStableFunc(steps, func(a, b step) int { return a.cost - b.cost })
	lists := make([][]scoredDoc, len(steps))
	var left []scoredDoc // documents that match all words so far
	scored := make(map[string][]scoredDoc, len(steps))
	for i, st := range steps {
		if list, ok := scored[st.clause.whole]; ok { // a repeated word
			lists[st.word] = list
			continue
		}
		mask := allowed
		if i > 0 {
			mask = sc.keepWithin(left)
		}
		list := s.scoreClause(sc, st.clause, mask)
		if len(list) == 0 && len(st.clause.synonyms) > 0 {
			// Synonyms are for words found nowhere, not for words that are
			// only missing in the documents left.
			if i == 0 || len(s.scoreClause(sc, st.clause, allowed)) == 0 {
				list = s.scoreSynonyms(sc, st.clause, mask)
			}
		}
		if i > 0 {
			sc.dropWithin(left)
		}
		if len(list) == 0 {
			return nil
		}
		lists[st.word], left, scored[st.clause.whole] = list, list, list
	}
	// Scores are added in the order of the query, not of the steps: the sum of
	// floating point numbers depends on it.
	found := sc.intersect(lists)
	if len(optional) == 0 || len(found) == 0 {
		return found
	}
	mask := sc.keepWithin(found)
	extra := make([][]scoredDoc, len(optional))
	clear(scored) // those lists are of other documents
	for i, c := range optional {
		list, ok := scored[c.whole]
		if !ok {
			list = s.scoreClause(sc, c, mask)
			scored[c.whole] = list
		}
		extra[i] = list
	}
	sc.dropWithin(found)
	sc.addAll(found)
	for _, list := range extra {
		sc.addAll(list)
	}
	return sc.take()
}

// scoreMostWords returns the allowed documents within the filters that match as
// many of the words as any of them does. It is for queries with Korean words.
func (s *Snapshot) scoreMostWords(eng *analyzer.Engine, sc *scoreScratch, words []string, allowed []bool, within func(docID uint32) bool) []scoredDoc {
	var clauses []wordClause
	korean := false
	seen := make(map[string]bool)
	for _, q := range eng.QueryWords(words) {
		c := newWordClause(eng, q)
		if q.Optional || seen[c.whole] {
			continue
		}
		seen[c.whole] = true
		korean = korean || len(q.Parts) > 0
		clauses = append(clauses, c)
	}
	if !korean || len(clauses) < 2 {
		return nil
	}
	mask := allowed
	if within != nil {
		mask = make([]bool, s.total)
		for i := range mask {
			mask[i] = (allowed == nil || allowed[i]) && within(uint32(i))
		}
	}
	matched := make(map[uint32]int)
	most := 0
	lists := make([][]scoredDoc, len(clauses))
	for i, c := range clauses {
		lists[i] = s.scoreClause(sc, c, mask)
		for _, d := range lists[i] {
			matched[d.docID]++
			most = max(most, matched[d.docID])
		}
	}
	for _, list := range lists {
		for _, d := range list {
			if matched[d.docID] == most {
				sc.add(d.docID, d.score)
			}
		}
	}
	return sc.take()
}

// scoreBM25Candidates returns the allowed documents that match the query. The
// caller applies its filters to them; within, unless nil, tells whether a
// document will pass. With fuzzy, a query with Korean words that no such document
// matches completely returns those that match the most words.
func (s *Snapshot) scoreBM25Candidates(eng *analyzer.Engine, freeQuery string, fuzzy bool, allowed []bool, within func(docID uint32) bool) []scoredDoc {
	if freeQuery == "" {
		return nil
	}
	sc := s.getScratch()
	defer s.putScratch(sc)

	if analyzer.IsChosungQuery(freeQuery) {
		for _, tok := range strings.Fields(freeQuery) {
			s.scoreTerm(sc, fieldTitleChosung, tok, 1.0, allowed)
		}
		if len(sc.dirty) > 0 {
			return positive(sc.take())
		}
	}

	words := analyzer.Words(freeQuery)
	if len(words) > 0 {
		var found []scoredDoc
		if fuzzy {
			found = s.scoreAnyWords(eng, sc, words, allowed)
		}
		if len(found) == 0 {
			found = s.scoreWords(eng, sc, words, allowed)
		}
		passes := func(d scoredDoc) bool { return within == nil || within(d.docID) }
		if fuzzy && eng.UsesDictionary() && !slices.ContainsFunc(found, passes) {
			if most := s.scoreMostWords(eng, sc, words, allowed, within); len(most) > 0 {
				// The caller still counts the documents outside the filters.
				found = append(found, most...)
			}
		}
		if len(found) > 0 {
			return positive(found)
		}
	}
	if !fuzzy {
		return nil
	}

	// Levenshtein fuzzy fallback over sorted term dictionaries before char n-gram fallback.
	for _, w := range words {
		for _, t := range s.similarTerms(strings.ToLower(w)) {
			s.scoreWord(sc, t, 0.45, allowed)
		}
	}
	if len(sc.dirty) > 0 {
		return positive(sc.take())
	}

	// Character n-gram fallback when primary terms and Levenshtein fuzzy yield no hits.
	grams := 0
	seenGram := make(map[string]bool)
	for _, g := range analyzer.GenerateCharNgrams(freeQuery) {
		if seenGram[g] {
			continue
		}
		seenGram[g] = true
		grams++
		s.eachPosting(fieldBodyNgram, g, func(docID, _ uint32) {
			if allowed == nil || allowed[docID] {
				sc.add(docID, 1)
			}
		})
	}
	minRequired := grams
	if minRequired > 2 {
		minRequired = (grams*2 + 2) / 3
	}
	hits := sc.take()
	out := hits[:0]
	for _, h := range hits {
		if h.score >= float64(minRequired) {
			out = append(out, scoredDoc{docID: h.docID, score: h.score * fieldWeights[fieldBodyNgram]})
		}
	}
	return out
}

// positive drops documents without a positive score.
func positive(list []scoredDoc) []scoredDoc {
	return slices.DeleteFunc(list, func(d scoredDoc) bool { return !(d.score > 0) })
}
