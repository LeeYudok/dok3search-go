package analyzer

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// termKind orders query terms by how much they must be kept when a search is relaxed.
type termKind int

const (
	termKorean termKind = iota // a Korean noun left after cleanup
	termWord                   // a plain English word
	termExact                  // a quoted phrase, operator, identifier, option or code
)

type questionTerm struct {
	text string
	kind termKind
}

// maxQuestionQueries caps the extra searches one question may cause.
const maxQuestionQueries = 5

// Particles and copula endings, longest first.
var questionParticles = []string{
	"이라는", "에서는", "에서도", "으로는", "으로도", "에게는", "인가요", "인지",
	"라는", "이란", "에서", "에게", "으로", "부터", "까지", "처럼", "보다", "에는", "에도", "이나", "이면",
	"은", "는", "이", "가", "을", "를", "에", "로", "와", "과", "의", "도", "만", "란", "나",
}

// Question words, helper nouns and common verbs that carry no search meaning.
var questionStopwords = toSet([]string{
	"무엇", "뭐", "뭔가", "뭘", "뭐야", "무슨", "어떤", "어떻게", "어떠", "왜", "언제", "어디", "어느", "얼마", "몇", "누가",
	"방법", "이유", "원인", "뜻", "의미", "경우", "때", "것", "거", "거야", "건가", "수", "개", "값", "역할", "차이", "예제", "예시",
	"설명", "궁금", "가능", "필요", "사용", "발생", "처리", "해야", "하나", "하면", "하는", "하려면", "되면", "되는",
	"그리고", "그러면", "또는", "대해", "관해", "대한", "관한", "위해", "함께", "모두", "실제", "다른", "같은", "좀", "혹시",
	"쓰면", "쓰는", "쓸", "써야", "쓰려면", "만드는", "만들려면", "끄는", "켜는", "주면", "나는", "나면", "있는", "없는", "있나", "있",
	"알려", "알려줘", "찾아줘", "보여줘",
})

var (
	// "설정하려면", "취소되나요" -> "설정", "취소"
	questionVerbNoun = regexp.MustCompile(`^(\p{Hangul}{2,}?)(?:하|되|해|돼|한|할|함|된|될|됨|했|됐|합니|됩니)\p{Hangul}*$`)
	questionEnding   = regexp.MustCompile(`(?:나요|까요|가요|습니까|니까|세요|네요|지요|려면|는데|ㄴ데|거야|줘|줘요|습니다)$`)
	identifierShape  = regexp.MustCompile(`[0-9_]|^-|\pL[.:/-]\pL|\p{Ll}\p{Lu}|^\p{Lu}{2,}`)
)

func isHangulLetter(r rune) bool { return unicode.Is(unicode.Hangul, r) }

// QuestionQueries turns a Korean question into search queries, from the most
// specific to the broadest. Quoted phrases, operators, identifiers, options and
// codes are in every query unless nothing else is left. It returns nil when
// text has no Korean or already consists of search terms only.
func QuestionQueries(text string) []string {
	if !strings.ContainsFunc(text, isHangulLetter) {
		return nil
	}
	terms := questionTerms(text)
	if len(terms) == 0 {
		return nil
	}
	join := func(min termKind) (string, int) {
		var parts []string
		for _, t := range terms {
			if t.kind >= min {
				parts = append(parts, t.text)
			}
		}
		return strings.Join(parts, " "), len(parts)
	}

	var out []string
	add := func(q string) {
		if q != "" && !slices.Contains(out, q) && len(out) < maxQuestionQueries {
			out = append(out, q)
		}
	}
	last := termKorean
	for _, min := range []termKind{termKorean, termWord, termExact} {
		if q, n := join(min); n > 0 {
			add(q)
			last = min
		}
	}
	// Without identifiers, drop plain terms from the end one at a time.
	if last != termExact {
		var rest []string
		for _, t := range terms {
			if t.kind == last {
				rest = append(rest, t.text)
			}
		}
		for n := len(rest) - 1; n > 0; n-- {
			add(strings.Join(rest[:n], " "))
		}
	}
	if len(out) == 1 && out[0] == strings.Join(strings.Fields(text), " ") {
		return nil
	}
	return out
}

func questionTerms(text string) []questionTerm {
	var terms []questionTerm
	add := func(s string, kind termKind) {
		if s != "" && !slices.ContainsFunc(terms, func(t questionTerm) bool { return strings.EqualFold(t.text, s) }) {
			terms = append(terms, questionTerm{s, kind})
		}
	}
	for text != "" {
		plain, rest, quoted := strings.Cut(text, `"`)
		phrase, after, closed := strings.Cut(rest, `"`)
		if quoted && !closed {
			plain, after = plain+" "+rest, ""
		}
		for _, field := range strings.Fields(plain) {
			addQuestionField(field, add)
		}
		if closed && strings.TrimSpace(phrase) != "" {
			add(`"`+strings.TrimSpace(phrase)+`"`, termExact)
		}
		text = after
	}
	return terms
}

func addQuestionField(field string, add func(string, termKind)) {
	for _, op := range []string{"path:", "ext:", "sym:", "symbol:"} {
		if len(field) > len(op) && strings.EqualFold(field[:len(op)], op) {
			add(field, termExact)
			return
		}
	}
	afterLatin := false
	for field != "" {
		first, _ := utf8.DecodeRuneInString(field)
		korean := isHangulLetter(first)
		end := strings.IndexFunc(field, func(r rune) bool { return isHangulLetter(r) != korean })
		if end < 0 {
			end = len(field)
		}
		run := field[:end]
		field = field[end:]
		if korean {
			if !afterLatin || !slices.Contains(questionParticles, run) {
				add(koreanQuestionNoun(run), termKorean)
			}
			afterLatin = false
			continue
		}
		run = strings.TrimFunc(run, func(r rune) bool {
			return r != '-' && r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
		})
		if !strings.ContainsFunc(run, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
			afterLatin = false
			continue
		}
		afterLatin = true
		if identifierShape.MatchString(run) {
			add(run, termExact)
		} else {
			add(run, termWord)
		}
	}
}

// koreanQuestionNoun strips particles and verb endings, or returns "" for a
// word that only phrases the question.
func koreanQuestionNoun(word string) string {
	if questionStopwords[word] {
		return ""
	}
	if koreanLexicon[word] || isKnownStem(word) {
		return word
	}
	if m := questionVerbNoun.FindStringSubmatch(word); m != nil {
		word = m[1]
	} else if questionEnding.MatchString(word) {
		return ""
	} else {
		for _, p := range questionParticles {
			stem, ok := strings.CutSuffix(word, p)
			if ok && (utf8.RuneCountInString(stem) >= 2 || questionStopwords[stem]) {
				word = stem
				break
			}
		}
	}
	if questionStopwords[word] || utf8.RuneCountInString(word) < 2 {
		return ""
	}
	return word
}
