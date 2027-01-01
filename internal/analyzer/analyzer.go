package analyzer

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Profile selects the active Korean morphological analyzer profile.
type Profile string

const (
	ProfileBuiltin     Profile = "builtin"
	ProfileLindera     Profile = "lindera"
	ProfileNoriMixed   Profile = "nori-mixed"
	ProfileNoriDiscard Profile = "nori-discard"
)

// BuiltinAnalyzerVersion is bumped when default tokenization rules change incompatibly.
const BuiltinAnalyzerVersion uint64 = 2

// ParseProfile validates and normalizes an analyzer profile name.
func ParseProfile(raw string) (Profile, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "builtin":
		return ProfileBuiltin, nil
	case "lindera":
		return ProfileLindera, nil
	case "nori-mixed":
		return ProfileNoriMixed, nil
	case "nori-discard":
		return ProfileNoriDiscard, nil
	default:
		return "", fmt.Errorf("unsupported analyzer profile %q", raw)
	}
}

// AnalyzeOptions controls which additional tokens text analysis emits.
type AnalyzeOptions struct {
	SplitIdentifiers bool
	CharNgrams       bool
}

// DefaultAnalyzeOptions returns the standard indexing/search options.
func DefaultAnalyzeOptions() AnalyzeOptions {
	return AnalyzeOptions{
		SplitIdentifiers: true,
		CharNgrams:       true,
	}
}

// AnalyzedTokens holds tokens in input order (duplicates retained).
type AnalyzedTokens struct {
	Terms      []string
	CharNgrams []string
}

// Engine executes text analysis with optional kodic dictionary and synonyms.
type Engine struct {
	profile  Profile
	version  uint64
	kodic    *KodicDictionary
	synonyms *SynonymTable
}

// NewBuiltinEngine creates the default built-in analyzer engine.
func NewBuiltinEngine() *Engine {
	return &Engine{
		profile:  ProfileBuiltin,
		version:  BuiltinAnalyzerVersion,
		synonyms: NewBuiltinSynonymTable(),
	}
}

// NewEngine creates an Engine configured with profile, optional kodic dictionary, and synonyms.
func NewEngine(profile Profile, kodic *KodicDictionary, synonyms *SynonymTable) (*Engine, error) {
	if profile != ProfileBuiltin && kodic == nil {
		return nil, fmt.Errorf("analyzer profile %q requires a compiled ko-dic.bin dictionary", profile)
	}
	if synonyms == nil {
		synonyms = NewBuiltinSynonymTable()
	}
	ver := BuiltinAnalyzerVersion
	if profile != ProfileBuiltin {
		ver = 120
		switch profile {
		case ProfileLindera:
			ver += 1
		case ProfileNoriMixed:
			ver += 2
		case ProfileNoriDiscard:
			ver += 3
		}
		// Another dictionary splits words differently, so the index must be
		// built again.
		ver += uint64(kodic.checksum) << 8
	}
	return &Engine{
		profile:  profile,
		version:  ver,
		kodic:    kodic,
		synonyms: synonyms,
	}, nil
}

// Profile returns the active analyzer profile.
func (e *Engine) Profile() Profile {
	if e == nil {
		return ProfileBuiltin
	}
	return e.profile
}

// Version returns the active analyzer version.
func (e *Engine) Version() uint64 {
	if e == nil {
		return BuiltinAnalyzerVersion
	}
	return e.version
}

// Synonyms returns the active synonym table.
func (e *Engine) Synonyms() *SynonymTable {
	if e == nil || e.synonyms == nil {
		return NewBuiltinSynonymTable()
	}
	return e.synonyms
}

// AnalyzeText analyzes Unicode text with identifier splitting, Korean expansion, and optional n-grams.
func (e *Engine) AnalyzeText(text string, opts AnalyzeOptions) AnalyzedTokens {
	terms := []string{}
	e.ForEachTerm(text, opts.SplitIdentifiers, func(term string) {
		terms = append(terms, term)
	})
	var grams []string
	if opts.CharNgrams {
		grams = GenerateCharNgrams(text)
	}
	if grams == nil {
		grams = []string{}
	}
	return AnalyzedTokens{
		Terms:      terms,
		CharNgrams: grams,
	}
}

// ForEachTerm streams the terms AnalyzeText returns, in the same order, without
// building a term slice. Terms may share memory with text.
func (e *Engine) ForEachTerm(text string, splitIdentifiers bool, emit func(term string)) {
	forEachWordSpan(text, func(start, end int) {
		word := text[start:end]
		lower := toLowerFast(word)
		emit(lower)
		if !splitIdentifiers {
			return
		}
		forEachIdentifierComponent(word, func(comp string) {
			cl := toLowerFast(comp)
			if cl != "" && cl != lower {
				emit(cl)
			}
		})
		forEachKoreanExpansion(lower, func(exp string) {
			if exp != "" && exp != lower {
				emit(exp)
			}
		})
	})
	if e.UsesDictionary() {
		e.forEachDictionaryTerm(text, emit)
	}
}

// forEachDictionaryTerm streams the dictionary terms of the Korean in text.
// Other text has no use for the dictionary: its words are terms already.
func (e *Engine) forEachDictionaryTerm(text string, emit func(term string)) {
	for start := 0; start < len(text); {
		end := nextSentenceBreak(text, start)
		chunk := text[start:end]
		start = end
		if !strings.ContainsFunc(chunk, isHangulLetter) {
			continue
		}
		morphemes := e.kodic.segmentSentence(chunk, 0)
		korean := morphemes[:0]
		for _, m := range morphemes {
			// Keep a Latin word only if it is written together with Korean
			// (nginx에서): it is not a word of its own then.
			if !isAllASCII(m.Surface) || touchesHangul(chunk, m.Start, m.End) {
				korean = append(korean, m)
			}
		}
		for _, t := range kodicTerms(korean, e.profile) {
			emit(t)
		}
	}
}

