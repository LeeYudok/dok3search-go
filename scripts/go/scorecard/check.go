//go:build unix

package main

import (
	"flag"
	"fmt"
	"math/bits"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unicode"
)

// corpus is what the questions need to know of the documents.
type corpus struct {
	docs    int
	paths   map[string]bool
	phrases map[string]*phrase
	// near has, for a word of a none question, a word of the documents within
	// maxNear edits of it.
	near      map[string]string
	strangers []stranger
	seen      map[string]struct{}
}

// A none question asks for what the documents do not have. Each of its words
// must differ by more than maxNear letters from every word of the documents, or
// it could not be told from a mistyped word.
const maxNear = 3

// stranger is a word of a none question.
type stranger struct {
	text  string
	runes []rune
	mask  uint64
}

// letters is a set of the letters of a word, with some of them sharing a bit.
func letters(word []rune) (mask uint64) {
	for _, r := range word {
		mask |= 1 << (r % 64)
	}
	return mask
}

// eachWord calls fn for every run of letters and digits in lower.
func eachWord(lower string, fn func(word string)) {
	start := -1
	for i, r := range lower {
		switch inWord := unicode.IsLetter(r) || unicode.IsDigit(r); {
		case inWord && start < 0:
			start = i
		case !inWord && start >= 0:
			fn(lower[start:i])
			start = -1
		}
	}
	if start >= 0 {
		fn(lower[start:])
	}
}

// edits is the number of letters to add, remove, replace, or swap with the next
// one to make a of b.
func edits(a, b []rune) int {
	var before []int
	previous := make([]int, len(b)+1)
	for j := range previous {
		previous[j] = j
	}
	for i := 1; i <= len(a); i++ {
		row := make([]int, len(b)+1)
		row[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			row[j] = min(previous[j-1]+cost, previous[j]+1, row[j-1]+1)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				row[j] = min(row[j], before[j-2]+1)
			}
		}
		before, previous = previous, row
	}
	return previous[len(b)]
}

// scan reads the documents once.
func scan(src string, questions []question, words []*koreanWord) (*corpus, error) {
	c := &corpus{paths: map[string]bool{}, phrases: map[string]*phrase{}, near: map[string]string{}, seen: map[string]struct{}{}}
	for _, q := range questions {
		switch q.kind {
		case "phrase":
			c.phrases[q.query] = newPhrase(q.query)
		case "none":
			eachWord(strings.ToLower(q.query), func(word string) {
				runes := []rune(word)
				c.strangers = append(c.strangers, stranger{word, runes, letters(runes)})
			})
		}
	}
	// Reading is quick; matching the text is shared among the cores.
	type document struct{ path, text string }
	type matched struct {
		path    string
		phrases map[*phrase]bool // whether every reading accepts it
		words   []*koreanWord
		unknown []string
	}
	documents, results := make(chan document, 16), make(chan matched, 16)
	var workers sync.WaitGroup
	for range min(runtime.NumCPU(), 8) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for d := range documents {
				m := matched{path: d.path, phrases: map[*phrase]bool{}}
				lower := strings.ToLower(d.text)
				for _, p := range c.phrases {
					if loose, strict := p.reads(lower); loose {
						m.phrases[p] = strict
					}
				}
				for _, w := range words {
					if w.re.MatchString(d.text) {
						m.words = append(m.words, w)
					}
				}
				if len(c.strangers) > 0 {
					own := map[string]bool{}
					eachWord(lower, func(word string) {
						if !own[word] {
							own[word] = true
							m.unknown = append(m.unknown, word)
						}
					})
				}
				results <- m
			}
		}()
	}
	collected := make(chan struct{})
	go func() {
		defer close(collected)
		for m := range results {
			c.docs++
			c.paths[m.path] = true
			for p, strict := range m.phrases {
				p.add(m.path, true, strict)
			}
			for _, w := range m.words {
				w.truth[m.path] = true
			}
			for _, word := range m.unknown {
				c.compare(word)
			}
		}
	}()
	err := eachDocument(src, func(path, text string) error {
		documents <- document{path, text}
		return nil
	})
	close(documents)
	workers.Wait()
	close(results)
	<-collected
	c.seen = nil
	return c, err
}

