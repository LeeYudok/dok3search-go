package index

import (
	"math"
	"path/filepath"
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

// Search executes an ACL-scoped search over the active immutable Snapshot (lock-free).
func (idx *Index) Search(principal domain.Principal, req domain.SearchRequest) domain.SearchResponse {
	norm := req.Normalized()
	snap := idx.snap.Load()
	return snap.Search(idx.engine, principal, norm)
}

// Search executes an ACL-scoped search against this Snapshot.
func (s *Snapshot) Search(eng *analyzer.Engine, principal domain.Principal, req domain.SearchRequest) domain.SearchResponse {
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
	if len(effectiveScopes) == 0 || len(s.Docs) == 0 {
		return emptyResp
	}

	// Build O(1) ACL allowance mask over docIDs.
	allowed := make([]bool, len(s.Docs))
	allowedCount := 0
	for _, scope := range effectiveScopes {
		for _, docID := range s.DocsByScope[scope.String()] {
			if !allowed[docID] {
				allowed[docID] = true
				allowedCount++
			}
		}
	}
	if allowedCount == 0 {
		return emptyResp
	}

	ops := domain.ParseQueryOperators(norm.Query)
	freeQuery := strings.TrimSpace(ops.FreeQuery)

	var candidates []scoredDoc

	if freeQuery == "" && len(ops.PathTerms) == 0 && len(ops.ExtTerms) == 0 && len(ops.SymbolTerms) == 0 {
		candidates = make([]scoredDoc, 0, allowedCount)
		for i, ok := range allowed {
			if ok {
				candidates = append(candidates, scoredDoc{docID: uint32(i), score: 1.0})
			}
		}
	} else if norm.SearchMode == domain.ModeIdent {
		candidates = s.scoreIdentMode(freeQuery, allowed)
	} else if norm.SearchMode == domain.ModeSemantic {
		candidates = s.scoreSemanticMode(eng, freeQuery, allowed)
	} else if norm.SearchMode == domain.ModeHybrid {
		candidates = s.scoreHybridMode(eng, freeQuery, norm.WantsFuzzy(), allowed)
	} else {
		scores := s.scoreBM25(eng, freeQuery, norm.WantsFuzzy(), allowed)
		if freeQuery == "" {
			for i, ok := range allowed {
				if ok {
					scores[uint32(i)] = 1.0
				}
			}
		}
		candidates = make([]scoredDoc, 0, len(scores))
		for docID, sc := range scores {
			if sc > 0 {
				candidates = append(candidates, scoredDoc{docID: docID, score: sc})
			}
		}
	}

	// Apply inline operators + non-category filters (language, source_id, tags, date).
	unfiltered := make([]scoredDoc, 0, len(candidates))
	for _, c := range candidates {
		doc := &s.Docs[c.docID]
		if !matchesOperators(doc, ops) {
			continue
		}
		if !matchesBaseFilters(doc, norm.Filters) {
			continue
		}
		unfiltered = append(unfiltered, c)
	}

	// Compute ACL-safe facets over unfiltered (before category/topic filter).
	catMap := make(map[string]int)
	topicMap := make(map[string]int)
	tagMap := make(map[string]int)
	sourceMap := make(map[string]int)
	for _, c := range unfiltered {
		doc := &s.Docs[c.docID]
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
	filtered := make([]scoredDoc, 0, len(unfiltered))
	for _, c := range unfiltered {
		doc := &s.Docs[c.docID]
		if norm.Filters.Category != nil && *norm.Filters.Category != "" && !strings.EqualFold(doc.Category, *norm.Filters.Category) {
			continue
		}
		if norm.Filters.Topic != nil && *norm.Filters.Topic != "" && (!doc.HasTopic || !strings.EqualFold(doc.Topic, *norm.Filters.Topic)) {
			continue
		}
		filtered = append(filtered, c)
	}

	// Sort filtered hits deterministically.
	sort.Slice(filtered, func(i, j int) bool {
		a, b := &s.Docs[filtered[i].docID], &s.Docs[filtered[j].docID]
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
		if filtered[i].score != filtered[j].score {
			return filtered[i].score > filtered[j].score
		}
		return a.ID < b.ID
	})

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
		doc := &s.Docs[c.docID]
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
		if len(doc.Sections) > 0 {
			cands := make([]analyzer.SectionCandidate, len(doc.Sections))
			for i, sec := range doc.Sections {
				cands[i] = analyzer.SectionCandidate{
					SectionID: sec.SectionID,
					Heading:   sec.Heading,
					Body:      sec.Body,
				}
			}
			if secID, ok := analyzer.SelectMatchedSectionID(eng, freeQuery, cands); ok {
				v := secID
				matchedSecID = &v
				for _, sec := range doc.Sections {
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

func (s *Snapshot) scoreSemanticMode(eng *analyzer.Engine, query string, allowed []bool) []scoredDoc {
	qVec := eng.EmbedText(query)
	var out []scoredDoc
	for i := range s.Docs {
		if !allowed[i] || i >= len(s.Embeddings) {
			continue
		}
		sim := analyzer.CosineSimilarity(qVec, s.Embeddings[i])
		if sim > 0.08 {
			out = append(out, scoredDoc{docID: uint32(i), score: float64(sim)})
		}
	}
	return out
}

func (s *Snapshot) scoreHybridMode(eng *analyzer.Engine, query string, fuzzy bool, allowed []bool) []scoredDoc {
	bm25 := s.scoreBM25(eng, query, fuzzy, allowed)
	maxBM25 := 0.0
	for _, sc := range bm25 {
		if sc > maxBM25 {
			maxBM25 = sc
		}
	}
	qVec := eng.EmbedText(query)
	combined := make(map[uint32]float64, len(bm25)+16)
	for docID, sc := range bm25 {
		normScore := sc
		if maxBM25 > 0 {
			normScore = sc / maxBM25
		}
		var sim float64
		if int(docID) < len(s.Embeddings) {
			sim = float64(analyzer.CosineSimilarity(qVec, s.Embeddings[docID]))
		}
		combined[docID] = 0.7*normScore + 0.3*max(sim, 0)
	}
	for i := range s.Docs {
		if !allowed[i] || i >= len(s.Embeddings) {
			continue
		}
		docID := uint32(i)
		if _, exists := combined[docID]; exists {
			continue
		}
		sim := float64(analyzer.CosineSimilarity(qVec, s.Embeddings[i]))
		if sim > 0.18 {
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

func (s *Snapshot) scoreIdentMode(query string, allowed []bool) []scoredDoc {
	target := strings.ToLower(strings.TrimSpace(query))
	if target == "" {
		return nil
	}
	var out []scoredDoc
	// Check exact postings on body & symbols first, then confirm whole-token presence.
	seen := make(map[uint32]bool)
	for _, f := range []int{fieldSymbols, fieldBody, fieldTitle} {
		pl := s.Postings[f][target]
		for _, docID := range pl.DocIDs {
			if !allowed[docID] || seen[docID] {
				continue
			}
			if s.Docs[docID].ExactSymbols[target] {
				seen[docID] = true
				out = append(out, scoredDoc{docID: docID, score: fieldWeights[f]})
			}
		}
	}
	return out
}

func (s *Snapshot) scoreBM25(eng *analyzer.Engine, freeQuery string, fuzzy bool, allowed []bool) map[uint32]float64 {
	scores := make(map[uint32]float64)
	if freeQuery == "" {
		return scores
	}
	numDocs := float64(len(s.Docs))

	addPostingBM25 := func(field int, term string, boost float64) {
		pl, ok := s.Postings[field][term]
		if !ok || len(pl.DocIDs) == 0 {
			return
		}
		df := float64(len(pl.DocIDs))
		idf := math.Log(1.0 + (numDocs-df+0.5)/(df+0.5))
		avgLen := s.AvgFieldLen[field]
		weight := fieldWeights[field] * boost
		fieldLens := s.FieldLens[field]
		for i, docID := range pl.DocIDs {
			if !allowed[docID] {
				continue
			}
			tf := float64(pl.Freqs[i])
			dl := float64(fieldLens[docID])
			denom := tf + bm25K1*(1.0-bm25B+bm25B*(dl/avgLen))
			scores[docID] += weight * idf * ((tf * (bm25K1 + 1.0)) / denom)
		}
	}

	if analyzer.IsChosungQuery(freeQuery) {
		for _, tok := range strings.Fields(freeQuery) {
			addPostingBM25(fieldTitleChosung, tok, 1.0)
		}
		if len(scores) > 0 {
			return scores
		}
	}

	// Build per-word clauses:
	// - AND across distinct query words.
	// - Within one word: whole word OR (AND of its compound/identifier components) OR (synonyms of the whole word only).
	words := analyzer.Words(freeQuery)
	primaryFields := []int{fieldTitle, fieldSymbols, fieldTagsText, fieldPathText, fieldSummary, fieldBody}

	scoreTermInto := func(dst map[uint32]float64, term string, boost float64) {
		for _, field := range primaryFields {
			pl, ok := s.Postings[field][term]
			if !ok || len(pl.DocIDs) == 0 {
				continue
			}
			df := float64(len(pl.DocIDs))
			idf := math.Log(1.0 + (numDocs-df+0.5)/(df+0.5))
			avgLen := s.AvgFieldLen[field]
			weight := fieldWeights[field] * boost
			fieldLens := s.FieldLens[field]
			for i, docID := range pl.DocIDs {
				if !allowed[docID] {
					continue
				}
				tf := float64(pl.Freqs[i])
				dl := float64(fieldLens[docID])
				denom := tf + bm25K1*(1.0-bm25B+bm25B*(dl/avgLen))
				dst[docID] += weight * idf * ((tf * (bm25K1 + 1.0)) / denom)
			}
		}
	}

	evalWordClause := func(w string) map[uint32]float64 {
		cs := make(map[uint32]float64)
		whole := strings.ToLower(w)
		scoreTermInto(cs, whole, 1.0)

		// Identifier or Korean expansions.
		comps := analyzer.IdentifierComponents(w)
		if len(comps) > 1 {
			partMaps := make([]map[uint32]float64, len(comps))
			for i, comp := range comps {
				pm := make(map[uint32]float64)
				scoreTermInto(pm, strings.ToLower(comp), 0.9)
				partMaps[i] = pm
			}
			intersectInto(cs, partMaps)
		}

		koExps := analyzer.KoreanExpansions(whole)
		if len(koExps) == 1 {
			scoreTermInto(cs, koExps[0], 0.95)
		} else if len(koExps) > 1 {
			// KoreanExpansions returns either [p1, p2, ...] for a compound
			// or [stem, p1, p2, ...] when a particle was stripped from a compound.
			if len(koExps) >= 3 && strings.HasPrefix(whole, koExps[0]) {
				scoreTermInto(cs, koExps[0], 0.95)
				parts := koExps[1:]
				partMaps := make([]map[uint32]float64, len(parts))
				for i, p := range parts {
					pm := make(map[uint32]float64)
					scoreTermInto(pm, p, 0.9)
					partMaps[i] = pm
				}
				intersectInto(cs, partMaps)
			} else {
				partMaps := make([]map[uint32]float64, len(koExps))
				for i, p := range koExps {
					pm := make(map[uint32]float64)
					scoreTermInto(pm, p, 0.9)
					partMaps[i] = pm
				}
				intersectInto(cs, partMaps)
			}
		}

		// Synonyms of the whole word (not compound sub-parts) when whole word didn't already hit,
		// or as gentle expansion for single-word queries.
		if len(cs) == 0 {
			for _, syn := range eng.Synonyms().Expand(whole) {
				scoreTermInto(cs, syn, 0.55)
			}
		}
		return cs
	}

	if len(words) == 1 {
		for docID, sc := range evalWordClause(words[0]) {
			scores[docID] = sc
		}
	} else if len(words) > 1 {
		clauseScores := make([]map[uint32]float64, len(words))
		for wi, w := range words {
			clauseScores[wi] = evalWordClause(w)
		}
		intersectInto(scores, clauseScores)
	}

	// Character n-gram fallback when primary terms yield no hits and fuzzy is enabled.
	if len(scores) == 0 && fuzzy {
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
			pl, ok := s.Postings[fieldBodyNgram][g]
			if !ok {
				continue
			}
			for _, docID := range pl.DocIDs {
				if allowed[docID] {
					gramHits[docID]++
				}
			}
		}
		minRequired := len(uniqueGrams)
		if minRequired > 2 {
			minRequired = (len(uniqueGrams)*2 + 2) / 3
		}
		for docID, cnt := range gramHits {
			if cnt >= minRequired {
				addPostingBM25(fieldBodyNgram, uniqueGrams[0], 1.0)
				scores[docID] += float64(cnt) * fieldWeights[fieldBodyNgram]
			}
		}
	}

	return scores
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

// LookupFiles performs exact path/svcid/name batch lookup under ACL.
func (idx *Index) LookupFiles(principal domain.Principal, req domain.FileBatchRequest) domain.FileBatchResult {
	snap := idx.snap.Load()
	return snap.LookupFiles(principal, req)
}

// LookupFiles performs exact path/svcid/name batch lookup on this Snapshot.
func (s *Snapshot) LookupFiles(principal domain.Principal, req domain.FileBatchRequest) domain.FileBatchResult {
	res := domain.FileBatchResult{
		Files:     []domain.FileBatchItem{},
		Unmatched: []string{},
	}
	sourceFilter := strings.TrimSpace(req.SourceID)
	if sourceFilter == "" {
		sourceFilter = strings.TrimSpace(req.Source)
	}
	includeBody := req.IncludeBody()

	keys := make([]string, 0, len(req.Paths)+len(req.SvcIDs)+len(req.Names))
	keys = append(keys, req.Paths...)
	keys = append(keys, req.SvcIDs...)
	keys = append(keys, req.Names...)
	if len(keys) > domain.MaxFileBatchPaths {
		keys = keys[:domain.MaxFileBatchPaths]
	}

	seenDoc := make(map[uint32]bool)
	for _, rawKey := range keys {
		normKey := normalizePath(strings.TrimSpace(rawKey))
		if normKey == "" {
			continue
		}
		docIDs := s.DocsByPathExact[normKey]
		if len(docIDs) == 0 {
			base := filepath.Base(normKey)
			docIDs = s.DocsByPathExact[base]
		}
		matched := false
		for _, docID := range docIDs {
			doc := &s.Docs[docID]
			if !principal.Allows(doc.AclScope) {
				continue
			}
			if sourceFilter != "" && doc.SourceID != sourceFilter && doc.Source != sourceFilter {
				continue
			}
			matched = true
			if seenDoc[docID] {
				continue
			}
			seenDoc[docID] = true
			item := domain.FileBatchItem{
				DocumentID: doc.ID,
				SourceID:   doc.SourceID,
				Path:       doc.PathExact,
				Title:      doc.Title,
				Language:   doc.Language,
				AclScope:   doc.AclScope,
			}
			if includeBody {
				b := doc.Body
				item.Body = &b
			}
			res.Files = append(res.Files, item)
		}
		if !matched {
			res.Unmatched = append(res.Unmatched, rawKey)
		}
	}
	return res
}

func matchesOperators(doc *StoredDoc, ops domain.ParsedQueryOperators) bool {
	if len(ops.PathTerms) > 0 {
		pl := strings.ToLower(doc.PathExact)
		for _, pt := range ops.PathTerms {
			if !strings.Contains(pl, pt) {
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
		for _, st := range ops.SymbolTerms {
			if !doc.ExactSymbols[st] {
				found := false
				for _, sec := range doc.Sections {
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
