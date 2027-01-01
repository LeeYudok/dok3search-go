package index

import (
	"slices"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// dictionaryEngine has a dictionary of a few words, enough for the questions of
// these tests.
func dictionaryEngine(t *testing.T) *analyzer.Engine {
	t.Helper()
	one := func(tag string) string { return tag + ",*,*,*,*,*,*,*" }
	entry := func(surface, tag string) analyzer.KodicBuildEntry {
		return analyzer.KodicBuildEntry{Surface: surface, LeftID: 1, RightID: 1, Cost: 1000, Features: one(tag)}
	}
	dict := analyzer.BuildSimpleKodicDictionary("test",
		[]analyzer.KodicCategory{{Name: "DEFAULT", Group: true}, {Name: "SPACE", Group: true}, {Name: "HANGUL", Group: true}},
		[]analyzer.KodicCharRange{{Lo: 0x20, Hi: 0x20, Categories: []uint16{1}}, {Lo: 0xAC00, Hi: 0xD7A3, Categories: []uint16{2}}},
		2, 2, make([]int16, 4), []uint16{0, 1, 2},
		analyzer.KodicLexicon{
			LeftID: []uint16{1, 1, 1}, RightID: []uint16{1, 1, 1}, Cost: []int16{9000, 9000, 9000},
			Features: []string{one("SL"), one("SP"), one("NNG")},
		},
		[]analyzer.KodicBuildEntry{
			entry("세션", "NNG"), entry("만료", "NNG"), entry("우주선", "NNG"),
			entry("을", "JKO"), entry("를", "JKO"), entry("가", "JKS"),
			entry("늘리", "VV"), entry("려면", "EC"),
		})
	eng, err := analyzer.NewEngine(analyzer.ProfileNoriDiscard, dict, nil)
	if err != nil {
		t.Fatal(err)
	}
	return eng
}

func dictionarySearch(eng *analyzer.Engine, query string, fuzzy bool) []string {
	idx := NewInMemory("gen-dict", eng)
	for _, d := range [][3]string{
		{"en", "Reference", "The session ends after the expiration interval."},
		{"ko", "참고", "세션의 만료를 다룬다."},
		{"ko-verb", "세션을 늘리다", "세션 만료를 늘리는 방법."},
		{"one-word", "참고", "만료만 다룬다."},
		{"other", "Colors", "Nothing to see."},
	} {
		idx.UpsertDocument(makeTestDoc(d[0], d[1], d[2], "guide", domain.PublicScope(), d[0]+".md"))
	}
	idx.Commit(nil)
	got := []string{}
	for _, h := range idx.Search(domain.AnonymousPublic(), domain.SearchRequest{Query: query, Fuzzy: &fuzzy, Limit: 10}).Hits {
		got = append(got, h.DocumentID)
	}
	return got
}

func TestKoreanQueryFindsEnglishDocuments(t *testing.T) {
	got := dictionarySearch(dictionaryEngine(t), "세션 만료를", false)
	if len(got) != 3 || got[2] != "en" {
		t.Errorf("got %v, want the two Korean documents, then en", got)
	}
	if got := dictionarySearch(analyzer.NewBuiltinEngine(), "세션 만료를", false); slices.Contains(got, "en") {
		t.Errorf("found the English document without a dictionary: %v", got)
	}
}

// A verb helps the order but is not required.
func TestVerbsAreOptional(t *testing.T) {
	got := dictionarySearch(dictionaryEngine(t), "세션 만료를 늘리려면", false)
	if len(got) != 3 || got[0] != "ko-verb" || !slices.Contains(got, "ko") {
		t.Errorf("got %v, want ko-verb first and ko without the verb", got)
	}
}

func TestMostWordsWhenNoDocumentHasAll(t *testing.T) {
	eng := dictionaryEngine(t)
	got := dictionarySearch(eng, "우주선 세션 만료", true)
	slices.Sort(got)
	if want := []string{"en", "ko", "ko-verb"}; !slices.Equal(got, want) {
		t.Errorf("fuzzy: got %v, want %v", got, want)
	}
	if got := dictionarySearch(eng, "우주선 세션 만료", false); len(got) != 0 {
		t.Errorf("not fuzzy: got %v, want nothing", got)
	}
}

// The most words are counted among the documents that pass the filters.
func TestMostWordsWithinFilters(t *testing.T) {
	idx := NewInMemory("gen-filter", dictionaryEngine(t))
	for _, d := range [][4]string{
		{"all", "우주선 세션 만료", "guide", "src-all"},
		{"two", "세션 만료", "guide", "src-two"},
		{"one", "만료만 다룬다.", "policy", "src-one"},
	} {
		doc := makeTestDoc(d[0], "참고", d[1], d[2], domain.PublicScope(), d[0]+".md")
		doc.SourceID = d[3]
		idx.UpsertDocument(doc)
	}
	idx.Commit(nil)
	policy, one, two := "policy", "src-one", "src-two"
	for _, c := range []struct {
		query   string
		filters domain.SearchFilters
		want    string
	}{
		{"우주선 세션 만료", domain.SearchFilters{}, "all"},
		{"우주선 세션 만료", domain.SearchFilters{Category: &policy}, "one"},
		{"우주선 세션 만료", domain.SearchFilters{SourceID: &one}, "one"},
		{"우주선 세션 만료", domain.SearchFilters{SourceID: &two}, "two"},
		{"우주선 세션 만료 path:one", domain.SearchFilters{}, "one"},
	} {
		res := idx.Search(domain.AnonymousPublic(), domain.SearchRequest{Query: c.query, Filters: c.filters, Limit: 10})
		if len(res.Hits) == 0 || res.Hits[0].DocumentID != c.want {
			t.Errorf("%q %+v: got %d hits %+v, want %s first", c.query, c.filters, len(res.Hits), res.Hits, c.want)
		}
	}
}

func TestRepeatedWords(t *testing.T) {
	eng := dictionaryEngine(t)
	for _, fuzzy := range []bool{true, false} {
		got, want := dictionarySearch(eng, "세션 세션 만료", fuzzy), dictionarySearch(eng, "세션 만료", fuzzy)
		if len(want) == 0 || !slices.Equal(got, want) {
			t.Errorf("fuzzy %v: got %v, want %v", fuzzy, got, want)
		}
	}
}
