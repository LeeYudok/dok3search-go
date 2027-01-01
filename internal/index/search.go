package index

import (
	"cmp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

const (
	bm25K1 = 1.2
	bm25B  = 0.75
)

type scoredDoc struct {
	docID uint32
	score float64
}

func (s *Snapshot) getScratch() *scoreScratch {
	n := s.total
	select {
	case sc := <-s.scratchPool:
		if len(sc.scores) == n {
			sc.gen++
			if sc.gen == 0 {
				clear(sc.seen)
				sc.gen = 1
			}
			sc.dirty = sc.dirty[:0]
			return sc
		}
	default:
	}
	return &scoreScratch{
		scores: make([]float64, n),
		seen:   make([]uint32, n),
		dirty:  make([]uint32, 0, 64),
		gen:    1,
	}
}

func (s *Snapshot) putScratch(sc *scoreScratch) {
	if sc == nil || len(sc.scores) != s.total {
		return
	}
	select {
	case s.scratchPool <- sc:
	default:
	}
}

// Search executes an ACL-scoped search over the active immutable Snapshot (lock-free).
func (idx *Index) Search(principal domain.Principal, req domain.SearchRequest) domain.SearchResponse {
	norm := req.Normalized()
	if resp, ok := idx.modelSearch(principal, norm); ok {
		return resp
	}
	snap := idx.acquire()
	defer snap.release()
	return snap.Search(idx.engine, principal, norm)
}

// Search executes an ACL-scoped search against this Snapshot.
func (s *Snapshot) Search(eng *analyzer.Engine, principal domain.Principal, req domain.SearchRequest) domain.SearchResponse {
	return s.search(eng, principal, req, extras{})
}

func (s *Snapshot) search(eng *analyzer.Engine, principal domain.Principal, req domain.SearchRequest, x extras) domain.SearchResponse {
	delta := x.delta
	if eng == nil {
		eng = analyzer.NewBuiltinEngine()
	}
	norm := req.Normalized()
	effectiveScopes := principal.EffectiveScopes(norm.RequestedScope)

	emptyResp := domain.SearchResponse{
		Query:               norm.Query,
		Page:                norm.Page,
		Limit:               norm.Limit,
		TotalHits:           0,
		TotalPages:          0,
		TotalUnfilteredHits: 0,
		CategoryCounts:      []domain.CategoryCount{},
		TopicCounts:         []domain.TopicCount{},
		RelatedSearches:     []string{},
		Hits:                []domain.SearchHit{},
		Snapshot:            s.Meta,
	}
	hasLive := delta != nil && len(delta.Matches) > 0
	if len(effectiveScopes) == 0 || (s.live == 0 && !hasLive) {
		return emptyResp
	}

	// Fast ACL path: when every doc is public and caller has public scope, skip allocating allowed mask.
	var allowed []bool
	allowedCount := 0
	allAllowed := false
	if s.allPublic && !hasLive {
		for _, sc := range effectiveScopes {
			if sc.String() == "public" {
				allAllowed = true
				allowed = s.liveMask
				allowedCount = s.live
				break
			}
		}
		if !allAllowed {
			return emptyResp
		}
	} else {
		allowed = make([]bool, s.total)
		for i := range s.parts {
			p := &s.parts[i]
			for _, scope := range effectiveScopes {
				for _, id := range p.docsByScope[scope.String()] {
					if docID := p.base + id; !allowed[docID] && !p.dead.has(id) {
						allowed[docID] = true
						allowedCount++
					}
				}
			}
		}
		if allowedCount == 0 && !hasLive {
			return emptyResp
		}
	}

	ops := domain.ParseQueryOperators(norm.Query)
	freeQuery := strings.TrimSpace(ops.FreeQuery)

	var candidates []scoredDoc

	if freeQuery == "" && len(ops.PathTerms) == 0 && len(ops.ExtTerms) == 0 && len(ops.SymbolTerms) == 0 {
		candidates = s.allCandidates(allowed, allowedCount)
	} else if norm.SearchMode == domain.ModeIdent {
		candidates = s.scoreIdentMode(freeQuery, allowed)
	} else if norm.SearchMode == domain.ModeSemantic {
		candidates = s.scoreSemanticMode(s.similarities(eng, freeQuery, allowed, norm.Filters, x), allowed)
	} else if norm.SearchMode == domain.ModeHybrid {
		keyword := s.scoreBM25Candidates(eng, freeQuery, norm.WantsFuzzy(), allowed)
		sims := s.similarities(eng, freeQuery, allowed, norm.Filters, x)
		if norm.Fusion == domain.FusionRRF {
			candidates = s.scoreHybridRRF(keyword, sims, allowed, norm.Filters)
		} else {
			candidates = s.scoreHybridMode(keyword, sims, allowed)
		}
	} else if freeQuery == "" {
		candidates = s.allCandidates(allowed, allowedCount)
	} else {
		candidates = s.scoreBM25Candidates(eng, freeQuery, norm.WantsFuzzy(), allowed)
	}

	// Apply inline operators + quoted phrases + non-category filters (language, source_id, tags, date).
	unfiltered := make([]scoredDoc, 0, len(candidates))
	preMatched := s.operatorAndPhraseMatchesInDocOrder(candidates, ops)
	for ci, c := range candidates {
		doc := s.doc(c.docID)
		if delta != nil && delta.state(doc) != "current" {
			continue
		}
		if preMatched != nil {
			if !preMatched[ci] {
				continue
			}
		} else if !s.matchesOperators(c.docID, doc, ops) {
			continue
		}
		if !matchesBaseFilters(doc, norm.Filters) {
			continue
		}
		unfiltered = append(unfiltered, c)
	}

	// Live candidates use virtual IDs after the immutable snapshot. They have
	// no section offsets. Merge before computing facets, ordering and pages.
	base := uint32(s.total)
	if hasLive {
		for i := range delta.Matches {
			d := &delta.Matches[i]
			if principal.Allows(d.AclScope) && matchesBaseFilters(d, norm.Filters) && len(ops.SymbolTerms) == 0 && s.matchesOperators(0, d, ops) {
				unfiltered = append(unfiltered, scoredDoc{docID: base + uint32(i), score: 1})
			}
		}
	}
	docAt := func(id uint32) *StoredDoc {
		if id < base {
			return s.doc(id)
		}
		return &delta.Matches[id-base]
	}

	// Compute ACL-safe facets over unfiltered (before category/topic filter).
	catMap := make(map[string]int, 8)
	topicMap := make(map[string]int, 8)
	tagMap := make(map[string]int, 16)
	sourceMap := make(map[string]int, 4)
	for _, c := range unfiltered {
		doc := docAt(c.docID)
		catMap[doc.Category]++
		if doc.HasTopic && doc.Topic != "" {
			topicMap[doc.Topic]++
		}
		sourceMap[doc.Source]++
		for _, t := range doc.Tags {
			if t != "" {
				tagMap[t]++
			}
		}
	}

	// Apply category & topic filters.
	var filtered []scoredDoc
	hasCatFilter := norm.Filters.Category != nil && *norm.Filters.Category != ""
	hasTopicFilter := norm.Filters.Topic != nil && *norm.Filters.Topic != ""
	if !hasCatFilter && !hasTopicFilter {
		filtered = unfiltered
	} else {
		filtered = make([]scoredDoc, 0, len(unfiltered))
		for _, c := range unfiltered {
			doc := docAt(c.docID)
			if hasCatFilter && !strings.EqualFold(doc.Category, *norm.Filters.Category) {
				continue
			}
			if hasTopicFilter && (!doc.HasTopic || !strings.EqualFold(doc.Topic, *norm.Filters.Topic)) {
				continue
			}
			filtered = append(filtered, c)
		}
	}

	// Sort filtered hits deterministically.
	// When freeQuery is empty with default relevance sort, all scores are 1.0 and
	// allCandidates already returns them in ID order.
	alreadySortedByID := !hasLive && freeQuery == "" && norm.Sort == domain.SortRelevance
	if !alreadySortedByID {
		before := func(x, y scoredDoc) bool {
			if norm.Sort == domain.SortRelevance && x.score != y.score {
				return x.score > y.score
			}
			a, b := docAt(x.docID), docAt(y.docID)
			switch norm.Sort {
			case domain.SortDateDesc:
				if a.Date != b.Date {
					return a.Date > b.Date
				}
			case domain.SortDateAsc:
				if a.Date != b.Date {
					return a.Date < b.Date
				}
			case domain.SortTitleAsc:
				al, bl := strings.ToLower(a.Title), strings.ToLower(b.Title)
				if al != bl {
					return al < bl
				}
			}
			if x.score != y.score {
				return x.score > y.score
			}
			return a.ID < b.ID
		}
		sortFirst(filtered, norm.Page*norm.Limit, before)
	}

	totalHits := len(filtered)
	totalPages := 0
	if totalHits > 0 {
		totalPages = (totalHits + norm.Limit - 1) / norm.Limit
	}

	start := (norm.Page - 1) * norm.Limit
	end := start + norm.Limit
	if start > totalHits {
		start = totalHits
	}
	if end > totalHits {
		end = totalHits
	}

	queryTerms := eng.NormalizeQueryTerms(freeQuery)
	hits := make([]domain.SearchHit, 0, end-start)
	for _, c := range filtered[start:end] {
		doc := docAt(c.docID)
		var topicPtr *string
		if doc.HasTopic {
			v := doc.Topic
			topicPtr = &v
		}
		var datePtr *string
		if doc.HasDate {
			v := doc.Date
			datePtr = &v
		}
		var samplePtr *string
		if doc.HasSamplePath {
			v := doc.SamplePath
			samplePtr = &v
		}

		var matchedSecID *string
		var matchedSecHeading *string
		var matchedLineStart *int
		if freeQuery == "" && doc.HasDefaultSec {
			v := doc.DefaultSectionID
			matchedSecID = &v
		} else if doc.HasSections {
			secs := s.loadDocSections(c.docID)
			if len(secs) > 0 {
				cands := make([]analyzer.SectionCandidate, len(secs))
				for i, sec := range secs {
					cands[i] = analyzer.SectionCandidate{
						SectionID: sec.SectionID,
						Heading:   sec.Heading,
						Body:      sec.Body,
					}
				}
				if secID, ok := analyzer.SelectMatchedSectionID(eng, freeQuery, cands); ok {
					v := secID
					matchedSecID = &v
					for _, sec := range secs {
						if sec.SectionID == secID {
							h := sec.Heading
							matchedSecHeading = &h
							if sec.LineStart > 0 {
								ls := sec.LineStart
								matchedLineStart = &ls
							}
							break
						}
					}
				}
			}
		} else if doc.HasDefaultSec {
			v := doc.DefaultSectionID
			matchedSecID = &v
		}

		snippet := ""
		if norm.WantsSnippets() {
			snippet = buildSnippet(doc.SnippetSource, queryTerms)
		}

		hits = append(hits, domain.SearchHit{
			DocumentID:            doc.ID,
			RevisionID:            doc.RevisionID,
			Title:                 doc.Title,
			Summary:               doc.Summary,
			Snippet:               snippet,
			Category:              doc.Category,
			Topic:                 topicPtr,
			Source:                doc.Source,
			Tag:                   doc.Tag,
			Tags:                  cloneStrings(doc.Tags),
			Date:                  datePtr,
			SamplePath:            samplePtr,
			AclScope:              doc.AclScope,
			HasPairedFormats:      false,
			MatchedSectionID:      matchedSecID,
			MatchedSectionHeading: matchedSecHeading,
			MatchedLineStart:      matchedLineStart,
			Score:                 float32(c.score),
		})
	}

	catCounts := buildCategoryCounts(catMap)
	topicCounts := buildTopicCounts(topicMap)
	tagFacets := buildTopFacets(tagMap, 12)
	sourceFacets := buildTopFacets(sourceMap, 12)
	related := buildRelatedSearches(tagMap, freeQuery, 6)

	return domain.SearchResponse{
		Query:               norm.Query,
		Page:                norm.Page,
		Limit:               norm.Limit,
		TotalHits:           totalHits,
		TotalPages:          totalPages,
		TotalUnfilteredHits: len(unfiltered),
		CategoryCounts:      catCounts,
		TopicCounts:         topicCounts,
		TagFacets:           tagFacets,
		SourceFacets:        sourceFacets,
		RelatedSearches:     related,
		Hits:                hits,
		Snapshot:            s.Meta,
	}
}

// sortFirst puts the first n of docs, in order, at the front. The rest keep no
// particular order: a result page does not need them sorted.
func sortFirst(docs []scoredDoc, n int, before func(x, y scoredDoc) bool) {
	if n > 0 && n < len(docs)/4 {
		// A heap of the best n seen so far with the worst of them on top.
		top := docs[:n]
		down := func(i int) {
			for {
				c := 2*i + 1
				if c >= n {
					return
				}
				if c+1 < n && before(top[c], top[c+1]) {
					c++
				}
				if !before(top[i], top[c]) {
					return
				}
				top[i], top[c] = top[c], top[i]
				i = c
			}
		}
		for i := n/2 - 1; i >= 0; i-- {
			down(i)
		}
		for i := n; i < len(docs); i++ {
			if before(docs[i], top[0]) {
				docs[i], top[0] = top[0], docs[i]
				down(0)
			}
		}
		docs = top
	}
	sort.Slice(docs, func(i, j int) bool { return before(docs[i], docs[j]) })
}

// allCandidates returns every allowed document in ID order.
func (s *Snapshot) allCandidates(allowed []bool, count int) []scoredDoc {
	out := make([]scoredDoc, 0, count)
	if len(s.parts) > 1 {
		for _, id := range s.idOrder() {
			if allowed == nil || allowed[id] {
				out = append(out, scoredDoc{docID: id, score: 1.0})
			}
		}
		return out
	}
	for id := range uint32(s.total) {
		if allowed == nil || allowed[id] {
			out = append(out, scoredDoc{docID: id, score: 1.0})
		}
	}
	return out
}

func (s *Snapshot) scoreSemanticMode(sims similarities, allowed []bool) []scoredDoc {
	var out []scoredDoc
	for i := range s.total {
		if allowed != nil && !allowed[i] {
			continue
		}
		if sim := sims.at(uint32(i)); sim > sims.semantic {
			out = append(out, scoredDoc{docID: uint32(i), score: sim})
		}
	}
	return out
}

func (s *Snapshot) scoreHybridMode(bm25List []scoredDoc, sims similarities, allowed []bool) []scoredDoc {
	maxBM25 := 0.0
	for _, c := range bm25List {
		if c.score > maxBM25 {
			maxBM25 = c.score
		}
	}
	combined := make(map[uint32]float64, len(bm25List)+16)
	for _, c := range bm25List {
		normScore := c.score
		if maxBM25 > 0 {
			normScore = c.score / maxBM25
		}
		sim := sims.at(c.docID)
		combined[c.docID] = 0.7*normScore + 0.3*max(sim, 0)
	}
	for i := range s.total {
		if allowed != nil && !allowed[i] {
			continue
		}
		docID := uint32(i)
		if _, exists := combined[docID]; exists {
			continue
		}
		if sim := sims.at(docID); sim > sims.keyless {
			combined[docID] = 0.3 * sim
		}
	}
	out := make([]scoredDoc, 0, len(combined))
	for docID, sc := range combined {
		if sc > 0 {
			out = append(out, scoredDoc{docID: docID, score: sc})
		}
	}
	return out
}

// minHybridSim is the similarity a document without a keyword match needs to
// enter a hybrid result.
const minHybridSim = 0.18

// rrfK is the rank constant of the original RRF paper.
const rrfK = 60

// scoreHybridRRF fuses the keyword and vector rankings by reciprocal rank over
// the same candidates as scoreHybridMode. Documents the filters exclude are
// removed first so they do not use up ranks. When one ranking is empty the
// order of the other is kept.
func (s *Snapshot) scoreHybridRRF(keyword []scoredDoc, sims similarities, allowed []bool, filters domain.SearchFilters) []scoredDoc {
	keyword = slices.DeleteFunc(keyword, func(c scoredDoc) bool { return !matchesBaseFilters(s.doc(c.docID), filters) })
	var vector []scoredDoc
	for i := range s.total {
		if allowed != nil && !allowed[i] || !matchesBaseFilters(s.doc(uint32(i)), filters) {
			continue
		}
		if sim := sims.at(uint32(i)); sim > sims.keyless {
			vector = append(vector, scoredDoc{docID: uint32(i), score: sim})
		}
	}
	return fuseRRF(keyword, vector)
}

// fuseRRF adds 1/(rrfK+rank) of every list a document appears in. Equal scores
// share a rank, so the outcome does not depend on the input order.
func fuseRRF(lists ...[]scoredDoc) []scoredDoc {
	fused := make(map[uint32]float64)
	for _, list := range lists {
		slices.SortFunc(list, func(a, b scoredDoc) int {
			return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.docID, b.docID))
		})
		rank := 0
		for i, c := range list {
			if i == 0 || c.score != list[i-1].score {
				rank = i + 1
			}
			fused[c.docID] += 1 / float64(rrfK+rank)
		}
	}
	out := make([]scoredDoc, 0, len(fused))
	for docID, score := range fused {
		out = append(out, scoredDoc{docID: docID, score: score})
	}
	return out
}

