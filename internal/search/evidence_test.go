package search

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/index"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

func evidenceService(t *testing.T, bodies map[string]string, hidden string) *Service {
	t.Helper()
	ops, err := domain.TryInternalScope("ops")
	if err != nil {
		t.Fatal(err)
	}
	var docs []domain.Document
	for id, body := range bodies {
		scope := domain.PublicScope()
		if id == hidden {
			scope = ops
		}
		path := id + ".md"
		docs = append(docs, domain.Document{ID: id, SourceID: "s", Title: id, Category: "guide", SourceURI: "file:///" + path,
			SamplePath: &path, AclScope: scope, Body: body,
			Sections: []domain.DocumentSection{{SectionID: "opt", Heading: "option", LineStart: 3, LineEnd: 9, Body: body}}})
	}
	st := storage.NewInMemoryStore(docs)
	idx := index.NewInMemory("g", analyzer.NewBuiltinEngine())
	for _, d := range st.ListDocuments() {
		idx.UpsertDocument(d)
	}
	idx.Commit(nil)
	return NewService(idx, st)
}

func TestSearchEvidenceMergesSameTextAndHidesForbidden(t *testing.T) {
	text := "maxWidget defaults to 200. It is ignored when an executor is set.\n"
	svc := evidenceService(t, map[string]string{"a": text, "b": text, "c": "maxWidget defaults to 300.\n", "secret": text}, "secret")
	got, err := svc.SearchEvidence(domain.AnonymousPublic(), domain.SearchRequest{Query: "maxWidget"}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Evidence) != 2 {
		t.Fatalf("evidence = %+v", got.Evidence)
	}
	for _, e := range got.Evidence {
		if e.Path == "" || e.Heading != "option" || e.LineStart != 3 || e.LineEnd != 9 || e.SectionID != "opt" || e.NextCursor != nil {
			t.Errorf("citation lost: %+v", e)
		}
		if strings.Contains(e.Text, "200") && len(e.SameText) != 1 {
			t.Errorf("same text = %+v", e.SameText)
		}
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "secret") {
		t.Fatalf("hidden document leaked: %s", raw)
	}
	for _, bad := range []int{0, 199, 32001} {
		if _, err := svc.SearchEvidence(domain.AnonymousPublic(), domain.SearchRequest{Query: "maxWidget"}, bad); err == nil {
			t.Errorf("max_tokens %d accepted", bad)
		}
	}
}

func TestSearchEvidenceStaysWithinBudgetAndContinues(t *testing.T) {
	var b strings.Builder
	for i := range 60 {
		fmt.Fprintf(&b, "문단 %d 는 다른 설정을 설명한다. The value applies to every request.\n\n", i)
	}
	b.WriteString("maxWidget defaults to 200, except when an executor is attached.\n\n")
	for i := range 600 {
		fmt.Fprintf(&b, "Trailing paragraph %d.\n\n", i)
	}
	body := b.String()
	svc := evidenceService(t, map[string]string{"long": body}, "")
	for _, budget := range []int{300, 1000, 2000} {
		got, err := svc.SearchEvidence(domain.AnonymousPublic(), domain.SearchRequest{Query: "maxWidget"}, budget)
		if err != nil {
			t.Fatal(err)
		}
		if got.EstimatedTokens > budget || len(got.Evidence) != 1 {
			t.Fatalf("budget %d: %d tokens, %d items", budget, got.EstimatedTokens, len(got.Evidence))
		}
		e := got.Evidence[0]
		if !strings.Contains(e.Text, "except when an executor is attached.") {
			t.Errorf("budget %d: the exception was cut", budget)
		}
		if e.NextCursor == nil {
			t.Fatalf("budget %d: a cut section needs next_cursor", budget)
		}
		// The excerpt and kb_get_section use the same offsets.
		if want := string([]rune(body)[e.Cursor:*e.NextCursor]); strings.TrimSpace(want) != strings.TrimSpace(e.Text) {
			t.Errorf("budget %d: offsets do not match the text", budget)
		}
		rest, err := svc.GetSection(domain.AnonymousPublic(), domain.SectionReadRequest{DocumentID: "long", SectionID: "opt", Cursor: e.NextCursor, MaxChars: 100000})
		if err != nil || !strings.HasSuffix(body, rest.Text) || strings.Contains(rest.Text, "maxWidget") {
			t.Errorf("budget %d: continuation is wrong: %v", budget, err)
		}
	}
}

func TestExcerptKeepsTablesAndCodeWhole(t *testing.T) {
	table := "| name | default |\n|---|---|\n" + strings.Repeat("| widget | 1 |\n", 40)
	code := "```sql\n" + strings.Repeat("SELECT 1;\n", 40) + "```\n"
	body := "Intro.\n\n" + table + "\n" + code + "\nEnd.\n"
	for limit := 5; limit < 900; limit += 7 {
		for _, term := range []string{"widget", "select", "intro"} {
			text, from, to := excerpt(body, []string{term}, limit)
			if text == "" {
				continue
			}
			if jsonTokens(text) > limit+4 {
				t.Fatalf("limit %d: %d tokens", limit, jsonTokens(text))
			}
			if strings.Count(text, "```")%2 != 0 {
				t.Fatalf("limit %d: open code block:\n%s", limit, text)
			}
			if strings.Contains(text, "| widget") && !strings.Contains(text, "| name | default |\n|---|---|\n") {
				t.Fatalf("limit %d: table without header:\n%s", limit, text)
			}
			if from < 0 || to > utf8.RuneCountInString(body) || from >= to {
				t.Fatalf("limit %d: range %d..%d", limit, from, to)
			}
		}
	}
}

type noChanges struct{}

func (noChanges) Changes(domain.Principal, domain.SearchRequest, index.ScopeLookup) index.Changes {
	return index.Changes{Status: "ok"}
}

func TestSearchEvidenceRejectsLive(t *testing.T) {
	s := &Service{}
	s.SetLiveSearch(noChanges{})
	if _, err := s.SearchEvidence(domain.AnonymousPublic(), domain.SearchRequest{Query: "x", Live: true}, 1000); err == nil {
		t.Error("live evidence must be refused, not quoted from the old index")
	}
}

func TestEvidenceQuotesTheSectionWithTheTerms(t *testing.T) {
	st := storage.NewInMemoryStore(nil)
	idx := index.NewInMemory("g", nil)
	d := domain.Document{ID: "c", RevisionID: "1", Title: "Constraints", SourceURI: "file:///c.md", AclScope: domain.PublicScope(),
		Body: "constraints", Sections: []domain.DocumentSection{
			{SectionID: "a", Heading: "Not-Null Constraints", Body: "A column must not be null."},
			{SectionID: "b", Heading: "Unique Constraints", Body: "UNIQUE NULLS NOT DISTINCT (product_no)"},
		}}
	s := NewService(idx, st)
	first := "a"
	if _, err := st.ReplaceAllBatch([]domain.Document{d}, nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		terms []string
		want  string
	}{{[]string{"unique", "nulls", "not", "distinct"}, "b"}, {[]string{"constraints"}, "a"}, {[]string{"absent"}, "a"}} {
		ref, _, ok := s.matchedSection(domain.AnonymousPublic(), domain.SearchHit{DocumentID: "c", MatchedSectionID: &first}, tc.terms)
		if !ok || ref.SectionID != tc.want {
			t.Errorf("%v: section %q, want %q", tc.terms, ref.SectionID, tc.want)
		}
	}
}
