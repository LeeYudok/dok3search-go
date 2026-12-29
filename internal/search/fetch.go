package search

import (
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

const (
	// fetchCacheEntries and fetchCacheBytes bound the documents kept between
	// kb_fetch pages. Paging a long document then decompresses it once and
	// resumes from the previous page's byte offset instead of rescanning.
	fetchCacheEntries = 4
	fetchCacheBytes   = 32 << 20
)

// fetchEntry is the readable content of one document at one store sequence,
// with the rune/byte position where its last page ended.
type fetchEntry struct {
	docID    string
	seq      uint64
	content  string
	format   string
	total    int
	sections []domain.SectionSummary
	// lastRune/lastByte mark where the previous page ended.
	lastRune int
	lastByte int
}

// fetchCache is a small most-recently-used list; its size is bounded by
// fetchCacheEntries and fetchCacheBytes, so memory stays flat however many
// documents are fetched.
type fetchCache struct {
	mu      sync.Mutex
	entries []fetchEntry
}

func (c *fetchCache) get(docID string, seq uint64) (fetchEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, e := range c.entries {
		if e.docID == docID && e.seq == seq {
			// Move to front.
			copy(c.entries[1:i+1], c.entries[:i])
			c.entries[0] = e
			return e, true
		}
	}
	return fetchEntry{}, false
}

func (c *fetchCache) put(e fetchEntry) {
	if len(e.content) > fetchCacheBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	size := len(e.content)
	next := make([]fetchEntry, 0, fetchCacheEntries)
	next = append(next, e)
	for _, old := range c.entries {
		if old.docID == e.docID || len(next) >= fetchCacheEntries || size+len(old.content) > fetchCacheBytes {
			continue
		}
		size += len(old.content)
		next = append(next, old)
	}
	c.entries = next
}

// Fetch reads one page of an authorized document addressed by document ID,
// source_uri or source-relative path. Documents the caller may not read are
// never resolved from a URI or path, so their existence is not revealed.
func (s *Service) Fetch(principal domain.Principal, req domain.FetchRequest) (domain.FetchResponse, error) {
	url := strings.TrimSpace(req.URL)
	if url == "" {
		return domain.FetchResponse{}, domain.NewError(domain.ErrKindInvalidInput, "url must not be empty")
	}
	if req.StartIndex < 0 {
		return domain.FetchResponse{}, domain.NewError(domain.ErrKindInvalidInput, "start_index must not be negative")
	}
	maxChars := req.MaxChars
	if maxChars <= 0 {
		maxChars = domain.DefaultFetchMaxChars
	}
	maxChars = min(maxChars, domain.MaxSectionMaxChars)

	id, err := s.resolveFetchURL(principal, url)
	if err != nil {
		return domain.FetchResponse{}, err
	}
	meta, seq, ok := s.store.GetDocumentMeta(id)
	if !ok {
		return domain.FetchResponse{}, domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("no document found for url %q", url))
	}
	if !principal.Allows(meta.AclScope) {
		return domain.FetchResponse{}, domain.NewError(domain.ErrKindForbidden, fmt.Sprintf("access denied to document %q", id))
	}

	entry, ok := s.fetches.get(id, seq)
	if !ok {
		doc, found := s.store.GetDocument(id)
		if !found {
			return domain.FetchResponse{}, domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("no document found for url %q", url))
		}
		entry = fetchEntry{docID: id, seq: seq, content: doc.Body, format: "text"}
		if doc.Markdown != nil && strings.TrimSpace(*doc.Markdown) != "" {
			entry.content, entry.format = *doc.Markdown, "markdown"
		}
		entry.total = utf8.RuneCountInString(entry.content)
		entry.sections = make([]domain.SectionSummary, len(doc.Sections))
		for i, sec := range doc.Sections {
			entry.sections[i] = sec.ToSummary()
		}
	}
	if req.StartIndex > entry.total {
		return domain.FetchResponse{}, domain.NewError(domain.ErrKindInvalidInput, fmt.Sprintf("start_index %d is past the end of the document (%d characters)", req.StartIndex, entry.total))
	}

	// Find the page's first byte, resuming from the previous page when the
	// request continues it, so sequential paging is linear overall.
	from, fromRune := 0, 0
	if entry.lastRune > 0 && entry.lastRune <= req.StartIndex {
		from, fromRune = entry.lastByte, entry.lastRune
	}
	begin := advanceRunes(entry.content, from, req.StartIndex-fromRune)
	end := advanceRunes(entry.content, begin, maxChars)
	page := entry.content[begin:end]
	returned := utf8.RuneCountInString(page)
	var next *int
	if stop := req.StartIndex + returned; stop < entry.total {
		next = &stop
	}
	entry.lastRune, entry.lastByte = req.StartIndex+returned, end
	s.fetches.put(entry)

	sections := []domain.SectionSummary{}
	if req.StartIndex == 0 {
		sections = entry.sections
	}
	return domain.FetchResponse{
		DocumentID:     meta.ID,
		RevisionID:     meta.RevisionID,
		Title:          meta.Title,
		SourceURI:      meta.SourceURI,
		SamplePath:     meta.SamplePath,
		Language:       meta.Language,
		Format:         entry.format,
		Content:        page,
		StartIndex:     req.StartIndex,
		ReturnedChars:  returned,
		TotalChars:     entry.total,
		NextStartIndex: next,
		Truncated:      next != nil,
		Sections:       sections,
	}, nil
}

// advanceRunes returns the byte offset n runes after byte offset i in s.
func advanceRunes(s string, i, n int) int {
	for ; n > 0 && i < len(s); n-- {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return i
}

// resolveFetchURL maps url to one document ID. It tries, in order: an exact
// document ID, an api:// URI (whose path is the document ID), then a relative
// path from the index's path map (with or without file:// and leading
// slashes). Every step is a map lookup; nothing scans the corpus.
func (s *Service) resolveFetchURL(principal domain.Principal, url string) (string, error) {
	if _, _, ok := s.store.GetDocumentMeta(url); ok {
		return url, nil
	}
	if rest, ok := strings.CutPrefix(url, "api://"); ok && rest != "" {
		if _, _, ok := s.store.GetDocumentMeta(rest); ok {
			return rest, nil
		}
	}
	path := url
	if len(path) >= len("file:") && strings.EqualFold(path[:len("file:")], "file:") {
		path = path[len("file:"):]
	}
	path = strings.TrimLeft(path, "/")
	if path != "" {
		ids := s.idx.FetchPathCandidates(principal, path)
		switch len(ids) {
		case 0:
		case 1:
			return ids[0], nil
		default:
			shown := ids[:min(len(ids), domain.MaxFetchAmbiguousCandidates)]
			return "", domain.NewError(domain.ErrKindInvalidInput, fmt.Sprintf(
				"url %q matches %d documents; fetch one by document_id: %s",
				url, len(ids), strings.Join(shown, ", ")))
		}
	}
	return "", domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("no document found for url %q", url))
}