// maxIdentLen caps an ident query like dok3search-rs (128 bytes).
const maxIdentLen = 128

// scoreIdentMode matches documents whose body contains the query as a whole
// identifier token, following dok3search-rs: a token is a maximal run of ASCII
// letters, digits, '_' and '$', compared case-insensitively. A query that is
// not a single such token (or longer than 128 bytes) matches nothing. The
// fieldIdent postings are exact, so no body re-check is needed.
func (s *Snapshot) scoreIdentMode(query string, allowed []bool) []scoredDoc {
	// Validate the raw query before lower-casing: strings.ToLower maps some
	// non-ASCII letters (Kelvin sign) to ASCII, which rs rejects.
	raw := strings.TrimSpace(query)
	if raw == "" || len(raw) > maxIdentLen {
		return nil
	}
	for i := 0; i < len(raw); i++ {
		if !isIdentByte(raw[i]) {
			return nil
		}
	}
	target := string(appendLowerASCII(nil, raw))
	var out []scoredDoc
	s.eachPosting(fieldIdent, target, func(docID, _ uint32) {
		if allowed != nil && !allowed[docID] {
			return
		}
		out = append(out, scoredDoc{docID: docID, score: fieldWeights[fieldIdent]})
	})
	return out
}

func (s *Snapshot) scoreBM25Candidates(eng *analyzer.Engine, freeQuery string, fuzzy bool, allowed []bool) []scoredDoc {
	if freeQuery == "" {
		return nil
	}
	sc := s.getScratch()
	defer s.putScratch(sc)

	addScratch := func(docID uint32, delta float64) {
		if sc.seen[docID] != sc.gen {
			sc.seen[docID] = sc.gen
			sc.scores[docID] = delta
			sc.dirty = append(sc.dirty, docID)
		} else {
			sc.scores[docID] += delta
		}
	}

	addPostingToScratch := func(field int, term string, boost float64) {
		s.scoreTerm(field, term, boost, allowed, &sc.pairs, addScratch)
	}

	extractScratch := func() []scoredDoc {
		out := make([]scoredDoc, 0, len(sc.dirty))
		for _, docID := range sc.dirty {
			if sc.scores[docID] > 0 {
				out = append(out, scoredDoc{docID: docID, score: sc.scores[docID]})
			}
		}
		return out
	}

	if analyzer.IsChosungQuery(freeQuery) {
		for _, tok := range strings.Fields(freeQuery) {
			addPostingToScratch(fieldTitleChosung, tok, 1.0)
		}
		if len(sc.dirty) > 0 {
			return extractScratch()
		}
	}

	words := analyzer.Words(freeQuery)
	primaryFields := []int{fieldTitle, fieldSymbols, fieldTagsText, fieldPathText, fieldSummary, fieldBody}

	scoreTermIntoMap := func(dst map[uint32]float64, term string, boost float64) {
		for _, field := range primaryFields {
			s.scoreTerm(field, term, boost, allowed, &sc.pairs, func(docID uint32, score float64) { dst[docID] += score })
		}
	}

	scoreTermIntoScratch := func(term string, boost float64) {
		for _, field := range primaryFields {
			addPostingToScratch(field, term, boost)
		}
	}

	evalWordClauseMap := func(w string) map[uint32]float64 {
		cs := make(map[uint32]float64)
		whole := strings.ToLower(w)
		scoreTermIntoMap(cs, whole, 1.0)

		comps := analyzer.IdentifierComponents(w)
		if len(comps) > 1 {
			partMaps := make([]map[uint32]float64, len(comps))
			for i, comp := range comps {
				pm := make(map[uint32]float64)
				scoreTermIntoMap(pm, strings.ToLower(comp), 0.9)
				partMaps[i] = pm
			}
			intersectInto(cs, partMaps)
		}

		koExps := analyzer.KoreanExpansions(whole)
		if len(koExps) == 1 {
			scoreTermIntoMap(cs, koExps[0], 0.95)
		} else if len(koExps) > 1 {
			if len(koExps) >= 3 && strings.HasPrefix(whole, koExps[0]) {
				scoreTermIntoMap(cs, koExps[0], 0.95)
				parts := koExps[1:]
				partMaps := make([]map[uint32]float64, len(parts))
				for i, p := range parts {
					pm := make(map[uint32]float64)
					scoreTermIntoMap(pm, p, 0.9)
					partMaps[i] = pm
				}
				intersectInto(cs, partMaps)
			} else {
				partMaps := make([]map[uint32]float64, len(koExps))
				for i, p := range koExps {
					pm := make(map[uint32]float64)
					scoreTermIntoMap(pm, p, 0.9)
					partMaps[i] = pm
				}
				intersectInto(cs, partMaps)
			}
		}

		if len(cs) == 0 {
			for _, syn := range eng.Synonyms().Expand(whole) {
				scoreTermIntoMap(cs, syn, 0.55)
			}
		}
		return cs
	}

	if len(words) == 1 {
		w := words[0]
		whole := strings.ToLower(w)
		comps := analyzer.IdentifierComponents(w)
		koExps := analyzer.KoreanExpansions(whole)
		if len(comps) <= 1 && len(koExps) <= 1 {
			// Fast zero-map single-word path using generation-stamped scratch array.
			scoreTermIntoScratch(whole, 1.0)
			if len(koExps) == 1 {
				scoreTermIntoScratch(koExps[0], 0.95)
			}
			if len(sc.dirty) == 0 {
				for _, syn := range eng.Synonyms().Expand(whole) {
					scoreTermIntoScratch(syn, 0.55)
				}
			}
		} else {
			for docID, val := range evalWordClauseMap(w) {
				addScratch(docID, val)
			}
		}
	} else if len(words) > 1 {
		clauseScores := make([]map[uint32]float64, len(words))
		for wi, w := range words {
			clauseScores[wi] = evalWordClauseMap(w)
		}
		merged := make(map[uint32]float64)
		intersectInto(merged, clauseScores)
		for docID, val := range merged {
			addScratch(docID, val)
		}
	}

	// Levenshtein fuzzy fallback over sorted term dictionaries before char n-gram fallback.
	if len(sc.dirty) == 0 && fuzzy && len(words) > 0 {
		fuzzyFields := []int{fieldTitle, fieldSymbols, fieldBody}
		for _, w := range words {
			whole := strings.ToLower(w)
			rLen := utf8.RuneCountInString(whole)
			if rLen < 4 {
				continue
			}
			maxDist := 1
			if rLen >= 7 {
				maxDist = 2
			}
			seenTerm := make(map[string]bool)
			for _, f := range fuzzyFields {
				for _, ft := range s.fuzzyLookupTerms(f, whole, maxDist, 12) {
					if seenTerm[ft] {
						continue
					}
					seenTerm[ft] = true
					scoreTermIntoScratch(ft, 0.45)
				}
			}
		}
	}

	// Character n-gram fallback when primary terms and Levenshtein fuzzy yield no hits.
	if len(sc.dirty) == 0 && fuzzy {
		grams := analyzer.GenerateCharNgrams(freeQuery)
		seenGram := make(map[string]bool, len(grams))
		uniqueGrams := make([]string, 0, len(grams))
		for _, g := range grams {
			if !seenGram[g] {
				seenGram[g] = true
				uniqueGrams = append(uniqueGrams, g)
			}
		}
		gramHits := make(map[uint32]int)
		for _, g := range uniqueGrams {
			s.eachPosting(fieldBodyNgram, g, func(docID, _ uint32) {
				if allowed == nil || allowed[docID] {
					gramHits[docID]++
				}
			})
		}
		minRequired := len(uniqueGrams)
		if minRequired > 2 {
			minRequired = (len(uniqueGrams)*2 + 2) / 3
		}
		for docID, cnt := range gramHits {
			if cnt >= minRequired {
				addScratch(docID, float64(cnt)*fieldWeights[fieldBodyNgram])
			}
		}
	}

	return extractScratch()
}

