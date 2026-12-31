package domain

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// ReaderState describes the lifecycle state of a search snapshot reader.
type ReaderState string

const (
	ReaderReady    ReaderState = "ready"
	ReaderWarming  ReaderState = "warming"
	ReaderDegraded ReaderState = "degraded"
)

// SearchSnapshotMeta identifies generation and consistency metadata.
type SearchSnapshotMeta struct {
	GenerationID          string      `json:"generation_id"`
	Epoch                 uint64      `json:"epoch"`
	SchemaVersion         uint32      `json:"schema_version"`
	AclPolicyVersion      uint32      `json:"acl_policy_version"`
	AppliedChangeSequence uint64      `json:"applied_change_sequence"`
	ReaderState           ReaderState `json:"reader_state"`
}

// SearchSort specifies search result ordering.
type SearchSort string

const (
	SortRelevance SearchSort = "relevance"
	SortDateDesc  SearchSort = "date_desc"
	SortDateAsc   SearchSort = "date_asc"
	SortTitleAsc  SearchSort = "title_asc"
)

// SearchMode specifies retrieval mode.
type SearchMode string

const (
	ModeKeyword  SearchMode = "keyword"
	ModeHybrid   SearchMode = "hybrid"
	ModeSemantic SearchMode = "semantic"
	ModeIdent    SearchMode = "ident"
)

// Fusion selects how hybrid search combines the keyword and vector results.
type Fusion string

const (
	FusionScore Fusion = "score" // 0.7 keyword score + 0.3 similarity
	FusionRRF   Fusion = "rrf"   // reciprocal rank fusion
)

// EmbeddingUse reports which embedding ranked a semantic or hybrid search. It
// is present only when an embedding model is configured.
type EmbeddingUse struct {
	Used   string `json:"used"`             // model, hash or keyword
	Reason string `json:"reason,omitempty"` // why the model was not used
}

// SearchFilters holds structured query filters applied alongside ACL checks.
type SearchFilters struct {
	Category *string  `json:"category,omitempty"`
	Topic    *string  `json:"topic,omitempty"`
	Language *string  `json:"language,omitempty"`
	SourceID *string  `json:"source_id,omitempty"`
	Tags     []string `json:"tags,omitempty"`
	DateFrom *string  `json:"date_from,omitempty"`
	DateTo   *string  `json:"date_to,omitempty"`
}

// SearchRequest is the search query contract.
type SearchRequest struct {
	Live            bool          `json:"live,omitempty"`
	Query           string        `json:"query"`
	Filters         SearchFilters `json:"filters"`
	Page            int           `json:"page"`
	Limit           int           `json:"limit"`
	IncludeSnippets *bool         `json:"include_snippets,omitempty"`
	RequestedScope  *AclScope     `json:"requested_scope,omitempty"`
	Sort            SearchSort    `json:"sort"`
	SearchMode      SearchMode    `json:"search_mode"`
	Fuzzy           *bool         `json:"fuzzy,omitempty"`
	// AutoScope limits the search to the product version named in Query. Nil means on.
	AutoScope *bool `json:"auto_scope,omitempty"`
	// QueryRewrite extracts search terms from a Korean question when the query
	// as written finds too little. Nil means off.
	QueryRewrite *bool `json:"query_rewrite,omitempty"`
	// Fusion applies to hybrid search only. Empty means score.
	Fusion Fusion `json:"fusion,omitempty"`
}

// QueryRewrite reports the terms that replaced a question.
type QueryRewrite struct {
	Query    string `json:"query"`
	Searches int    `json:"searches"`
}

// DefaultSearchRequest returns a SearchRequest with dok3search defaults.
func DefaultSearchRequest() SearchRequest {
	t1 := true
	t2 := true
	return SearchRequest{
		Page:            1,
		Limit:           15,
		IncludeSnippets: &t1,
		Sort:            SortRelevance,
		SearchMode:      ModeKeyword,
		Fuzzy:           &t2,
	}
}

