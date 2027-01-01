package analyzer

import (
	_ "embed"
	"slices"
	"strings"
	"unicode/utf8"
)

//go:embed glossary.txt
var glossaryText string

// glossary maps a Korean technical word to the English forms manuals use. The
// key of a verb is its stem followed by "~".
var glossary, glossaryMaxRunes = parseGlossary(glossaryText)

func parseGlossary(text string) (map[string][]string, int) {
	out := make(map[string][]string)
	longest := 0
	for line := range strings.Lines(text) {
		ko, en, ok := strings.Cut(strings.TrimSpace(line), " = ")
		if !ok || strings.HasPrefix(ko, "#") {
			continue
		}
		out[ko] = strings.Fields(en)
		longest = max(longest, utf8.RuneCountInString(ko))
	}
	return out, longest
}

// QueryPart is a piece of a query word. A document has it when it contains Text
// or one of the English forms.
type QueryPart struct {
	Text    string
	English []string
}

// QueryWord is a word of a query. Parts is empty for a word that is searched as
// it is; otherwise a document has the word when it contains Word or all Parts.
type QueryWord struct {
	Word  string
	Parts []QueryPart
	// Optional words add to the score of a document but do not have to occur:
	// verbs, and nouns such as 방법 that only phrase a question.
	Optional bool
}

// UsesDictionary reports whether Korean text is analyzed with a dictionary.
func (e *Engine) UsesDictionary() bool {
	return e != nil && e.kodic != nil && e.profile != ProfileBuiltin
}

// QueryWords prepares the words of a query for the search. Without a dictionary
// every word is searched as it is. At least one word is not optional.
func (e *Engine) QueryWords(words []string) []QueryWord {
	out := make([]QueryWord, 0, len(words))
	required := false
	for _, w := range words {
		if !e.UsesDictionary() || !strings.ContainsFunc(w, isHangulLetter) {
			out = append(out, QueryWord{Word: w})
			required = true
			continue
		}
		q := e.koreanQueryWord(w)
		if len(q.Parts) == 0 {
			continue // only particles, endings or question words
		}
		out = append(out, q)
		required = required || !q.Optional
	}
	if len(out) == 0 {
		for _, w := range words {
			out = append(out, QueryWord{Word: w})
		}
	} else if !required {
		for i := range out {
			out[i].Optional = false
		}
	}
	return out
}

func (e *Engine) koreanQueryWord(word string) QueryWord {
	lower := strings.ToLower(word)
	q := QueryWord{Word: word, Optional: phrasesQuestion(lower)}
	if terms, ok := glossaryTerms(lower); ok {
		for _, t := range terms {
			q.Parts = append(q.Parts, QueryPart{Text: t, English: glossary[t]})
		}
		return q
	}
	var nouns, verbs, other []string
	for _, m := range e.kodic.Segment(lower) {
		pos, _, _ := strings.Cut(m.POS, "+")
		switch pos {
		case "MAG", "MM", "IC", "XPN", "XSN":
			// Inside a longer word this is often a piece of a word that the
			// dictionary does not have (고루+틴).
			other = append(other, m.Surface)
		case "NNG", "NNP", "NR", "XR", "SL", "SN", "SH", "UNKNOWN":
			if m.Kind == "Compound" && e.profile != ProfileLindera {
				// The index has the parts of a compound in every document
				// that has the compound.
				nouns = append(nouns, exprWords(m.Expr)...)
			} else if hasAlphaNumRune(m.Surface) {
				nouns = append(nouns, m.Surface)
			}
		case "VV", "VA":
			if lemma := exprWords(m.Expr); m.Kind == "Inflect" && len(lemma) > 0 && e.profile != ProfileLindera {
				verbs = append(verbs, lemma[0])
			} else {
				verbs = append(verbs, m.Surface)
			}
		}
	}
	if len(nouns) == 1 && utf8.RuneCountInString(nouns[0]) == 1 {
		nouns = append(other, nouns...)
	}
	content := nouns
	if len(nouns) == 0 {
		content, q.Optional = verbs, true
	}
	allPhrasing := true
	for _, t := range content {
		allPhrasing = allPhrasing && phrasesQuestion(t)
		key := t
		if len(nouns) == 0 {
			key += "~"
		}
		q.Parts = append(q.Parts, QueryPart{Text: t, English: glossary[key]})
	}
	q.Optional = q.Optional || allPhrasing
	return q
}

// phrasesQuestion reports whether a word only phrases a question. 법 is not in
// the list for question cleanup, where it may also mean "law".
func phrasesQuestion(word string) bool {
	return word == "법" || questionStopwords[word]
}

// exprWords returns the words of a dictionary expression such as
// "검색/NNG/*+엔진/NNG/*".
func exprWords(expr string) []string {
	if expr == "" || expr == "*" {
		return nil
	}
	var out []string
	for part := range strings.SplitSeq(expr, "+") {
		if w, _, _ := strings.Cut(part, "/"); hasAlphaNumRune(w) {
			out = append(out, w)
		}
	}
	return out
}

// glossaryTerms splits a word that consists of glossary words and an optional
// particle or verb ending: 커넥션풀을 is 커넥션풀, 파일경로에서 is 파일 and 경로.
func glossaryTerms(word string) ([]string, bool) {
	runes := []rune(word)
	var out []string
	for at := 0; at < len(runes); {
		if at > 0 && isWordEnding(string(runes[at:])) {
			break
		}
		n := min(len(runes)-at, glossaryMaxRunes)
		for ; n > 0; n-- {
			if _, ok := glossary[string(runes[at:at+n])]; ok {
				break
			}
		}
		// A single syllable is too ambiguous inside a longer word.
		if n == 0 || n == 1 && (at > 0 || len(runes) > 1 && !isWordEnding(string(runes[1:]))) {
			return nil, false
		}
		out = append(out, string(runes[at:at+n]))
		at += n
	}
	return out, len(out) > 0
}

// moreParticles are particles that question cleanup does not need to know.
var moreParticles = []string{"끼리", "마다", "조차", "밖에", "대로", "라도", "이라도", "만을", "만의", "별", "별로", "용", "상", "간", "시"}

// isWordEnding reports whether s can follow a noun as a particle, or as the
// ending of a verb made from it (설정하려면, 취소되는).
func isWordEnding(s string) bool {
	s = strings.TrimPrefix(s, "들")
	return s == "" || slices.Contains(questionParticles, s) || slices.Contains(moreParticles, s) ||
		questionVerbNoun.MatchString("명사"+s)
}

// MatchTerms returns the terms that show why a document was found: those of
// NormalizeQueryTerms, then the parts of Korean words and their English forms.
func (e *Engine) MatchTerms(query string) []string {
	out := e.NormalizeQueryTerms(query)
	if !e.UsesDictionary() {
		return out
	}
	var english []string
	add := func(list []string, t string) []string {
		if slices.Contains(out, t) || slices.Contains(english, t) {
			return list
		}
		return append(list, t)
	}
	for _, q := range e.QueryWords(Words(query)) {
		for _, p := range q.Parts {
			out = add(out, p.Text)
			for _, en := range p.English {
				english = add(english, en)
			}
		}
	}
	return append(out, english...)
}
