package search

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// uriIndex maps a document's source_uri and sample path to document IDs. It
// is rebuilt when the store's mutation sequence moves.
type uriIndex struct {
	seq    uint64
	built  bool
	byURI  map[string][]string
	byPath map[string][]string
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
	doc, ok := s.store.GetDocument(id)
	if !ok {
		return domain.FetchResponse{}, domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("no document found for url %q", url))
	}
	if !principal.Allows(doc.AclScope) {
		return domain.FetchResponse{}, domain.NewError(domain.ErrKindForbidden, fmt.Sprintf("access denied to document %q", id))
	}

	content, format := doc.Body, "text"
	if doc.Markdown != nil && strings.TrimSpace(*doc.Markdown) != "" {
		content, format = *doc.Markdown, "markdown"
	}
	total := utf8.RuneCountInString(content)
	if req.StartIndex > total {
		return domain.FetchResponse{}, domain.NewError(domain.ErrKindInvalidInput, fmt.Sprintf("start_index %d is past the end of the document (%d characters)", req.StartIndex, total))
	}
	page := runeSlice(content, req.StartIndex, maxChars)
	returned := utf8.RuneCountInString(page)
	var next *int
	if end := req.StartIndex + returned; end < total {
		next = &end
	}

	sections := []domain.SectionSummary{}
	if req.StartIndex == 0 {
		sections = make([]domain.SectionSummary, len(doc.Sections))
		for i, sec := range doc.Sections {
			sections[i] = sec.ToSummary()
		}
	}
	return domain.FetchResponse{
		DocumentID:     doc.ID,
		RevisionID:     doc.RevisionID,
		Title:          doc.Title,
		SourceURI:      doc.SourceURI,
		SamplePath:     doc.SamplePath,
		Language:       doc.Language,
		Format:         format,
		Content:        page,
		StartIndex:     req.StartIndex,
		ReturnedChars:  returned,
		TotalChars:     total,
		NextStartIndex: next,
		Truncated:      next != nil,
		Sections:       sections,
	}, nil
}

// runeSlice returns at most n runes of s starting at rune offset start,
// without converting the whole string to runes.
func runeSlice(s string, start, n int) string {
	i := 0
	for r := 0; r < start && i < len(s); r++ {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	j := i
	for r := 0; r < n && j < len(s); r++ {
		_, size := utf8.DecodeRuneInString(s[j:])
		j += size
	}
	return s[i:j]
}

// resolveFetchURL maps url to one document ID the caller may read. It tries,
// in order: an exact document ID, an exact source_uri, then a relative path
// (with or without a file:// prefix or leading slash).
func (s *Service) resolveFetchURL(principal domain.Principal, url string) (string, error) {
	if _, ok := s.store.GetDocument(url); ok {
		return url, nil
	}
	byURI, byPath := s.currentURIIndex()
	if id, done, err := s.pickVisible(principal, url, byURI[url]); done {
		return id, err
	}
	path := url
	if strings.HasPrefix(strings.ToLower(path), "file:") {
		path = path[len("file:"):]
	}
	path = strings.TrimLeft(path, "/")
	if path != "" {
		if id, done, err := s.pickVisible(principal, url, byPath[path]); done {
			return id, err
		}
		if id, done, err := s.pickVisible(principal, url, byURI["file:///"+path]); done {
			return id, err
		}
	}
	return "", domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("no document found for url %q", url))
}

// pickVisible narrows candidate IDs to those the caller may read. done is
// false when none remain, so the caller tries the next way of resolving.
func (s *Service) pickVisible(principal domain.Principal, url string, ids []string) (string, bool, error) {
	var visible []string
	for _, id := range ids {
		if doc, ok := s.store.GetDocument(id); ok && principal.Allows(doc.AclScope) {
			visible = append(visible, id)
		}
	}
	switch len(visible) {
	case 0:
		return "", false, nil
	case 1:
		return visible[0], true, nil
	}
	sort.Strings(visible)
	shown := visible[:min(len(visible), domain.MaxFetchAmbiguousCandidates)]
	return "", true, domain.NewError(domain.ErrKindInvalidInput, fmt.Sprintf(
		"url %q matches %d documents; fetch one by document_id: %s",
		url, len(visible), strings.Join(shown, ", ")))
}

func (s *Service) currentURIIndex() (map[string][]string, map[string][]string) {
	seq := s.store.CurrentSequence()
	s.uriMu.RLock()
	if s.uris.built && s.uris.seq == seq {
		byURI, byPath := s.uris.byURI, s.uris.byPath
		s.uriMu.RUnlock()
		return byURI, byPath
	}
	s.uriMu.RUnlock()

	docs := s.store.ListDocumentMetas()
	byURI := make(map[string][]string, len(docs))
	byPath := make(map[string][]string, len(docs))
	for _, d := range docs {
		if d.SourceURI != "" {
			byURI[d.SourceURI] = append(byURI[d.SourceURI], d.ID)
		}
		if d.SamplePath != nil && *d.SamplePath != "" {
			p := strings.TrimLeft(*d.SamplePath, "/")
			byPath[p] = append(byPath[p], d.ID)
		}
	}
	s.uriMu.Lock()
	s.uris = uriIndex{seq: seq, built: true, byURI: byURI, byPath: byPath}
	s.uriMu.Unlock()
	return byURI, byPath
}