// Normalized normalizes page, limit, sort, search_mode, and boolean defaults.
func (r SearchRequest) Normalized() SearchRequest {
	if r.Page < 1 {
		r.Page = 1
	}
	if r.Limit <= 0 {
		r.Limit = 15
	} else if r.Limit > 100 {
		r.Limit = 100
	}
	if r.Sort == "" {
		r.Sort = SortRelevance
	}
	if r.SearchMode == "" {
		r.SearchMode = ModeKeyword
	}
	if r.IncludeSnippets == nil {
		v := true
		r.IncludeSnippets = &v
	}
	if r.Fuzzy == nil {
		v := true
		r.Fuzzy = &v
	}
	return r
}

// WantsSnippets returns whether snippets should be included.
func (r SearchRequest) WantsSnippets() bool {
	return r.IncludeSnippets == nil || *r.IncludeSnippets
}

// WantsFuzzy returns whether fuzzy/n-gram fallback is enabled.
func (r SearchRequest) WantsFuzzy() bool {
	return r.Fuzzy == nil || *r.Fuzzy
}

// SearchHit is an individual search hit returned for a query.
type SearchHit struct {
	Origin                string   `json:"origin,omitempty"`
	State                 string   `json:"state,omitempty"`
	DocumentID            string   `json:"document_id"`
	RevisionID            string   `json:"revision_id"`
	Title                 string   `json:"title"`
	Summary               string   `json:"summary"`
	Snippet               string   `json:"snippet"`
	Category              string   `json:"category"`
	Topic                 *string  `json:"topic,omitempty"`
	Source                string   `json:"source"`
	Tag                   string   `json:"tag"`
	Tags                  []string `json:"tags"`
	Date                  *string  `json:"date"`
	SamplePath            *string  `json:"sample_path"`
	AclScope              AclScope `json:"acl_scope"`
	HasPairedFormats      bool     `json:"has_paired_formats"`
	MatchedSectionID      *string  `json:"matched_section_id"`
	MatchedSectionHeading *string  `json:"matched_section_heading,omitempty"`
	MatchedLineStart      *int     `json:"matched_line_start,omitempty"`
	Score                 float32  `json:"score"`
}

// CategoryCount aggregates hit counts per category under caller ACL.
type CategoryCount struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Count int    `json:"count"`
}

// TopicCount aggregates hit counts per guide topic under caller ACL.
type TopicCount struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Count int    `json:"count"`
}

// FacetCount aggregates generic facet value counts.
type FacetCount struct {
	Value string `json:"value"`
	Count int    `json:"count"`
}

// SearchResponse is returned by POST /api/v1/search.
type SearchResponse struct {
	LiveStatus          string             `json:"live_status,omitempty"`
	Embedding           *EmbeddingUse      `json:"embedding,omitempty"`
	Query               string             `json:"query"`
	Page                int                `json:"page"`
	Limit               int                `json:"limit"`
	TotalHits           int                `json:"total_hits"`
	TotalPages          int                `json:"total_pages"`
	TotalUnfilteredHits int                `json:"total_unfiltered_hits"`
	CategoryCounts      []CategoryCount    `json:"category_counts"`
	TopicCounts         []TopicCount       `json:"topic_counts"`
	TagFacets           []FacetCount       `json:"tag_facets,omitempty"`
	SourceFacets        []FacetCount       `json:"source_facets,omitempty"`
	RelatedSearches     []string           `json:"related_searches"`
	Hits                []SearchHit        `json:"hits"`
	Snapshot            SearchSnapshotMeta `json:"snapshot"`
	// AutoScope is present when a tag was applied or the request set auto_scope.
	AutoScope *AutoScope `json:"auto_scope,omitempty"`
	// QueryRewrite is present when the hits come from extracted terms.
	QueryRewrite *QueryRewrite `json:"query_rewrite,omitempty"`
}