func touchesHangul(s string, start, end int) bool {
	before, _ := utf8.DecodeLastRuneInString(s[:start])
	after, _ := utf8.DecodeRuneInString(s[end:])
	return isHangulLetter(before) || isHangulLetter(after)
}

// toLowerFast returns strings.ToLower(s), skipping the call when s has no
// uppercase ASCII and no multi-byte runes (the common case for code tokens).
func toLowerFast(s string) string {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= utf8.RuneSelf || (c >= 'A' && c <= 'Z') {
			return strings.ToLower(s)
		}
	}
	return s
}

// NormalizeQueryTerms returns unique lowercase query terms in first-occurrence order.
func (e *Engine) NormalizeQueryTerms(query string) []string {
	analyzed := e.AnalyzeText(query, AnalyzeOptions{SplitIdentifiers: true, CharNgrams: false})
	seen := make(map[string]bool, len(analyzed.Terms))
	out := make([]string, 0, len(analyzed.Terms))
	for _, t := range analyzed.Terms {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// SectionCandidate is a lightweight section view for SelectMatchedSectionID.
type SectionCandidate struct {
	SectionID string
	Heading   string
	Body      string
}

// SelectMatchedSectionID picks the best-matching non-empty section for query,
// skipping empty-body preambles whenever at least one non-empty section exists.
func SelectMatchedSectionID(eng *Engine, query string, sections []SectionCandidate) (string, bool) {
	if len(sections) == 0 {
		return "", false
	}
	if eng == nil {
		eng = NewBuiltinEngine()
	}
	nonEmpty := make([]SectionCandidate, 0, len(sections))
	for _, s := range sections {
		if strings.TrimSpace(s.Body) != "" {
			nonEmpty = append(nonEmpty, s)
		}
	}
	if len(nonEmpty) == 0 {
		return sections[0].SectionID, true
	}

	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return nonEmpty[0].SectionID, true
	}

	qLower := strings.ToLower(trimmed)
	qRunes := utf8.RuneCountInString(qLower)
	analyzed := eng.AnalyzeText(trimmed, DefaultAnalyzeOptions())
	queryTerms := uniqueStrings(analyzed.Terms)
	// The terms of the dictionary are found as they are in the text, so the
	// sections need no analysis, which is slow with a dictionary.
	dictionary := eng.UsesDictionary()
	if dictionary {
		queryTerms = eng.MatchTerms(trimmed)
	}

	scores := make([]float32, len(nonEmpty))
	for idx, cand := range nonEmpty {
		hLower := strings.ToLower(cand.Heading)
		bLower := strings.ToLower(cand.Body)
		var hSet map[string]bool
		var bSet map[string]bool

		var score float32
		if hLower == qLower || strings.EqualFold(cand.SectionID, qLower) {
			score += 20.0
		}
		if qRunes >= 2 && strings.Contains(hLower, qLower) {
			score += 10.0
		}
		if qRunes >= 2 && strings.Contains(bLower, qLower) {
			score += 5.0
		}

		for _, term := range queryTerms {
			isCode := strings.Contains(term, "::") ||
				strings.Contains(term, "_") ||
				strings.Contains(term, "-") ||
				containsASCIIDigit(term)

			hMatch := strings.Contains(hLower, term)
			if !hMatch && !dictionary && !isAllASCII(term) {
				if hSet == nil {
					hSet = toSet(eng.AnalyzeText(cand.Heading, AnalyzeOptions{SplitIdentifiers: true}).Terms)
				}
				hMatch = hSet[term]
			}
			if hMatch {
				if isCode {
					score += 6.0
				} else {
					score += 4.0
				}
			}

			bMatch := strings.Contains(bLower, term)
			if !bMatch && !dictionary && !isAllASCII(term) {
				if bSet == nil {
					bSet = toSet(eng.AnalyzeText(cand.Body, AnalyzeOptions{SplitIdentifiers: true}).Terms)
				}
				bMatch = bSet[term]
			}
			if bMatch {
				if isCode {
					score += 3.0
				} else {
					score += 2.0
				}
				extra := strings.Count(bLower, term) - 1
				if extra > 4 {
					extra = 4
				}
				if extra > 0 {
					score += 0.25 * float32(extra)
				}
			}
		}
		scores[idx] = score
	}

	allZero := true
	for _, s := range scores {
		if s != 0 {
			allZero = false
			break
		}
	}
	if allZero && len(analyzed.CharNgrams) > 0 {
		grams := uniqueStrings(analyzed.CharNgrams)
		for idx, cand := range nonEmpty {
			hLower := strings.ToLower(cand.Heading)
			bLower := strings.ToLower(cand.Body)
			var gs float32
			for _, g := range grams {
				if strings.Contains(hLower, g) {
					gs += 1.0
				}
				if strings.Contains(bLower, g) {
					gs += 0.5
				}
			}
			scores[idx] = gs
		}
	}

	bestIdx := 0
	var bestScore float32
	for idx, s := range scores {
		if s > bestScore {
			bestScore = s
			bestIdx = idx
		}
	}
	return nonEmpty[bestIdx].SectionID, true
}

func uniqueStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func toSet(in []string) map[string]bool {
	m := make(map[string]bool, len(in))
	for _, s := range in {
		m[s] = true
	}
	return m
}

func containsASCIIDigit(s string) bool {
	for i := range len(s) {
		if s[i] >= '0' && s[i] <= '9' {
			return true
		}
	}
	return false
}

func isAllASCII(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII {
			return false
		}
	}
	return true
}
