package analyzer

import (
	"unicode"
	"unicode/utf8"
)

// WordSpan represents a word token and its UTF-8 byte offsets in the input text.
type WordSpan struct {
	Start int
	End   int
	Word  string
}

// WordSpans yields analyzer words and their original UTF-8 byte ranges.
// Namespace separators (::) are token boundaries; underscores and code separators
// inside forms such as ORA-00904, HTTP/2 and v1.2 are retained in whole terms.
func WordSpans(text string) []WordSpan {
	var out []WordSpan
	forEachWordSpan(text, func(start, end int) {
		out = append(out, WordSpan{Start: start, End: end, Word: text[start:end]})
	})
	return out
}

// forEachWordSpan calls fn with the UTF-8 byte range of every analyzer word
// without materializing a span slice.
func forEachWordSpan(text string, fn func(start, end int)) {
	n := len(text)
	i := 0
	for i < n {
		var r rune
		var size int
		if c := text[i]; c < utf8.RuneSelf {
			r, size = rune(c), 1
		} else {
			r, size = utf8.DecodeRuneInString(text[i:])
		}
		if !isAlphaNum(r) {
			i += size
			continue
		}
		start := i
		end := i + size
		prev := r
		i += size

		for i < n {
			var ch rune
			var csize int
			if c := text[i]; c < utf8.RuneSelf {
				ch, csize = rune(c), 1
			} else {
				ch, csize = utf8.DecodeRuneInString(text[i:])
			}
			if ch == '_' {
				prev = ch
				i += csize
				continue
			}
			if !isAlphaNum(ch) {
				nextStart := i + csize
				if nextStart >= n {
					break
				}
				nextRune, _ := utf8.DecodeRuneInString(text[nextStart:])
				if !joinsWord(ch, prev, nextRune) {
					break
				}
			}
			end = i + csize
			prev = ch
			i += csize
		}
		fn(start, end)
	}
}

// Words returns the word strings extracted by WordSpans.
func Words(text string) []string {
	var out []string
	forEachWordSpan(text, func(start, end int) {
		out = append(out, text[start:end])
	})
	if out == nil {
		out = []string{}
	}
	return out
}

func isAlphaNum(r rune) bool {
	if r < utf8.RuneSelf {
		return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
	}
	return unicode.IsLetter(r) || unicode.IsNumber(r)
}

func isASCIIAlpha(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}

func isASCIIDigit(r rune) bool {
	return r >= '0' && r <= '9'
}

func joinsWord(sep, prev, next rune) bool {
	switch sep {
	case '-', '/':
		return isASCIIAlpha(prev) && isASCIIDigit(next)
	case '.':
		return isASCIIDigit(prev) && isASCIIDigit(next)
	default:
		return false
	}
}

// IdentifierComponents splits a compound word on non-alphanumerics and camelCase/PascalCase boundaries.
func IdentifierComponents(word string) []string {
	var out []string
	forEachIdentifierComponent(word, func(part string) {
		out = append(out, part)
	})
	return out
}

// forEachIdentifierComponent calls fn for every component IdentifierComponents returns, in order.
func forEachIdentifierComponent(word string, fn func(part string)) {
	n := len(word)
	segStart := -1
	for i := 0; i <= n; {
		if i == n {
			if segStart >= 0 {
				appendCaseSegments(fn, word, word[segStart:i])
			}
			break
		}
		r, size := utf8.DecodeRuneInString(word[i:])
		if !isAlphaNum(r) {
			if segStart >= 0 {
				appendCaseSegments(fn, word, word[segStart:i])
				segStart = -1
			}
		} else if segStart < 0 {
			segStart = i
		}
		i += size
	}
}

func appendCaseSegments(fn func(part string), whole, segment string) {
	if segment == "" {
		return
	}
	start := 0
	prev, size := utf8.DecodeRuneInString(segment)
	for i := size; i < len(segment); {
		ch, csize := utf8.DecodeRuneInString(segment[i:])
		split := false
		if unicode.IsUpper(ch) {
			if unicode.IsLower(prev) || unicode.IsNumber(prev) {
				split = true
			} else if unicode.IsUpper(prev) && i+csize < len(segment) {
				nextRune, _ := utf8.DecodeRuneInString(segment[i+csize:])
				if unicode.IsLower(nextRune) {
					split = true
				}
			}
		}
		if split {
			part := segment[start:i]
			if part != "" && part != whole {
				fn(part)
			}
			start = i
		}
		prev = ch
		i += csize
	}
	if start < len(segment) {
		tail := segment[start:]
		if tail != "" && tail != whole {
			fn(tail)
		}
	}
}