// EvidenceRef points to a section without its text.
type EvidenceRef struct {
	DocumentID string `json:"document_id"`
	SectionID  string `json:"section_id"`
	Path       string `json:"path"`
	Heading    string `json:"heading"`
	LineStart  int    `json:"line_start,omitempty"`
	LineEnd    int    `json:"line_end,omitempty"`
}

// Evidence is the text of one section, cut only at block boundaries when it
// does not fit. NextCursor continues it with kb_get_section.
type Evidence struct {
	EvidenceRef
	Text       string        `json:"text"`
	Cursor     int           `json:"cursor,omitempty"`
	NextCursor *int          `json:"next_cursor,omitempty"`
	SameText   []EvidenceRef `json:"same_text,omitempty"`
}

// EvidenceResponse is a search response packed into max_tokens. Token counts
// are estimated from characters; only the model knows the real number.
type EvidenceResponse struct {
	Query           string        `json:"query"`
	TotalHits       int           `json:"total_hits"`
	Evidence        []Evidence    `json:"evidence"`
	NotIncluded     []EvidenceRef `json:"not_included"`
	MaxTokens       int           `json:"max_tokens"`
	EstimatedTokens int           `json:"estimated_tokens"`
	AutoScope       *AutoScope    `json:"auto_scope,omitempty"`
	QueryRewrite    *QueryRewrite `json:"query_rewrite,omitempty"`
}

// HealthReadyResponse is returned by /health and /health/ready.
type HealthReadyResponse struct {
	Status        string             `json:"status"`
	Mode          string             `json:"mode"`
	DocumentCount int                `json:"document_count"`
	Snapshot      SearchSnapshotMeta `json:"snapshot"`
}

// CorpusPackageVersion summarizes package versions within a corpus.
type CorpusPackageVersion struct {
	Name          string `json:"name"`
	Version       string `json:"version"`
	DocumentCount int    `json:"document_count"`
}

// CorpusCatalogEntry summarizes one indexed corpus.
type CorpusCatalogEntry struct {
	CorpusID      string                 `json:"corpus_id"`
	Label         string                 `json:"label"`
	Category      string                 `json:"category"`
	Topic         *string                `json:"topic,omitempty"`
	Language      string                 `json:"language"`
	Version       string                 `json:"version"`
	Toolchain     *string                `json:"toolchain,omitempty"`
	SourceURL     *string                `json:"source_url,omitempty"`
	License       *string                `json:"license,omitempty"`
	DocumentCount int                    `json:"document_count"`
	Packages      []CorpusPackageVersion `json:"packages,omitempty"`
	Tags          []string               `json:"tags,omitempty"`
}

// CorpusCatalogResponse is returned by GET /api/v1/corpora.
type CorpusCatalogResponse struct {
	Mode           string               `json:"mode"`
	TotalDocuments int                  `json:"total_documents"`
	Corpora        []CorpusCatalogEntry `json:"corpora"`
	Snapshot       SearchSnapshotMeta   `json:"snapshot"`
}

// RecommendedTerm is a single recommended search term.
type RecommendedTerm struct {
	Term          string  `json:"term"`
	Category      *string `json:"category,omitempty"`
	DocumentCount int     `json:"document_count"`
}

// SearchRecommendationsResponse is returned by GET /api/v1/search/recommendations.
type SearchRecommendationsResponse struct {
	Query           string             `json:"query"`
	Category        *string            `json:"category,omitempty"`
	Recommendations []RecommendedTerm  `json:"recommendations"`
	Snapshot        SearchSnapshotMeta `json:"snapshot"`
}

// MaxFileBatchPaths caps the number of selector keys (paths + svcids + names)
// in one POST /api/v1/files request and the number of returned files.
const MaxFileBatchPaths = 10_000