func intersectInto(dst map[uint32]float64, maps []map[uint32]float64) {
	if len(maps) == 0 {
		return
	}
	smallest := 0
	for i := 1; i < len(maps); i++ {
		if len(maps[i]) < len(maps[smallest]) {
			smallest = i
		}
	}
	for docID := range maps[smallest] {
		sum := 0.0
		okAll := true
		for _, m := range maps {
			sc, ok := m[docID]
			if !ok {
				okAll = false
				break
			}
			sum += sc
		}
		if okAll {
			dst[docID] += sum
		}
	}
}

// operatorAndPhraseMatchesInDocOrder evaluates the inline operators and quoted
// phrases for every candidate. Word positions in the index answer almost all
// phrases; bodies are read only for the rest, in docID order so each
// compressed 16-document body block is inflated at most once per query (BM25
// candidates arrive in score order, which scattered block reads). The result is
// indexed like candidates; nil means the query has no phrases and the caller
// checks operators inline as before.
func (s *Snapshot) operatorAndPhraseMatchesInDocOrder(candidates []scoredDoc, ops domain.ParsedQueryOperators) []bool {
	if len(ops.Phrases) == 0 {
		return nil
	}
	order := make([]int, len(candidates))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(a, b int) bool { return candidates[order[a]].docID < candidates[order[b]].docID })
	ok := make([]bool, len(candidates))
	var cache bodyBlockCache
	matches := make([]phraseMatch, 0, len(ops.Phrases))
	var unindexed []string
	var indexed []string
	for _, p := range ops.Phrases {
		p = normalizePhraseText(p)
		if m, found := s.findPhrase(p); found {
			matches = append(matches, m)
			indexed = append(indexed, p)
		} else if p != "" {
			unindexed = append(unindexed, p)
		}
	}
	var read []string
	for _, ci := range order {
		c := candidates[ci]
		doc := s.doc(c.docID)
		if !s.matchesOperators(c.docID, doc, ops) {
			continue
		}
		read = append(read[:0], unindexed...)
		possible := true
		for i, m := range matches {
			if m.yes[c.docID] {
				continue
			}
			if !m.check[c.docID] {
				possible = false
				break
			}
			read = append(read, indexed[i])
		}
		ok[ci] = possible && s.matchesPhrases(&cache, c.docID, doc, read)
	}
	return ok
}