// compare looks for the words of the none questions that are near word.
func (c *corpus) compare(word string) {
	if _, ok := c.seen[word]; ok {
		return
	}
	word = strings.Clone(word) // not the whole document
	c.seen[word] = struct{}{}
	runes := []rune(word)
	mask := letters(runes)
	for _, s := range c.strangers {
		// Every edit changes one letter at most, on either side.
		if d := len(runes) - len(s.runes); d > maxNear || d < -maxNear ||
			bits.OnesCount64(mask&^s.mask) > maxNear || bits.OnesCount64(s.mask&^mask) > maxNear {
			continue
		}
		// Among several, the first by the alphabet, so that the report is the same each time.
		if near, known := c.near[s.text]; (!known || word < near) && edits(runes, s.runes) <= maxNear {
			c.near[s.text] = word
		}
	}
}

// problems lists what is wrong with the questions. With all, it also wants the
// kinds and the numbers of questions of a finished set.
func (c *corpus) problems(questions []question, all bool) []string {
	var out []string
	known := map[string]bool{}
	for _, k := range kinds {
		known[k.name] = true
	}
	count, dev, asked := map[string]int{}, map[string]int{}, map[string]bool{}
	for _, q := range questions {
		if q.split != "test" {
			dev[q.kind]++
			if q.kind != "none" {
				continue
			}
		}
		if q.split == "test" {
			count[q.kind]++
			if all && !known[q.kind] {
				out = append(out, fmt.Sprintf("%q: unknown kind %s", q.query, q.kind))
			}
			if all && asked[q.kind+"\t"+q.query] {
				out = append(out, fmt.Sprintf("%q: asked twice", q.query))
			}
			asked[q.kind+"\t"+q.query] = true
		}
		switch q.kind {
		case "phrase":
			if p := c.phrases[q.query]; all && (len(p.strict) == 0 || !strings.HasPrefix(q.query, `"`) || !strings.HasSuffix(q.query, `"`)) {
				out = append(out, fmt.Sprintf("%s: not a quoted phrase of the documents", q.query))
			}
		case "none":
			eachWord(strings.ToLower(q.query), func(word string) {
				if near, ok := c.near[word]; ok {
					out = append(out, fmt.Sprintf("%q: %q is within %d letters of %q in the documents", q.query, word, maxNear, near))
				}
			})
		default:
			for _, path := range q.gold {
				if !c.paths[path] {
					out = append(out, fmt.Sprintf("%q: no document %s", q.query, path))
				}
			}
		}
	}
	if !all {
		return out
	}
	for _, k := range kinds {
		if count[k.name] != 30 {
			out = append(out, fmt.Sprintf("%s: %d questions to judge, want 30", k.name, count[k.name]))
		}
	}
	for _, kind := range []string{"typo_en", "typo_ko", "spacing", "none"} {
		if dev[kind] < 10 {
			out = append(out, fmt.Sprintf("%s: %d questions to develop with, want 10", kind, dev[kind]))
		}
	}
	return out
}

// check tells whether the questions are complete and fit the documents.
func check(args []string) error {
	fl := flag.NewFlagSet("check", flag.ExitOnError)
	src := fl.String("src", "", "directory of Markdown documents")
	evalDir := fl.String("eval", "eval/scorecard", "directory of questions.tsv")
	_ = fl.Parse(args)
	if *src == "" {
		return fmt.Errorf("check needs -src")
	}
	questions, words, err := readAll(filepath.Clean(*evalDir))
	if err != nil {
		return err
	}
	c, err := scan(*src, questions, words)
	if err != nil {
		return err
	}
	wrong := c.problems(questions, true)
	for _, line := range wrong {
		fmt.Println(line)
	}
	if len(wrong) > 0 {
		return fmt.Errorf("%d problems in the questions", len(wrong))
	}
	fmt.Printf("%d questions fit the %d documents\n", len(questions), c.docs)
	return nil
}