// FileBatchRequest is the payload for POST /api/v1/files.
//
// The contract follows dok3search-rs: paths match the exact relative path,
// svcids match the service ID derived from the file name (SvcIDOf), names
// match the file name. Bodies are returned only when include_body (alias
// body) is true.
type FileBatchRequest struct {
	Source      string   `json:"source,omitempty"`
	SourceID    string   `json:"source_id,omitempty"`
	Paths       []string `json:"paths,omitempty"`
	SvcIDs      []string `json:"svcids,omitempty"`
	Names       []string `json:"names,omitempty"`
	IncludeBody *bool    `json:"include_body,omitempty"`
	Body        *bool    `json:"body,omitempty"`
	Limit       *int     `json:"limit,omitempty"`
}

// WantsBody reports whether bodies should be returned. include_body wins over
// its alias body; both default to false.
func (r FileBatchRequest) WantsBody() bool {
	if r.IncludeBody != nil {
		return *r.IncludeBody
	}
	return r.Body != nil && *r.Body
}

// Normalized trims selector keys, drops empty ones and caps limit.
func (r FileBatchRequest) Normalized() FileBatchRequest {
	trim := func(in []string) []string {
		out := make([]string, 0, len(in))
		for _, v := range in {
			if v = strings.TrimSpace(v); v != "" {
				out = append(out, v)
			}
		}
		return out
	}
	r.Source = strings.TrimSpace(r.Source)
	r.SourceID = strings.TrimSpace(r.SourceID)
	r.Paths = trim(r.Paths)
	r.SvcIDs = trim(r.SvcIDs)
	r.Names = trim(r.Names)
	return r
}

// MaxFiles returns the effective cap on returned files: MaxFileBatchPaths
// when limit is absent, otherwise limit capped at MaxFileBatchPaths. An
// explicit 0 returns no files (every key unmatched), like dok3search-rs.
func (r FileBatchRequest) MaxFiles() int {
	if r.Limit == nil || *r.Limit > MaxFileBatchPaths {
		return MaxFileBatchPaths
	}
	return max(*r.Limit, 0)
}

// Validate rejects a negative limit and requests with more selector keys
// than MaxFileBatchPaths.
func (r FileBatchRequest) Validate() error {
	if r.Limit != nil && *r.Limit < 0 {
		return NewError(ErrKindInvalidInput, "limit must not be negative")
	}
	if n := len(r.Paths) + len(r.SvcIDs) + len(r.Names); n > MaxFileBatchPaths {
		return NewError(ErrKindInvalidInput, fmt.Sprintf("too many lookup keys: %d (max %d)", n, MaxFileBatchPaths))
	}
	return nil
}

// FileBatchItem is a single matched file in POST /api/v1/files.
type FileBatchItem struct {
	DocumentID string   `json:"document_id"`
	Source     string   `json:"source"`
	SourceID   string   `json:"source_id"`
	Path       string   `json:"path"`
	Name       string   `json:"name"`
	SvcID      string   `json:"svcid,omitempty"`
	Title      string   `json:"title"`
	Language   string   `json:"language"`
	AclScope   AclScope `json:"acl_scope"`
	Body       *string  `json:"body,omitempty"`
}

// FileNameOf returns the last slash-separated segment of a relative path.
func FileNameOf(path string) string {
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		return path[i+1:]
	}
	return path
}

// SvcIDOf derives a screen/service ID from a file name with the same rule as
// dok3search-rs svcid_of: drop one known extension, the WSVC./IMO./SVC./MSG.
// prefixes and one _meta/_view/_task/_act/_biz/_ctl/_mock suffix, then keep
// the stem only when it looks like an upper-case ID with at least one '_'.
// It returns "" when the name carries no service ID.
func SvcIDOf(name string) string {
	stem := name
	for _, ext := range []string{".js", ".jsp", ".xml", ".md", ".html", ".json"} {
		if s, ok := strings.CutSuffix(stem, ext); ok {
			stem = s
			break
		}
	}
	for _, prefix := range []string{"WSVC.", "IMO.", "SVC.", "MSG."} {
		stem = strings.TrimPrefix(stem, prefix)
	}
	for _, suffix := range []string{"_meta", "_view", "_task", "_act", "_biz", "_ctl", "_mock"} {
		if s, ok := strings.CutSuffix(stem, suffix); ok {
			stem = s
			break
		}
	}
	if !strings.Contains(stem, "_") {
		return ""
	}
	first := stem[0]
	if !(first >= 'A' && first <= 'Z') && !(first >= '0' && first <= '9') {
		return ""
	}
	for i := 0; i < len(stem); i++ {
		c := stem[i]
		if !(c >= 'A' && c <= 'Z') && !(c >= '0' && c <= '9') && c != '_' {
			return ""
		}
	}
	return stem
}

