package analyzer

import (
	"unicode"
	"unicode/utf8"
)

// GenerateCharNgrams emits lowercase Unicode bigrams and trigrams within each alphanumeric run.
func GenerateCharNgrams(text string) []string {
	var grams []string
	ForEachCharNgram(text, 0, func(gram []byte) {
		grams = append(grams, string(gram))
	})
	return grams
}

// ForEachCharNgram streams the same grams as GenerateCharNgrams, in the same order,
// without allocating per gram. The gram slice passed to emit is only valid during
// the call. When limit > 0, scanning stops after limit grams, so a capped caller
// never pays for the rest of a long body. It returns the number of grams emitted.
func ForEachCharNgram(text string, limit int, emit func(gram []byte)) int {
	// Sliding window of the last three lowercase runes in the current run,
	// stored UTF-8 encoded so a gram is a contiguous byte slice.
	var buf [3 * utf8.UTFMax]byte
	var lens [3]int
	runLen := 0
	count := 0

	for i := 0; i < len(text); {
		var r rune
		var size int
		if c := text[i]; c < utf8.RuneSelf {
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			r, size = rune(c), 1
		} else {
			r, size = utf8.DecodeRuneInString(text[i:])
			r = unicode.ToLower(r)
		}
		i += size

		if !isAlphaNum(r) {
			runLen = 0
			continue
		}

		// Shift the window so it keeps at most the two previous runes plus r.
		if runLen >= 3 {
			drop := lens[0]
			copy(buf[:], buf[drop:lens[0]+lens[1]+lens[2]])
			lens[0], lens[1] = lens[1], lens[2]
			runLen = 2
		}
		used := 0
		for k := range runLen {
			used += lens[k]
		}
		n := utf8.EncodeRune(buf[used:], r)
		lens[runLen] = n
		runLen++

		// Rune at run index k completes trigram(k-2) and then bigram(k-1),
		// which reproduces GenerateCharNgrams' bi(0), tri(0), bi(1), tri(1), ... order.
		if runLen == 3 {
			emit(buf[:lens[0]+lens[1]+lens[2]])
			count++
			if limit > 0 && count >= limit {
				return count
			}
			emit(buf[lens[0] : lens[0]+lens[1]+lens[2]])
			count++
			if limit > 0 && count >= limit {
				return count
			}
		} else if runLen == 2 {
			emit(buf[:lens[0]+lens[1]])
			count++
			if limit > 0 && count >= limit {
				return count
			}
		}
	}
	return count
}