// LookupFiles performs exact path/svcid/name batch lookup under ACL.
func (idx *Index) LookupFiles(principal domain.Principal, req domain.FileBatchRequest) domain.FileBatchResult {
	snap := idx.acquire()
	defer snap.release()
	return snap.LookupFiles(principal, req)
}

// LookupFiles performs exact path/svcid/name batch lookup on this Snapshot.
//
// Every key is answered from the exact-match maps built with the snapshot, so
// the result does not depend on corpus size. paths match the normalized
// relative path only (a bare file name is not a path), svcids match
// domain.SvcIDOf of the file name, and names match the file name. A key is
// unmatched when no visible document (ACL + source filter) carries it.
func (s *Snapshot) LookupFiles(principal domain.Principal, req domain.FileBatchRequest) domain.FileBatchResult {
	req = req.Normalized()
	res := domain.FileBatchResult{
		Files:     []domain.FileBatchItem{},
		Unmatched: []string{},
	}
	sourceFilter := req.SourceID
	if sourceFilter == "" {
		sourceFilter = req.Source
	}
	includeBody := req.WantsBody()
	maxFiles := req.MaxFiles()

	// A key counts as matched only through a returned document, like rs: once
	// maxFiles files are returned, further keys stay unmatched.
	seenDoc := make(map[uint32]bool)
	lookup := func(index func(*segPart) map[string][]uint32, key string) bool {
		matched := false
		for _, docID := range s.withKey(index, key) {
			doc := s.doc(docID)
			if !principal.Allows(doc.AclScope) {
				continue
			}
			// source and source_id both filter on the source ID, never the label.
			if sourceFilter != "" && doc.SourceID != sourceFilter {
				continue
			}
			if seenDoc[docID] {
				matched = true
				continue
			}
			if len(res.Files) >= maxFiles {
				continue
			}
			matched = true
			seenDoc[docID] = true
			name := domain.FileNameOf(doc.PathExact)
			item := domain.FileBatchItem{
				DocumentID: doc.ID,
				Source:     doc.SourceID,
				SourceID:   doc.SourceID,
				Path:       doc.PathExact,
				Name:       name,
				SvcID:      domain.SvcIDOf(name),
				Title:      doc.Title,
				Language:   doc.Language,
				AclScope:   doc.AclScope,
			}
			if includeBody {
				body := s.loadDocBody(docID)
				item.Body = &body
			}
			res.Files = append(res.Files, item)
		}
		return matched
	}
	for _, p := range req.Paths {
		if !lookup(byPath, normalizePath(p)) {
			res.Unmatched = append(res.Unmatched, p)
		}
	}
	for _, id := range req.SvcIDs {
		if !lookup(func(p *segPart) map[string][]uint32 { return p.files.bySvcID }, id) {
			res.Unmatched = append(res.Unmatched, id)
		}
	}
	for _, n := range req.Names {
		if !lookup(func(p *segPart) map[string][]uint32 { return p.files.byName }, n) {
			res.Unmatched = append(res.Unmatched, n)
		}
	}
	return res
}

