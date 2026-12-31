package search

import (
	"reflect"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/index"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

func TestSearchAutoScope(t *testing.T) {
	ops, err := domain.TryInternalScope("ops")
	if err != nil {
		t.Fatal(err)
	}
	doc := func(tag string, scope domain.AclScope) domain.Document {
		path := tag + "/Optional.md"
		return domain.Document{
			ID: path, RevisionID: "r", SourceID: "local-markdown", Source: "local", Title: "Optional",
			Category: "guide", Tag: tag, Tags: []string{tag, "local"}, SourceURI: "file:///" + path,
			SamplePath: &path, AclScope: scope, Body: "Optional container object",
		}
	}
	st := storage.NewInMemoryStore([]domain.Document{
		doc("java8", domain.PublicScope()), doc("java11", domain.PublicScope()), doc("java25", ops),
	})
	idx := index.NewInMemory("gen-1", analyzer.NewBuiltinEngine())
	for _, d := range st.ListDocuments() {
		idx.UpsertDocument(d)
	}
	idx.Commit(nil)
	svc := NewService(idx, st)

	on, off := true, false
	search := func(q string, auto *bool, tags ...string) domain.SearchResponse {
		t.Helper()
		resp, err := svc.Search(domain.AnonymousPublic(), domain.SearchRequest{Query: q, AutoScope: auto, Filters: domain.SearchFilters{Tags: tags}})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	got := search("JDK 8 Optional", &on)
	if len(got.Hits) != 1 || got.Hits[0].Tag != "java8" || got.Query != "JDK 8 Optional" ||
		got.AutoScope == nil || got.AutoScope.Status != domain.AutoScopeApplied || got.AutoScope.Query != "Optional" {
		t.Fatalf("applied: %+v", got)
	}
	// The caller's tag wins over the version in the query.
	if got := search("JDK 8 Optional", &on, "java11"); got.AutoScope.Status != domain.AutoScopeExplicit {
		t.Fatalf("explicit filter: %+v", got.AutoScope)
	}
	if got := search("path:java11/ JDK 8 Optional", &on); got.AutoScope.Status != domain.AutoScopeExplicit {
		t.Fatalf("explicit path: %+v", got.AutoScope)
	}
	// A version the caller may not read is reported like one that does not exist.
	if got := search("JDK 25 Optional", &on); got.AutoScope.Status != domain.AutoScopeUnknownVersion || len(got.AutoScope.Candidates) != 2 {
		t.Fatalf("hidden version: %+v", got.AutoScope)
	}
	// Without a usable version the response equals a plain search.
	plain := search("Java Optional", nil)
	if plain.AutoScope != nil {
		t.Fatal("auto_scope must be absent when nothing was applied")
	}
	// Omitting auto_scope applies it; false turns it off.
	if got := search("JDK 8 Optional", nil); len(got.Hits) != 1 || got.AutoScope == nil || got.AutoScope.Tag != "java8" {
		t.Fatalf("default: %+v", got)
	}
	raw := idx.Search(domain.AnonymousPublic(), domain.SearchRequest{Query: "JDK 8 Optional"})
	if got := search("JDK 8 Optional", &off); !reflect.DeepEqual(got, raw) {
		t.Fatalf("off must search the query as written: %+v", got)
	}
	auto := search("Java Optional", &on)
	auto.AutoScope = nil
	if !reflect.DeepEqual(plain, auto) {
		t.Fatalf("not narrowed search differs:\n%+v\n%+v", plain, auto)
	}
}
