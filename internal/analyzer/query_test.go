package analyzer

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const noFeatures = ",*,*,*,*,*,*,*"

func queryTestDictionary() *KodicDictionary {
	entry := func(surface, tag string, cost int16) KodicBuildEntry {
		return KodicBuildEntry{Surface: surface, LeftID: 1, RightID: 1, Cost: cost, Features: tag + noFeatures}
	}
	d := BuildSimpleKodicDictionary("test",
		[]KodicCategory{{Name: "DEFAULT", Group: true}, {Name: "SPACE", Group: true}, {Name: "HANGUL", Group: true}},
		[]KodicCharRange{{Lo: 0x20, Hi: 0x20, Categories: []uint16{1}}, {Lo: 0xAC00, Hi: 0xD7A3, Categories: []uint16{2}}},
		2, 2, make([]int16, 4), []uint16{0, 1, 2},
		KodicLexicon{
			LeftID: []uint16{1, 1, 1}, RightID: []uint16{1, 1, 1}, Cost: []int16{9000, 9000, 9000},
			Features: []string{"SL" + noFeatures, "SP" + noFeatures, "NNG" + noFeatures},
		},
		[]KodicBuildEntry{
			entry("우주", "NNG", 1000), entry("방법", "NNG", 1000), entry("늘리", "VV", 1000),
			entry("는", "ETM", 1000), entry("에서", "JKB", 1000),
			// 이 is a particle or a noun (tooth).
			entry("이", "JKS", 900), entry("이", "NNG", 1000),
		})
	d.Penalties = []KodicPenaltyRule{{Cost: 3000, Tags: []string{"JKS"}}}
	d.initDerived()
	return d
}

func TestGlossaryFile(t *testing.T) {
	seen := make(map[string]bool)
	for line := range strings.Lines(glossaryText) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		ko, en, ok := strings.Cut(line, " = ")
		if !ok || len(strings.Fields(en)) == 0 {
			t.Errorf("no English form: %q", line)
		}
		if seen[ko] {
			t.Errorf("%q occurs twice", ko)
		}
		seen[ko] = true
		if !isAllASCII(en) || strings.ToLower(en) != en {
			t.Errorf("English forms must be lower case ASCII: %q", line)
		}
	}
	if len(seen) != len(glossary) {
		t.Errorf("parsed %d of %d entries", len(glossary), len(seen))
	}
}

func TestGlossaryTerms(t *testing.T) {
	for word, want := range map[string][]string{
		"커넥션풀을":  {"커넥션풀"},
		"파일경로에서": {"파일", "경로"},
		"서버들의":   {"서버"},
		"설정하려면":  {"설정"},
		"서버리스":   nil,
		"표준화":    nil,
	} {
		got, ok := glossaryTerms(word)
		if ok != (want != nil) || ok && !slices.Equal(got, want) {
			t.Errorf("%s: got %v %v, want %v", word, got, ok, want)
		}
	}
}

func TestQueryWords(t *testing.T) {
	plain := NewBuiltinEngine().QueryWords([]string{"우주에서", "방법"})
	if len(plain) != 2 || plain[0].Word != "우주에서" || len(plain[0].Parts) != 0 || plain[1].Optional {
		t.Errorf("without a dictionary: %+v", plain)
	}
	eng, err := NewEngine(ProfileNoriDiscard, queryTestDictionary(), nil)
	if err != nil {
		t.Fatal(err)
	}
	type word struct {
		part     string
		optional bool
	}
	for _, tc := range []struct {
		query string
		want  []word
	}{
		{"우주에서 늘리는 방법", []word{{"우주", false}, {"늘리", true}, {"방법", true}}},
		{"늘리는 방법", []word{{"늘리", false}, {"방법", false}}},
		{"timeout 늘리는", []word{{"", false}, {"늘리", true}}},
	} {
		var got []word
		for _, w := range eng.QueryWords(Words(tc.query)) {
			part := ""
			if len(w.Parts) > 0 {
				part = w.Parts[0].Text
			}
			got = append(got, word{part, w.Optional})
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.query, got, tc.want)
		}
	}
	if terms := eng.MatchTerms("늘리는"); !slices.Contains(terms, "increase") {
		t.Errorf("no English form of the verb in %v", terms)
	}
}

// A particle cannot follow a space.
func TestLeftSpacePenalty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "d.bin")
	if err := SaveKodicDictionary(queryTestDictionary(), path); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadKodicDictionary(path)
	if err != nil {
		t.Fatal(err)
	}
	user := MergeUserEntries(loaded, []KodicBuildEntry{{Surface: "은하", LeftID: 1, RightID: 1, Cost: 100, Features: "NNP" + noFeatures}})
	for name, d := range map[string]*KodicDictionary{"loaded": loaded, "with user words": user} {
		for text, want := range map[string]string{"우주이": "JKS", "우주 이": "NNG"} {
			ms := d.Segment(text)
			if last := ms[len(ms)-1]; last.Surface != "이" || last.POS != want {
				t.Errorf("%s: %q ends with %+v, want %s", name, text, last, want)
			}
		}
	}
}