func byPath(p *segPart) map[string][]uint32 { return p.files.byPath }

// withKey returns the live documents listed under key, in ID order.
func (s *Snapshot) withKey(index func(*segPart) map[string][]uint32, key string) []uint32 {
	var out []uint32
	for i := range s.parts {
		p := &s.parts[i]
		for _, id := range index(p)[key] {
			if !p.dead.has(id) {
				out = append(out, p.base+id)
			}
		}
	}
	if len(s.parts) > 1 {
		sort.Slice(out, func(i, j int) bool { return s.doc(out[i]).ID < s.doc(out[j]).ID })
	}
	return out
}

func (s *Snapshot) matchesOperators(docID uint32, doc *StoredDoc, ops domain.ParsedQueryOperators) bool {
	if len(ops.PathTerms) > 0 {
		pl := strings.ToLower(doc.PathExact)
		for _, pt := range ops.PathTerms {
			if strings.HasSuffix(pt, "/") {
				if !strings.HasPrefix(pl, pt) && !strings.Contains(pl, "/"+pt) {
					return false
				}
			} else if !strings.Contains(pl, pt) {
				return false
			}
		}
	}
	if len(ops.ExtTerms) > 0 {
		matched := false
		for _, ext := range ops.ExtTerms {
			if strings.EqualFold(doc.Ext, ext) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if len(ops.SymbolTerms) > 0 {
		body := s.loadDocBody(docID)
		secs := s.loadDocSections(docID)
		for _, st := range ops.SymbolTerms {
			if !containsExactWord(body, secs, st) {
				found := false
				for _, sec := range secs {
					if strings.Contains(strings.ToLower(sec.Heading), st) {
						found = true
						break
					}
				}
				if !found {
					return false
				}
			}
		}
	}
	return true
}

func containsExactWord(body string, secs []StoredSection, targetLower string) bool {
	for _, w := range analyzer.Words(body) {
		if len(w) == len(targetLower) && strings.EqualFold(w, targetLower) {
			return true
		}
	}
	for _, sec := range secs {
		for _, w := range analyzer.Words(sec.Heading) {
			if len(w) == len(targetLower) && strings.EqualFold(w, targetLower) {
				return true
			}
		}
	}
	return false
}

func matchesBaseFilters(doc *StoredDoc, f domain.SearchFilters) bool {
	if f.Language != nil && *f.Language != "" && !strings.EqualFold(doc.Language, *f.Language) {
		return false
	}
	if f.SourceID != nil && *f.SourceID != "" && doc.SourceID != *f.SourceID {
		return false
	}
	if len(f.Tags) > 0 {
		for _, want := range f.Tags {
			found := strings.EqualFold(doc.Tag, want)
			if !found {
				for _, t := range doc.Tags {
					if strings.EqualFold(t, want) {
						found = true
						break
					}
				}
			}
			if !found {
				return false
			}
		}
	}
	if f.DateFrom != nil && *f.DateFrom != "" && (!doc.HasDate || doc.Date < *f.DateFrom) {
		return false
	}
	if f.DateTo != nil && *f.DateTo != "" && (!doc.HasDate || doc.Date > *f.DateTo) {
		return false
	}
	return true
}

func buildSnippet(src string, queryTerms []string) string {
	trimmed := strings.TrimSpace(src)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	bestByte := -1
	for _, t := range queryTerms {
		if utf8.RuneCountInString(t) < 2 {
			continue
		}
		if idx := strings.Index(lower, t); idx >= 0 {
			bestByte = idx
			break
		}
	}
	runes := []rune(trimmed)
	if len(runes) <= 180 {
		return trimmed
	}
	startRune := 0
	if bestByte > 0 {
		prefixRunes := utf8.RuneCountInString(trimmed[:bestByte])
		if prefixRunes > 40 {
			startRune = prefixRunes - 40
		}
	}
	endRune := startRune + 180
	if endRune > len(runes) {
		endRune = len(runes)
	}
	out := string(runes[startRune:endRune])
	if startRune > 0 {
		out = "..." + out
	}
	if endRune < len(runes) {
		out += "..."
	}
	return out
}

func buildCategoryCounts(m map[string]int) []domain.CategoryCount {
	order := []string{"guide", "manual", "code", "policy", "design"}
	out := make([]domain.CategoryCount, 0, len(m))
	seen := make(map[string]bool)
	for _, id := range order {
		if c := m[id]; c > 0 {
			out = append(out, domain.CategoryCount{ID: id, Label: domain.CategoryLabel(id), Count: c})
			seen[id] = true
		}
	}
	var extra []string
	for id, c := range m {
		if c > 0 && !seen[id] {
			extra = append(extra, id)
		}
	}
	sort.Strings(extra)
	for _, id := range extra {
		out = append(out, domain.CategoryCount{ID: id, Label: domain.CategoryLabel(id), Count: m[id]})
	}
	return out
}

func buildTopicCounts(m map[string]int) []domain.TopicCount {
	keys := make([]string, 0, len(m))
	for k, c := range m {
		if c > 0 {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := make([]domain.TopicCount, 0, len(keys))
	for _, k := range keys {
		out = append(out, domain.TopicCount{ID: k, Label: domain.TopicLabel(k), Count: m[k]})
	}
	return out
}

func buildTopFacets(m map[string]int, limit int) []domain.FacetCount {
	out := make([]domain.FacetCount, 0, len(m))
	for v, c := range m {
		if c > 0 {
			out = append(out, domain.FacetCount{Value: v, Count: c})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Value < out[j].Value
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func buildRelatedSearches(tagMap map[string]int, query string, limit int) []string {
	facets := buildTopFacets(tagMap, limit+4)
	qLower := strings.ToLower(strings.TrimSpace(query))
	out := make([]string, 0, limit)
	for _, f := range facets {
		if strings.ToLower(f.Value) == qLower {
			continue
		}
		out = append(out, f.Value)
		if len(out) >= limit {
			break
		}
	}
	return out
}

// FetchPathCandidates returns the IDs of documents the caller may read whose
// relative path is path, in ascending ID order. It reads the path map built
// with the snapshot, so it costs one map lookup and allocates only the result.
func (idx *Index) FetchPathCandidates(principal domain.Principal, path string) []string {
	snap := idx.acquire()
	defer snap.release()
	var out []string
	for _, docID := range snap.withKey(byPath, normalizePath(path)) {
		doc := snap.doc(docID)
		if principal.Allows(doc.AclScope) {
			out = append(out, doc.ID)
		}
	}
	sort.Strings(out)
	return out
}
