package search

import (
	"errors"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/index"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

func TestSearchServiceEndToEndAndSectionPagination(t *testing.T) {
	ops, _ := domain.TryInternalScope("ops")
	longBody := strings.Repeat("가나다라마바사아자차", 5) // 50 runes
	docs := []domain.Document{
		{
			ID: "pub-1", RevisionID: "sha256:p1", SourceID: "local-markdown", Source: "local",
			Title: "Public Guide", Summary: "Public summary", Category: "guide",
			Tag: "rust", Tags: []string{"rust"}, Language: "ko", Version: "v1",
			SourceURI: "file:///guide.md", AclScope: domain.PublicScope(), Body: longBody,
			Sections: []domain.DocumentSection{
				{SectionID: "sec-1", Heading: "Intro", Anchor: "sec-1", Order: 0, LineStart: 1, LineEnd: 10, Body: longBody},
			},
		},
		{
			ID: "priv-1", RevisionID: "sha256:s1", SourceID: "local-markdown", Source: "local",
			Title: "Ops Policy", Summary: "Secret", Category: "policy",
			Tag: "ops", Tags: []string{"ops"}, Language: "ko", Version: "v1",
			SourceURI: "file:///secret.md", AclScope: ops, Body: "secret content",
		},
	}

	st := storage.NewInMemoryStore(docs)
	idx := index.NewInMemory("gen-svc", analyzer.NewBuiltinEngine())
	for _, d := range st.ListDocuments() {
		idx.UpsertDocument(d)
	}
	idx.Commit(nil)
	svc := NewService(idx, st)

	// ACL denial on private doc.
	if _, err := svc.GetDocument(domain.AnonymousPublic(), "priv-1"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for private doc, got %v", err)
	}
	if _, err := svc.GetOriginal(domain.AnonymousPublic(), "priv-1"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for private original, got %v", err)
	}

	// Section pagination: 50 runes with max_chars=20 -> 3 pages.
	page1, err := svc.GetSection(domain.AnonymousPublic(), domain.SectionReadRequest{
		DocumentID: "pub-1", SectionID: "sec-1", MaxChars: 20,
	})
	if err != nil || !page1.Truncated || page1.NextCursor == nil || *page1.NextCursor != 20 {
		t.Fatalf("page1 = %+v, err=%v", page1, err)
	}
	page2, err := svc.GetSection(domain.AnonymousPublic(), domain.SectionReadRequest{
		DocumentID: "pub-1", SectionID: "sec-1", Cursor: page1.NextCursor, MaxChars: 40,
	})
	if err != nil || page2.Truncated || page2.NextCursor != nil {
		t.Fatalf("page2 = %+v, err=%v", page2, err)
	}

	// Query length limit enforced.
	if _, err := svc.Search(domain.AnonymousPublic(), domain.SearchRequest{Query: strings.Repeat("a", 513)}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for >512 char query, got %v", err)
	}

	// Cached corpora & empty-query recommendations do not share mutable slices.
	c1 := svc.ListCorpora(domain.AnonymousPublic(), "test")
	if c1.TotalDocuments != 1 || len(c1.Corpora) != 1 {
		t.Fatalf("ListCorpora c1 = %+v", c1)
	}
	c1.Corpora[0].Label = "mutated"
	c2 := svc.ListCorpora(domain.AnonymousPublic(), "test")
	if c2.Corpora[0].Label == "mutated" {
		t.Fatal("cached ListCorpora slice leaked mutation")
	}

	r1 := svc.RecommendTerms(domain.AnonymousPublic(), "", nil, 8)
	if len(r1.Recommendations) == 0 {
		t.Fatalf("expected recommendations, got %+v", r1)
	}
	r1.Recommendations[0].Term = "mutated"
	r2 := svc.RecommendTerms(domain.AnonymousPublic(), "", nil, 8)
	if r2.Recommendations[0].Term == "mutated" {
		t.Fatal("cached RecommendTerms slice leaked mutation")
	}
}
