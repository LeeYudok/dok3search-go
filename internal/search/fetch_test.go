package search

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/index"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

func fetchTestService(t *testing.T) (*Service, *storage.Store, domain.AclScope) {
	t.Helper()
	ops, _ := domain.TryInternalScope("ops")
	md := "# 설치 가이드\n\n" + strings.Repeat("폐쇄망 설치 단계 ", 40)
	guidePath, dupPath := "guide/install.md", "shared/readme.md"
	docs := []domain.Document{
		{
			ID: "local-markdown:guide/install.md", SourceID: "local-markdown", Title: "설치 가이드",
			SourceURI: "file:///guide/install.md", SamplePath: &guidePath, Language: "markdown",
			AclScope: domain.PublicScope(), Body: "설치 가이드 본문", Markdown: &md,
			Sections: []domain.DocumentSection{{SectionID: "intro", Heading: "설치 가이드", Order: 0, LineStart: 1, LineEnd: 3}},
		},
		{
			ID: "api:runbook-7", SourceID: "api", Title: "Runbook 7", SourceURI: "api://runbook-7",
			Language: "text", AclScope: domain.PublicScope(), Body: "plain runbook body",
		},
		{
			ID: "secret:plan.md", SourceID: "secret", Title: "Plan", SourceURI: "file:///plan.md",
			AclScope: ops, Body: "classified",
		},
		// The same relative path in two sources: ambiguous for a public caller.
		{ID: "a:shared/readme.md", SourceID: "a", SourceURI: "file:///shared/readme.md", SamplePath: &dupPath, AclScope: domain.PublicScope(), Body: "readme a"},
		{ID: "b:shared/readme.md", SourceID: "b", SourceURI: "file:///shared/readme.md", SamplePath: &dupPath, AclScope: domain.PublicScope(), Body: "readme b"},
		{ID: "c:shared/readme.md", SourceID: "c", SourceURI: "file:///shared/readme.md", SamplePath: &dupPath, AclScope: ops, Body: "readme c"},
	}
	st := storage.NewInMemoryStore(docs)
	idx := index.NewInMemory("gen-fetch", analyzer.NewBuiltinEngine())
	for _, d := range st.ListDocuments() {
		idx.UpsertDocument(d)
	}
	idx.Commit(nil)
	return NewService(idx, st), st, ops
}

