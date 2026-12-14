package search

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/index"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

const maxQueryChars = 512

// Service coordinates search, document/section reading, corpora catalog, and mutations.
type Service struct {
	idx   *index.Index
	store *storage.Store
}

// NewService creates a SearchService over idx and store.
func NewService(idx *index.Index, store *storage.Store) *Service {
	return &Service{idx: idx, store: store}
}

// Engine returns the active analyzer engine.
func (s *Service) Engine() *analyzer.Engine {
	return s.idx.Engine()
}

// Index returns the underlying Index.
func (s *Service) Index() *index.Index {
	return s.idx
}

// Store returns the underlying Store.
func (s *Service) Store() *storage.Store {
	return s.store
}

// HealthReady reports readiness, document count, and active snapshot metadata.
func (s *Service) HealthReady(mode string) domain.HealthReadyResponse {
	return domain.HealthReadyResponse{
		Status:        "ready",
		Mode:          mode,
		DocumentCount: s.idx.DocCount(),
		Snapshot:      s.idx.SnapshotMeta(),
	}
}

// Search executes an ACL-scoped search request.
func (s *Service) Search(principal domain.Principal, req domain.SearchRequest) (domain.SearchResponse, error) {
	if utf8.RuneCountInString(req.Query) > maxQueryChars {
		return domain.SearchResponse{}, domain.NewError(domain.ErrKindInvalidInput, fmt.Sprintf("query exceeds maximum length of %d characters", maxQueryChars))
	}
	return s.idx.Search(principal, req), nil
}

// GetDocument returns full document detail if authorized.
func (s *Service) GetDocument(principal domain.Principal, id string) (domain.DocumentDetail, error) {
	if strings.TrimSpace(id) == "" {
		return domain.DocumentDetail{}, domain.NewError(domain.ErrKindInvalidInput, "document_id must not be empty")
	}
	doc, ok := s.store.GetDocument(id)
	if !ok {
		return domain.DocumentDetail{}, domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("document %q not found", id))
	}
	if !principal.Allows(doc.AclScope) {
		return domain.DocumentDetail{}, domain.NewError(domain.ErrKindForbidden, fmt.Sprintf("access denied to document %q", id))
	}
	return doc.ToDetail(nil), nil
}

// GetOriginal returns the verified raw bytes of a document if authorized.
func (s *Service) GetOriginal(principal domain.Principal, id string) (domain.OriginalPayload, error) {
	if strings.TrimSpace(id) == "" {
		return domain.OriginalPayload{}, domain.NewError(domain.ErrKindInvalidInput, "document_id must not be empty")
	}
	doc, ok := s.store.GetDocument(id)
	if !ok {
		return domain.OriginalPayload{}, domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("document %q not found", id))
	}
	if !principal.Allows(doc.AclScope) {
		return domain.OriginalPayload{}, domain.NewError(domain.ErrKindForbidden, fmt.Sprintf("access denied to document %q", id))
	}
	return s.store.GetOriginal(id)
}

// GetSection returns a bounded, cursor-paginated slice of a single document section.
func (s *Service) GetSection(principal domain.Principal, req domain.SectionReadRequest) (domain.SectionReadResponse, error) {
	if strings.TrimSpace(req.DocumentID) == "" || strings.TrimSpace(req.SectionID) == "" {
		return domain.SectionReadResponse{}, domain.NewError(domain.ErrKindInvalidInput, "document_id and section_id must not be empty")
	}
	norm := req.Normalized()
	doc, ok := s.store.GetDocument(norm.DocumentID)
	if !ok {
		return domain.SectionReadResponse{}, domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("document %q not found", norm.DocumentID))
	}
	if !principal.Allows(doc.AclScope) {
		return domain.SectionReadResponse{}, domain.NewError(domain.ErrKindForbidden, fmt.Sprintf("access denied to document %q", norm.DocumentID))
	}

	var sec *domain.DocumentSection
	for i := range doc.Sections {
		if doc.Sections[i].SectionID == norm.SectionID {
			sec = &doc.Sections[i]
			break
		}
	}
	if sec == nil {
		return domain.SectionReadResponse{}, domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("section %q not found in document %q", norm.SectionID, norm.DocumentID))
	}

	runes := []rune(sec.Body)
	start := 0
	if norm.Cursor != nil && *norm.Cursor > 0 {
		start = *norm.Cursor
	}
	if start > len(runes) {
		start = len(runes)
	}
	end := start + norm.MaxChars
	truncated := false
	var nextCursor *int
	if end < len(runes) {
		truncated = true
		nc := end
		nextCursor = &nc
	} else {
		end = len(runes)
	}

	var lsPtr, lePtr *int
	if sec.LineStart > 0 {
		v := sec.LineStart
		lsPtr = &v
	}
	if sec.LineEnd > 0 {
		v := sec.LineEnd
		lePtr = &v
	}

	return domain.SectionReadResponse{
		SourceRevision: doc.RevisionID,
		HeadingPath:    []string{doc.Title, sec.Heading},
		Citation: domain.SectionCitation{
			SourceURI: doc.SourceURI,
			Section:   sec.SectionID,
			LineStart: lsPtr,
			LineEnd:   lePtr,
		},
		Text:       string(runes[start:end]),
		NextCursor: nextCursor,
		Truncated:  truncated,
	}, nil
}

// ListCorpora returns the ACL-scoped corpus catalog.
func (s *Service) ListCorpora(principal domain.Principal, mode string) domain.CorpusCatalogResponse {
	docs := s.store.ListDocumentMetas()
	total, corpora := domain.BuildCorpusCatalog(docs, principal)
	return domain.CorpusCatalogResponse{
		Mode:           mode,
		TotalDocuments: total,
		Corpora:        corpora,
		Snapshot:       s.idx.SnapshotMeta(),
	}
}

// RecommendTerms returns ACL-scoped recommended search terms.
func (s *Service) RecommendTerms(principal domain.Principal, query string, category *string, limit int) domain.SearchRecommendationsResponse {
	docs := s.store.ListDocumentMetas()
	recs := domain.BuildRecommendedTerms(docs, principal, query, category, limit)
	return domain.SearchRecommendationsResponse{
		Query:           query,
		Category:        category,
		Recommendations: recs,
		Snapshot:        s.idx.SnapshotMeta(),
	}
}

// LookupFiles performs exact relative path/svcid/name batch lookups under ACL.
func (s *Service) LookupFiles(principal domain.Principal, req domain.FileBatchRequest) domain.FileBatchResult {
	if len(req.Paths) == 0 && len(req.SvcIDs) == 0 && len(req.Names) == 0 {
		return domain.FileBatchResult{
			Files:     []domain.FileBatchItem{},
			Unmatched: []string{},
		}
	}
	return s.idx.LookupFiles(principal, req)
}

// GetClassification returns classification metadata if authorized.
func (s *Service) GetClassification(principal domain.Principal, id string) (domain.DocumentClassification, error) {
	doc, ok := s.store.GetDocument(id)
	if !ok {
		return domain.DocumentClassification{}, domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("document %q not found", id))
	}
	if !principal.Allows(doc.AclScope) {
		return domain.DocumentClassification{}, domain.NewError(domain.ErrKindForbidden, fmt.Sprintf("access denied to document %q", id))
	}
	cls, _ := s.store.GetClassification(id)
	return cls, nil
}