// FileBatchResult is returned by POST /api/v1/files.
type FileBatchResult struct {
	Files     []FileBatchItem `json:"files"`
	Unmatched []string        `json:"unmatched"`
}

// ParsedQueryOperators holds inline operators extracted from a raw query.
type ParsedQueryOperators struct {
	FreeQuery   string
	PathTerms   []string
	ExtTerms    []string
	SymbolTerms []string
	Phrases     []string
}

// ParseQueryOperators extracts path:, ext:, sym:/symbol: operators and quoted phrases ("...").
func ParseQueryOperators(raw string) ParsedQueryOperators {
	out := ParsedQueryOperators{
		PathTerms:   []string{},
		ExtTerms:    []string{},
		SymbolTerms: []string{},
		Phrases:     []string{},
	}
	var free []string
	// Extract balanced "..." phrases first while keeping remaining text for operator parsing.
	var unquoted strings.Builder
	i := 0
	for i < len(raw) {
		if raw[i] == '"' {
			end := strings.IndexByte(raw[i+1:], '"')
			if end >= 0 {
				phrase := strings.TrimSpace(raw[i+1 : i+1+end])
				if phrase != "" {
					out.Phrases = append(out.Phrases, phrase)
					free = append(free, phrase)
				}
				i = i + 1 + end + 1
				unquoted.WriteByte(' ')
				continue
			}
		}
		unquoted.WriteByte(raw[i])
		i++
	}
	for _, token := range strings.Fields(unquoted.String()) {
		lower := strings.ToLower(token)
		if val, ok := strings.CutPrefix(lower, "path:"); ok {
			norm := strings.ReplaceAll(val, "\\", "/")
			clean := strings.TrimLeft(norm, "/")
			if clean != "" {
				out.PathTerms = append(out.PathTerms, clean)
				continue
			}
		} else if val, ok := strings.CutPrefix(lower, "ext:"); ok {
			clean := strings.TrimLeft(val, ".")
			if clean != "" {
				out.ExtTerms = append(out.ExtTerms, clean)
				continue
			}
		} else if val, ok := strings.CutPrefix(lower, "sym:"); ok && val != "" {
			out.SymbolTerms = append(out.SymbolTerms, val)
			continue
		} else if val, ok := strings.CutPrefix(lower, "symbol:"); ok && val != "" {
			out.SymbolTerms = append(out.SymbolTerms, val)
			continue
		}
		free = append(free, token)
	}
	out.FreeQuery = strings.Join(free, " ")
	return out
}

// CategoryLabel returns the display label for a category ID.
func CategoryLabel(id string) string {
	switch id {
	case "guide":
		return "개발 가이드"
	case "manual":
		return "운영 매뉴얼"
	case "code":
		return "코드"
	case "policy":
		return "정책·규정"
	case "design":
		return "설계 문서"
	default:
		return id
	}
}

// TopicLabel returns the display label for a guide topic ID.
func TopicLabel(id string) string {
	switch id {
	case "rust":
		return "Rust"
	case "go":
		return "Go"
	case "ai":
		return "AI 에이전트"
	case "airgap":
		return "폐쇄망·운영"
	default:
		return id
	}
}

var curatedRecommendationSeeds = []string{
	"kordoc", "hwpx", "HWP", "Tantivy", "폐쇄망", "세대 전환",
	"소유권", "goroutine", "MCP", "SQLite", "형태소", "백업",
	"E0382", "Cargo", "아키텍처", "보안",
}