func TestFetchResolvesIDsURIsAndPaths(t *testing.T) {
	svc, _, _ := fetchTestService(t)
	pub := domain.AnonymousPublic()
	for _, url := range []string{
		"local-markdown:guide/install.md",
		"file:///guide/install.md",
		"guide/install.md",
		"/guide/install.md",
		"file:guide/install.md",
		"  file:///guide/install.md  ",
	} {
		got, err := svc.Fetch(pub, domain.FetchRequest{URL: url})
		if err != nil || got.DocumentID != "local-markdown:guide/install.md" {
			t.Fatalf("Fetch(%q) = %q, %v", url, got.DocumentID, err)
		}
	}
	got, err := svc.Fetch(pub, domain.FetchRequest{URL: "api://api:runbook-7"})
	if err != nil || got.Format != "text" || got.Content != "plain runbook body" || got.NextStartIndex != nil || got.Truncated {
		t.Fatalf("api doc = %+v, %v", got, err)
	}
	if got.Sections == nil {
		t.Fatal("sections must serialize as [] not null")
	}
	if _, err := svc.Fetch(pub, domain.FetchRequest{URL: "file:///missing.md"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing doc err = %v", err)
	}
	if _, err := svc.Fetch(pub, domain.FetchRequest{URL: "  "}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("empty url err = %v", err)
	}
}

func TestFetchPagesMarkdownByCharacters(t *testing.T) {
	svc, st, _ := fetchTestService(t)
	pub := domain.AnonymousPublic()
	doc, _ := st.GetDocument("local-markdown:guide/install.md")
	full := *doc.Markdown

	var b strings.Builder
	start, pages := 0, 0
	for {
		got, err := svc.Fetch(pub, domain.FetchRequest{URL: "guide/install.md", StartIndex: start, MaxChars: 37})
		if err != nil {
			t.Fatal(err)
		}
		pages++
		if got.Format != "markdown" || got.TotalChars != len([]rune(full)) || got.StartIndex != start {
			t.Fatalf("page %d meta = %+v", pages, got)
		}
		if (pages == 1) != (len(got.Sections) == 1) {
			t.Fatalf("page %d has %d sections; the outline belongs to the first page only", pages, len(got.Sections))
		}
		b.WriteString(got.Content)
		if got.NextStartIndex == nil {
			if got.Truncated {
				t.Fatal("last page marked truncated")
			}
			break
		}
		if got.ReturnedChars != 37 || *got.NextStartIndex != start+37 || !got.Truncated {
			t.Fatalf("page %d = returned %d next %v", pages, got.ReturnedChars, *got.NextStartIndex)
		}
		start = *got.NextStartIndex
	}
	if b.String() != full {
		t.Fatalf("pages do not reassemble the document:\n%q\n%q", b.String(), full)
	}
	if want := (len([]rune(full)) + 36) / 37; pages != want {
		t.Fatalf("pages = %d, want %d", pages, want)
	}

	if _, err := svc.Fetch(pub, domain.FetchRequest{URL: "guide/install.md", StartIndex: len([]rune(full)) + 1}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("past-end err = %v", err)
	}
	if _, err := svc.Fetch(pub, domain.FetchRequest{URL: "guide/install.md", StartIndex: -1}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("negative start err = %v", err)
	}
	got, err := svc.Fetch(pub, domain.FetchRequest{URL: "guide/install.md", MaxChars: 1 << 30})
	if err != nil || got.NextStartIndex != nil || got.Content != full {
		t.Fatalf("max_chars cap: %v %+v", err, got.NextStartIndex)
	}
}

func TestFetchHonorsACLAndAmbiguity(t *testing.T) {
	svc, _, ops := fetchTestService(t)
	pub := domain.AnonymousPublic()

	// A URI or path never resolves to a document the caller cannot read.
	for _, url := range []string{"file:///plan.md", "plan.md"} {
		if _, err := svc.Fetch(pub, domain.FetchRequest{URL: url}); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("Fetch(%q) as public: err = %v, want not found", url, err)
		}
	}
	if _, err := svc.Fetch(pub, domain.FetchRequest{URL: "secret:plan.md"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("by id err = %v, want forbidden (same as kb_get_document)", err)
	}
	opsUser := domain.Principal{Subject: "op", AllowedScopes: []domain.AclScope{domain.PublicScope(), ops}}
	if got, err := svc.Fetch(opsUser, domain.FetchRequest{URL: "plan.md"}); err != nil || got.Content != "classified" {
		t.Fatalf("ops user: %v", err)
	}

	// Two public documents share the path: the error lists them, not the hidden third.
	_, err := svc.Fetch(pub, domain.FetchRequest{URL: "shared/readme.md"})
	if !errors.Is(err, domain.ErrInvalidInput) || !strings.Contains(err.Error(), "matches 2 documents") ||
		!strings.Contains(err.Error(), "a:shared/readme.md, b:shared/readme.md") || strings.Contains(err.Error(), "c:") {
		t.Fatalf("ambiguous err = %v", err)
	}
	if got, err := svc.Fetch(pub, domain.FetchRequest{URL: "b:shared/readme.md"}); err != nil || got.Content != "readme b" {
		t.Fatalf("by id after ambiguity: %v", err)
	}
}

func TestFetchSeesNewDocumentsAfterMutation(t *testing.T) {
	svc, st, _ := fetchTestService(t)
	pub := domain.AnonymousPublic()
	if _, err := svc.Fetch(pub, domain.FetchRequest{URL: "file:///new.md"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("before upsert err = %v", err)
	}
	fresh := domain.Document{ID: "local-markdown:new.md", SourceURI: "file:///new.md", AclScope: domain.PublicScope(), Body: "fresh"}
	if _, err := st.UpsertDocument(fresh, nil, ""); err != nil {
		t.Fatal(err)
	}
	svc.Index().UpsertDocument(fresh)
	svc.Index().Commit(nil)
	if got, err := svc.Fetch(pub, domain.FetchRequest{URL: "new.md"}); err != nil || got.Content != "fresh" {
		t.Fatalf("after upsert: %+v, %v", got, err)
	}
	// A cached document is re-read once the store changes.
	fresh.Body = "fresher"
	if _, err := st.UpsertDocument(fresh, nil, ""); err != nil {
		t.Fatal(err)
	}
	if got, err := svc.Fetch(pub, domain.FetchRequest{URL: "local-markdown:new.md"}); err != nil || got.Content != "fresher" {
		t.Fatalf("after update: %+v, %v", got, err)
	}
}

func TestFetchCacheStaysBounded(t *testing.T) {
	var c fetchCache
	for i := 0; i < 10; i++ {
		c.put(fetchEntry{docID: fmt.Sprint(i), content: "x"})
	}
	if len(c.entries) != fetchCacheEntries || c.entries[0].docID != "9" {
		t.Fatalf("entries = %d, front %q", len(c.entries), c.entries[0].docID)
	}
	if _, ok := c.get("6", 0); !ok {
		t.Fatal("recent entry evicted")
	}
	if _, ok := c.get("5", 0); ok {
		t.Fatal("old entry kept")
	}
	big := strings.Repeat("a", fetchCacheBytes/2+1)
	c.put(fetchEntry{docID: "big1", content: big})
	c.put(fetchEntry{docID: "big2", content: big})
	total := 0
	for _, e := range c.entries {
		total += len(e.content)
	}
	if total > fetchCacheBytes {
		t.Fatalf("cache holds %d bytes, cap %d", total, fetchCacheBytes)
	}
	c.put(fetchEntry{docID: "huge", content: strings.Repeat("a", fetchCacheBytes+1)})
	if _, ok := c.get("huge", 0); ok {
		t.Fatal("document over the byte cap was cached")
	}
	// Re-putting a document replaces it instead of duplicating it.
	c.put(fetchEntry{docID: "big2", content: "y", seq: 2})
	n := 0
	for _, e := range c.entries {
		if e.docID == "big2" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("big2 appears %d times", n)
	}
}

// BenchmarkFetchSequentialPages reads a 4 MB document page by page; with the
// cache and byte-offset resume, the whole read costs about one pass over it.
func BenchmarkFetchSequentialPages(b *testing.B) {
	body := strings.Repeat("폐쇄망 문서 본문 줄입니다. ", 200_000)
	st := storage.NewInMemoryStore([]domain.Document{{ID: "big", SourceURI: "file:///big.txt", AclScope: domain.PublicScope(), Body: body}})
	svc := NewService(index.NewInMemory("gen-bench", analyzer.NewBuiltinEngine()), st)
	pub := domain.AnonymousPublic()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		start := 0
		for {
			got, err := svc.Fetch(pub, domain.FetchRequest{URL: "big", StartIndex: start})
			if err != nil {
				b.Fatal(err)
			}
			if got.NextStartIndex == nil {
				break
			}
			start = *got.NextStartIndex
		}
	}
}
