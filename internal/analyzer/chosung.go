package analyzer

import (
	"slices"
	"strings"
	"unicode"
)

var chosungTable = [19]rune{
	'ㄱ', 'ㄲ', 'ㄴ', 'ㄷ', 'ㄸ', 'ㄹ', 'ㅁ', 'ㅂ', 'ㅃ', 'ㅅ', 'ㅆ', 'ㅇ', 'ㅈ', 'ㅉ', 'ㅊ', 'ㅋ',
	'ㅌ', 'ㅍ', 'ㅎ',
}

const (
	hangulStart = 0xAC00
	hangulEnd   = 0xD7A3
)

func isChosungJamo(r rune) bool {
	return slices.Contains(chosungTable[:], r)
}

// ExtractChosung extracts Hangul initial consonants while preserving ASCII alphanumerics and spaces.
func ExtractChosung(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	prevSpace := true
	for _, r := range text {
		if r >= hangulStart && r <= hangulEnd {
			idx := int(r-hangulStart) / (21 * 28)
			if idx >= 0 && idx < len(chosungTable) {
				b.WriteRune(chosungTable[idx])
				prevSpace = false
			}
		} else if isChosungJamo(r) || (r <= unicode.MaxASCII && (isASCIIAlpha(r) || isASCIIDigit(r))) {
			b.WriteRune(unicode.ToLower(r))
			prevSpace = false
		} else if !prevSpace {
			b.WriteByte(' ')
			prevSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

// IsChosungQuery returns true when query has >= 2 non-whitespace runes and all are Hangul chosung jamo.
func IsChosungQuery(query string) bool {
	count := 0
	for _, r := range query {
		if unicode.IsSpace(r) {
			continue
		}
		if !isChosungJamo(r) {
			return false
		}
		count++
	}
	return count >= 2
}
