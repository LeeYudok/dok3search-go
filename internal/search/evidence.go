package search

import (
	"encoding/json"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

const (
	minEvidenceTokens  = 200
	maxEvidenceTokens  = 32000
	defaultEvidenceTop = 8
	minExcerptTokens   = 40 // a shorter excerpt is listed without text instead
	maxNotIncluded     = 5
)

// estimateTokens approximates a model's token count from characters. It errs
// high: about four letters, two marks or one non-Latin letter per token.
func estimateTokens(s string) int {
	n := 0.0
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == ' ':
			n += 0.27
		case r < utf8.RuneSelf:
			n += 0.6
		default:
			n++
		}
	}
	return int(math.Ceil(n))
}

func jsonTokens[T any](v T) int {
	raw, _ := json.Marshal(v)
	return estimateTokens(string(raw))
}

// SearchEvidence runs req and packs the matched sections, best first, into
// about maxTokens tokens. Sections with the same text are returned once.
func (s *Service) SearchEvidence(principal domain.Principal, req domain.SearchRequest, maxTokens int) (domain.EvidenceResponse, error) {
	if maxTokens < minEvidenceTokens || maxTokens > maxEvidenceTokens {
		return domain.EvidenceResponse{}, domain.NewError(domain.ErrKindInvalidInput, "max_tokens must be between 200 and 32000")
	}
	if req.Live && s.live != nil {
		// Live hits have no stored sections; quoting the store would be stale.
		return domain.EvidenceResponse{}, domain.NewError(domain.ErrKindInvalidInput, "max_tokens cannot be combined with live")
	}
	if req.Limit <= 0 {
		req.Limit = defaultEvidenceTop
	}
	noSnippets := false
	req.IncludeSnippets = &noSnippets
	found, err := s.Search(principal, req)
	if err != nil {
		return domain.EvidenceResponse{}, err
	}
	out := domain.EvidenceResponse{
		Query: found.Query, TotalHits: found.TotalHits, MaxTokens: maxTokens,
		Evidence: []domain.Evidence{}, NotIncluded: []domain.EvidenceRef{},
		AutoScope: found.AutoScope, QueryRewrite: found.QueryRewrite,
	}
	terms := s.Engine().NormalizeQueryTerms(domain.ParseQueryOperators(found.Query).FreeQuery)
	left := maxTokens - jsonTokens(out)
	same := make(map[string]int)
	for i, hit := range found.Hits {
		ref, body, ok := s.matchedSection(principal, hit, terms)
		if !ok {
			continue
		}
		key := ref.Heading + "\n" + strings.Join(strings.Fields(body), " ")
		if at, dup := same[key]; dup {
			if cost := jsonTokens(ref) + 6; cost <= left {
				out.Evidence[at].SameText = append(out.Evidence[at].SameText, ref)
				left -= cost
			}
			continue
		}
		// Half of what is left goes to each hit, so one long section cannot
		// push out the others; the last hit may use all of it.
		share := left / 2
		if i == len(found.Hits)-1 {
			share = left
		}
		item := domain.Evidence{EvidenceRef: ref}
		room := share - jsonTokens(item) - 12 // cursors
		if text, from, to := excerpt(body, terms, room); room >= minExcerptTokens && text != "" {
			item.Text, item.Cursor = text, from
			if to < utf8.RuneCountInString(body) {
				item.NextCursor = &to
			}
			left -= jsonTokens(item)
			same[key] = len(out.Evidence)
			out.Evidence = append(out.Evidence, item)
			continue
		}
		if cost := jsonTokens(ref) + 1; len(out.NotIncluded) < maxNotIncluded && cost <= left {
			out.NotIncluded = append(out.NotIncluded, ref)
			left -= cost
		}
	}
	out.EstimatedTokens = jsonTokens(out)
	return out, nil
}

// mentions counts the terms that occur in text.
func mentions(text string, terms []string) int {
	lower, n := strings.ToLower(text), 0
	for _, t := range terms {
		if strings.Contains(lower, t) {
			n++
		}
	}
	return n
}

