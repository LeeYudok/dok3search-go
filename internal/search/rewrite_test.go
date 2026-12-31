package search

import (
	"reflect"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/index"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

func TestSearchQueryRewrite(t *testing.T) {
	ops, err := domain.TryInternalScope("ops")
	if err != nil {
		t.Fatal(err)
	}
	const question = "maxThreads의 기본값은 얼마인가요?"
	doc := func(id, body string, scope domain.AclScope) domain.Document {
		return domain.Document{ID: id, RevisionID: "r", SourceID: "s", Source: "s", Title: id, Category: "guide",
			Tag: "t", Tags: []string{"t"}, SourceURI: "file:///" + id, AclScope: scope, Body: body}
	}
	st := storage.NewInMemoryStore([]domain.Document{
		doc("connector", "maxThreads default is 200", domain.PublicScope()),
		doc("copied-question", question, domain.PublicScope()),
		doc("hidden", "maxThreads secret", ops),
		doc("errors", "ORA-00904 invalid identifier", domain.PublicScope()),
	})
	idx := index.NewInMemory("gen-1", analyzer.NewBuiltinEngine())
	for _, d := range st.ListDocuments() {
		idx.UpsertDocument(d)
	}
	idx.Commit(nil)
	svc := NewService(idx, st)
	on := true
	search := func(req domain.SearchRequest) domain.SearchResponse {
		t.Helper()
		resp, err := svc.Search(domain.AnonymousPublic(), req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// The document that only copies the question no longer hides the source.
	got := search(domain.SearchRequest{Query: question, QueryRewrite: &on})
	if got.TotalHits != 1 || got.Hits[0].DocumentID != "connector" || got.Query != question || got.QueryRewrite == nil || got.QueryRewrite.Query != "maxThreads" {
		t.Fatalf("rewrite: %+v", got)
	}
	got = search(domain.SearchRequest{Query: "ORA-00904는 왜 발생하나요?", QueryRewrite: &on})
	if len(got.Hits) != 1 || got.Hits[0].DocumentID != "errors" {
		t.Fatalf("error code: %+v", got)
	}
	// Off by default, and search terms are never changed.
	for _, req := range []domain.SearchRequest{
		{Query: question},
		{Query: "maxThreads default", QueryRewrite: &on},
		{Query: question, QueryRewrite: &on, SearchMode: domain.ModeIdent},
	} {
		if got, plain := search(req), idx.Search(domain.AnonymousPublic(), req); !reflect.DeepEqual(got, plain) {
			t.Errorf("%q changed: %+v", req.Query, got)
		}
	}
}
