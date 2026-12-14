package analyzer

import (
	"strings"
	"unicode"
)

// GenerateCharNgrams emits lowercase Unicode bigrams and trigrams within each alphanumeric run.
func GenerateCharNgrams(text string) []string {
	var grams []string
	var run []rune
	flush := func() {
		n := len(run)
		for i := 0; i+1 < n; i++ {
			grams = append(grams, string(run[i:i+2]))
			if i+2 < n {
				grams = append(grams, string(run[i:i+3]))
			}
		}
		run = run[:0]
	}

	for _, r := range strings.ToLower(text) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			run = append(run, r)
		} else if len(run) > 0 {
			flush()
		}
	}
	if len(run) > 0 {
		flush()
	}
	return grams
}