var symbolHeadingPrefixes = []string{
	"function ", "class ", "interface ", "type ", "enum ",
	"const ", "let ", "fn ", "struct ", "trait ", "mod ",
	"impl ", "func ", "def ", "method ", "record ",
}

func isNoiseRecommendation(term string) bool {
	n := utf8.RuneCountInString(term)
	if n < 2 || n > 32 {
		return true
	}
	allDigits := true
	for _, r := range term {
		if r < '0' || r > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		return true
	}
	switch strings.ToLower(term) {
	case "ko", "en", "docs", "guide", "code", "manual", "policy",
		"design", "v1", "markdown", "yaml", "section", "preamble", "body":
		return true
	}
	return false
}

type recAcc struct {
	key            string
	display        string
	curated        bool
	documentCount  int
	categoryCounts map[string]int
}

// BuildRecommendedTerms computes ACL-scoped recommended search terms.
func BuildRecommendedTerms(docs []Document, principal Principal, query string, category *string, limit int) []RecommendedTerm {
	if limit <= 0 {
		limit = 8
	} else if limit > 20 {
		limit = 20
	}
	qLower := strings.ToLower(strings.TrimSpace(query))
	catFilter := ""
	if category != nil {
		catFilter = strings.TrimSpace(*category)
	}

	acc := make(map[string]*recAcc)
	for i := range docs {
		doc := &docs[i]
		if !principal.Allows(doc.AclScope) {
			continue
		}
		if catFilter != "" && !strings.EqualFold(doc.Category, catFilter) {
			continue
		}
		type cand struct {
			display string
			curated bool
		}
		perDoc := make(map[string]cand)
		addCand := func(raw string, curated bool) {
			trimmed := strings.TrimSpace(raw)
			if isNoiseRecommendation(trimmed) {
				return
			}
			k := strings.ToLower(trimmed)
			if prev, ok := perDoc[k]; ok {
				if curated {
					perDoc[k] = cand{display: trimmed, curated: true}
				} else {
					perDoc[k] = prev
				}
			} else {
				perDoc[k] = cand{display: trimmed, curated: curated}
			}
		}

		if strings.TrimSpace(doc.Tag) != "" {
			addCand(doc.Tag, false)
		}
		for _, t := range doc.Tags {
			addCand(t, false)
		}
		kwLimit := len(doc.Keywords)
		if kwLimit > 6 {
			kwLimit = 6
		}
		for _, kw := range doc.Keywords[:kwLimit] {
			addCand(kw, false)
		}

		titleLower := strings.ToLower(doc.Title)
		summaryLower := strings.ToLower(doc.Summary)
		for _, seed := range curatedRecommendationSeeds {
			sl := strings.ToLower(seed)
			matched := strings.Contains(titleLower, sl) || strings.Contains(summaryLower, sl)
			if !matched {
				for _, t := range doc.Tags {
					if strings.Contains(strings.ToLower(t), sl) {
						matched = true
						break
					}
				}
			}
			if matched {
				addCand(seed, true)
			}
		}

		if qLower != "" {
			for _, sec := range doc.Sections {
				h := strings.TrimSpace(sec.Heading)
				for _, p := range symbolHeadingPrefixes {
					if rest, ok := strings.CutPrefix(h, p); ok {
						h = strings.TrimSpace(rest)
						break
					}
				}
				if strings.Contains(strings.ToLower(h), qLower) {
					addCand(h, false)
				}
			}
		}

		for k, c := range perDoc {
			entry, ok := acc[k]
			if !ok {
				entry = &recAcc{
					key:            k,
					display:        c.display,
					curated:        c.curated,
					categoryCounts: make(map[string]int),
				}
				acc[k] = entry
			}
			if c.curated {
				entry.curated = true
			}
			entry.documentCount++
			entry.categoryCounts[doc.Category]++
		}
	}

	dominantCat := func(e *recAcc) *string {
		bestCat := ""
		bestN := 0
		for c, n := range e.categoryCounts {
			if n > bestN || (n == bestN && (bestCat == "" || c < bestCat)) {
				bestCat = c
				bestN = n
			}
		}
		if bestCat == "" {
			return nil
		}
		v := bestCat
		return &v
	}

	items := make([]*recAcc, 0, len(acc))
	if qLower != "" {
		for _, e := range acc {
			if e.key != qLower && (strings.HasPrefix(e.key, qLower) || strings.Contains(e.key, qLower)) {
				items = append(items, e)
			}
		}
		sort.Slice(items, func(i, j int) bool {
			a, b := items[i], items[j]
			ap, bp := strings.HasPrefix(a.key, qLower), strings.HasPrefix(b.key, qLower)
			if ap != bp {
				return ap
			}
			if a.curated != b.curated {
				return a.curated
			}
			if a.documentCount != b.documentCount {
				return a.documentCount > b.documentCount
			}
			ar, br := utf8.RuneCountInString(a.display), utf8.RuneCountInString(b.display)
			if ar != br {
				return ar < br
			}
			return a.key < b.key
		})
		if len(items) > limit {
			items = items[:limit]
		}
		out := make([]RecommendedTerm, 0, len(items))
		for _, e := range items {
			out = append(out, RecommendedTerm{
				Term:          e.display,
				Category:      dominantCat(e),
				DocumentCount: e.documentCount,
			})
		}
		return out
	}

	for _, e := range acc {
		items = append(items, e)
	}
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.curated != b.curated {
			return a.curated
		}
		if a.documentCount != b.documentCount {
			return a.documentCount > b.documentCount
		}
		return a.key < b.key
	})

	out := make([]RecommendedTerm, 0, limit)
	if catFilter == "" {
		used := make(map[string]bool)
		perCat := make(map[string]int)
		for _, e := range items {
			if len(out) >= limit {
				break
			}
			cat := dominantCat(e)
			ck := ""
			if cat != nil {
				ck = *cat
			}
			if perCat[ck] >= 2 {
				continue
			}
			perCat[ck]++
			used[e.key] = true
			out = append(out, RecommendedTerm{
				Term:          e.display,
				Category:      cat,
				DocumentCount: e.documentCount,
			})
		}
		for _, e := range items {
			if len(out) >= limit {
				break
			}
			if used[e.key] {
				continue
			}
			out = append(out, RecommendedTerm{
				Term:          e.display,
				Category:      dominantCat(e),
				DocumentCount: e.documentCount,
			})
		}
		return out
	}

	if len(items) > limit {
		items = items[:limit]
	}
	for _, e := range items {
		out = append(out, RecommendedTerm{
			Term:          e.display,
			Category:      dominantCat(e),
			DocumentCount: e.documentCount,
		})
	}
	return out
}