func TestParseSpacePenalties(t *testing.T) {
	dir := t.TempDir()
	if rules, err := parseSpacePenalties(dir); err != nil || rules != nil {
		t.Fatalf("source without dicrc: %v %v", rules, err)
	}
	for name, text := range map[string]string{
		"dicrc":      "; comment\nleft-space-penalty-factor = 100,3000,120,6000\n",
		"pos-id.def": "*,*,*,*,Inflect,EC,*,* 200\nEC,*,*,*,*,*,*,* 100\nEF,*,*,*,*,*,*,* 100\nJKS,*,*,*,*,*,*,* 120\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rules, err := parseSpacePenalties(dir)
	if err != nil || len(rules) != 2 || rules[0].Cost != 3000 || !slices.Equal(rules[0].Tags, []string{"EC", "EF"}) ||
		rules[1].Cost != 6000 || !slices.Equal(rules[1].Tags, []string{"JKS"}) {
		t.Errorf("got %+v %v", rules, err)
	}
}

// The feature text of the full dictionary is longer than the limit for the
// number of items.
func TestLongKodicString(t *testing.T) {
	d := queryTestDictionary()
	d.Words.Features[0] = "NNG," + strings.Repeat("x", kodicMaxCount)
	path := filepath.Join(t.TempDir(), "d.bin")
	if err := SaveKodicDictionary(d, path); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadKodicDictionary(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Words.Features[0] != d.Words.Features[0] {
		t.Error("the long string changed")
	}
}

// A line longer than the sentence limit is cut between characters, also when
// it has bytes that are not UTF-8.
func TestLongLines(t *testing.T) {
	eng, err := NewEngine(ProfileNoriDiscard, queryTestDictionary(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"hangul":  strings.Repeat("가", kodicMaxSentence),
		"shifted": "a" + strings.Repeat("가", kodicMaxSentence),
		"emoji":   "가" + strings.Repeat("😀", kodicMaxSentence),
		"broken":  strings.Repeat("가\xea\xb0", kodicMaxSentence/2),
		"bytes":   "가" + strings.Repeat("\x80", 2*kodicMaxSentence),
	} {
		eng.ForEachTerm(text+" 우주", true, func(string) {})
		covered := 0
		for start := 0; start < len(text); {
			end := nextSentenceBreak(text, start)
			if end <= start {
				t.Fatalf("%s: no progress at %d", name, start)
			}
			covered += end - start
			start = end
		}
		if covered != len(text) {
			t.Errorf("%s: covered %d of %d bytes", name, covered, len(text))
		}
	}
}

// Queries require Latin, Chinese and number words, so the index keeps them.
func TestDiscardKeepsWordsOfOtherScripts(t *testing.T) {
	d := queryTestDictionary()
	var ms []KodicMorpheme
	for _, tag := range []string{"SL", "SH", "SN", "SF", "SY", "SP", "JKO", "EC"} {
		ms = append(ms, KodicMorpheme{Surface: strings.ToLower(tag), POS: tag})
	}
	if got, want := kodicTerms(ms, ProfileNoriDiscard), []string{"sl", "sh", "sn"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	eng, err := NewEngine(ProfileNoriDiscard, d, nil)
	if err != nil {
		t.Fatal(err)
	}
	var terms []string
	eng.ForEachTerm("nginx에서", true, func(term string) { terms = append(terms, term) })
	if !slices.Contains(terms, "nginx") {
		t.Errorf("nginx is missing in %v", terms)
	}
}

// The version tells whether a stored index fits the dictionary.
func TestVersionDependsOnDictionary(t *testing.T) {
	version := func(d *KodicDictionary) uint64 {
		path := filepath.Join(t.TempDir(), "d.bin")
		if err := SaveKodicDictionary(d, path); err != nil {
			t.Fatal(err)
		}
		loaded, err := LoadKodicDictionary(path)
		if err != nil {
			t.Fatal(err)
		}
		eng, err := NewEngine(ProfileNoriDiscard, loaded, nil)
		if err != nil {
			t.Fatal(err)
		}
		withUser, err := NewEngine(ProfileNoriDiscard, MergeUserEntries(loaded, []KodicBuildEntry{{Surface: "새말", LeftID: 1, RightID: 1, Features: "NNG" + noFeatures}}), nil)
		if err != nil {
			t.Fatal(err)
		}
		if withUser.Version() == eng.Version() {
			t.Error("the user words do not change the version")
		}
		return eng.Version()
	}
	d := queryTestDictionary()
	a := version(d)
	if b := version(d); a != b {
		t.Errorf("the same dictionary gives %d and %d", a, b)
	}
	d.Words.Cost[0]++
	if version(d) == a {
		t.Error("another dictionary has the same version")
	}
}