// matchedSection loads the section that mentions most of the terms, or the
// whole body of a document without sections. The index picks its section mostly
// by heading, so that one only decides ties. The ACL is checked again on the
// stored document.
func (s *Service) matchedSection(principal domain.Principal, hit domain.SearchHit, terms []string) (domain.EvidenceRef, string, bool) {
	doc, ok := s.store.GetDocument(hit.DocumentID)
	if !ok || !principal.Allows(doc.AclScope) {
		return domain.EvidenceRef{}, "", false
	}
	ref := domain.EvidenceRef{DocumentID: doc.ID, Path: doc.SourceURI, Heading: doc.Title}
	if doc.SamplePath != nil {
		ref.Path = *doc.SamplePath
	}
	pick, best := -1, 0
	for i, sec := range doc.Sections {
		n := 2 * mentions(sec.Heading+"\n"+sec.Body, terms)
		if hit.MatchedSectionID != nil && sec.SectionID == *hit.MatchedSectionID {
			n++
		}
		if n > best {
			pick, best = i, n
		}
	}
	if pick < 0 {
		return ref, doc.Body, true
	}
	sec := doc.Sections[pick]
	ref.SectionID, ref.Heading, ref.LineStart, ref.LineEnd = sec.SectionID, sec.Heading, sec.LineStart, sec.LineEnd
	return ref, sec.Body, true
}

// block is a paragraph, a fenced code block or a table; from and to are rune offsets.
type block struct {
	text     string
	from, to int
	fence    string
}

func splitBlocks(body string) []block {
	var out []block
	var cur block
	open, table := false, false
	pos := 0
	flush := func() {
		if strings.TrimSpace(cur.text) != "" {
			out = append(out, cur)
		}
		cur = block{from: pos}
		table = false
	}
	for line := range strings.Lines(body) {
		trimmed := strings.TrimSpace(line)
		marker := ""
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			marker = trimmed[:3]
		}
		isRow := strings.HasPrefix(trimmed, "|")
		if !open && (marker != "" || isRow != table && cur.text != "") {
			flush()
		}
		cur.text += line
		pos += utf8.RuneCountInString(line)
		cur.to = pos
		switch {
		case open && marker == cur.fence && trimmed == marker:
			open = false
			flush()
		case open:
		case marker != "":
			open, cur.fence = true, marker
		case trimmed == "":
			flush()
		default:
			table = isRow
		}
	}
	flush()
	return out
}

// excerpt returns the part of body that fits in limit tokens and its rune
// range. It keeps whole blocks and, when the start does not reach them, begins
// at the block that mentions most of the query terms.
func excerpt(body string, terms []string, limit int) (string, int, int) {
	if limit <= 0 {
		return "", 0, 0
	}
	cost := func(s string) int { return jsonTokens(s) }
	if cost(body) <= limit {
		return body, 0, utf8.RuneCountInString(body)
	}
	blocks := splitBlocks(body)
	if len(blocks) == 0 {
		return "", 0, 0
	}
	anchor, best := 0, 0
	for i, b := range blocks {
		if n := mentions(b.text, terms); n > best {
			anchor, best = i, n
		}
	}
	lead := 0
	for _, b := range blocks[:anchor+1] {
		lead += cost(b.text)
	}
	first := 0
	if lead > limit {
		first = anchor
	}
	var text strings.Builder
	used, end := 0, blocks[first].from
	for _, b := range blocks[first:] {
		if used+cost(b.text) > limit {
			break
		}
		used += cost(b.text)
		text.WriteString(b.text)
		end = b.to
	}
	if text.Len() > 0 {
		return text.String(), blocks[first].from, end
	}
	cut, runes := cutBlock(blocks[first], limit)
	return cut, blocks[first].from, blocks[first].from + runes
}

// cutBlock shortens a block that does not fit: tables and code after a line,
// prose after a sentence. A cut code block is closed again.
func cutBlock(b block, limit int) (string, int) {
	var parts []string
	if strings.Count(strings.TrimSpace(b.text), "\n") > 0 {
		for line := range strings.Lines(b.text) {
			parts = append(parts, line)
		}
	} else {
		parts = strings.SplitAfter(b.text, ". ")
	}
	closing := ""
	if b.fence != "" {
		closing = b.fence + "\n"
		limit -= jsonTokens(closing)
	}
	kept, used := "", 0
	n := 0
	for _, p := range parts {
		if used+jsonTokens(p) > limit {
			break
		}
		used += jsonTokens(p)
		kept += p
		n++
	}
	// A heading row or an opening fence alone says nothing.
	if n == 0 || b.fence != "" && n < 2 || strings.HasPrefix(strings.TrimSpace(b.text), "|") && n < 3 {
		return "", 0
	}
	return kept + closing, utf8.RuneCountInString(kept)
}