// BuildCorpusCatalog aggregates visible documents into a deterministic corpus catalog.
func BuildCorpusCatalog(docs []Document, principal Principal) (int, []CorpusCatalogEntry) {
	type acc struct {
		corpusID   string
		label      string
		categories map[string]int
		topics     map[string]int
		languages  map[string]bool
		versions   map[string]int
		tags       map[string]bool
		count      int
	}
	groups := make(map[string]*acc)
	total := 0
	for i := range docs {
		doc := &docs[i]
		if !principal.Allows(doc.AclScope) {
			continue
		}
		total++
		cid, label := classifyCorpus(doc)
		entry, ok := groups[cid]
		if !ok {
			entry = &acc{
				corpusID:   cid,
				label:      label,
				categories: make(map[string]int),
				topics:     make(map[string]int),
				languages:  make(map[string]bool),
				versions:   make(map[string]int),
				tags:       make(map[string]bool),
			}
			groups[cid] = entry
		}
		entry.count++
		entry.categories[doc.Category]++
		if doc.Topic != nil && strings.TrimSpace(*doc.Topic) != "" {
			entry.topics[*doc.Topic]++
		}
		if strings.TrimSpace(doc.Language) != "" {
			entry.languages[doc.Language] = true
		}
		if strings.TrimSpace(doc.Version) != "" {
			entry.versions[doc.Version]++
		}
		for _, t := range doc.Tags {
			trimmed := strings.TrimSpace(t)
			if trimmed != "" && len(entry.tags) < 12 {
				entry.tags[trimmed] = true
			}
		}
	}

	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	entries := make([]CorpusCatalogEntry, 0, len(keys))
	for _, k := range keys {
		g := groups[k]
		cat := maxCountKey(g.categories, "guide")
		var topicPtr *string
		if t := maxCountKey(g.topics, ""); t != "" {
			topicPtr = &t
		}
		langs := make([]string, 0, len(g.languages))
		for l := range g.languages {
			langs = append(langs, l)
		}
		sort.Strings(langs)
		lang := "en"
		if len(langs) > 0 {
			lang = strings.Join(langs, ",")
		}
		ver := maxCountKey(g.versions, "v1")
		tags := make([]string, 0, len(g.tags))
		for t := range g.tags {
			tags = append(tags, t)
		}
		sort.Strings(tags)

		entries = append(entries, CorpusCatalogEntry{
			CorpusID:      g.corpusID,
			Label:         g.label,
			Category:      cat,
			Topic:         topicPtr,
			Language:      lang,
			Version:       ver,
			DocumentCount: g.count,
			Tags:          tags,
		})
	}
	return total, entries
}

func classifyCorpus(doc *Document) (string, string) {
	path := doc.SourceURI
	if doc.SamplePath != nil && *doc.SamplePath != "" {
		path = *doc.SamplePath
	}
	trimmed := strings.TrimPrefix(path, "file:///")
	trimmed = strings.TrimPrefix(trimmed, "design://")
	trimmed = strings.TrimLeft(trimmed, "/")
	trimmed = strings.TrimPrefix(trimmed, "samples/")
	slug, _, hasSlash := strings.Cut(trimmed, "/")

	if doc.SourceID == "dok3search-manual" || strings.HasSuffix(path, "dok3search-manual.md") {
		return "dok3search-manual", "dok3search Product & Operations Manual"
	}
	if doc.SourceID == "dok3search-design" || slug == "design" {
		return "dok3search-design", "dok3search Architecture & Contracts (dok3search-design)"
	}
	switch slug {
	case "rust-std":
		return "rust-std", "Rust Standard Library (std/core/alloc)"
	case "rust-crates":
		return "rust-crates", "Rust Workspace & Dependency Crates (cargo doc)"
	case "rustc-error-codes":
		return "rustc-error-codes", "Rust Compiler Error Index (rustc --explain)"
	case "rust-reference":
		return "rust-reference", "The Rust Reference"
	case "rust-book":
		return "rust-book", "The Rust Programming Language"
	case "cargo-book":
		return "cargo-book", "The Cargo Book"
	case "comprehensive-rust":
		return "comprehensive-rust", "Comprehensive Rust (Korean)"
	case "go-reference":
		return "go-reference", "Go Reference & Practice Guides"
	case "doksam-blog":
		return "doksam-blog", "blog.doksam.com Curated Technical Corpus"
	case "kordoc":
		return "kordoc", "kordoc TypeScript Source Corpus"
	case "polyglot-samples":
		return "polyglot-samples", "Polyglot Sample Pack"
	default:
		if hasSlash && slug != "" {
			return slug, slug
		}
		if doc.SourceID != "" {
			return doc.SourceID, doc.Source
		}
		return "local-markdown", "Local Documents"
	}
}

func maxCountKey(m map[string]int, fallback string) string {
	bestKey := fallback
	bestCount := 0
	for k, c := range m {
		if c > bestCount || (c == bestCount && (bestKey == fallback || k < bestKey)) {
			bestKey = k
			bestCount = c
		}
	}
	return bestKey
}
