//go:build unix

package main

import (
	"flag"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// koreanWord is a word of words.txt and the documents that have it.
type koreanWord struct {
	text  string
	re    *regexp.Regexp
	truth map[string]bool
}

const particles = "은|는|이|가|을|를|에|에서|에게|으로|로|와|과|의|도|만|부터|까지|처럼|보다|이나|나"

func newKoreanWord(text string) *koreanWord {
	return &koreanWord{text: text, truth: map[string]bool{},
		re: regexp.MustCompile("(?:^|[^가-힣])" + regexp.QuoteMeta(text) + "(?:" + particles + ")?(?:$|[^가-힣])")}
}

func readWords(path string) ([]*koreanWord, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []*koreanWord
	for _, w := range strings.Fields(string(raw)) {
		out = append(out, newKoreanWord(w))
	}
	return out, nil
}

// busy asks the keyword questions from 16 clients at once for 10 seconds.
func busy(e engine, questions []question) (p95ms, perSecond float64, err error) {
	const clients, length = 16, 10 * time.Second
	var queries []string
	for _, q := range questions {
		if q.kind != "phrase" {
			queries = append(queries, q.query)
		}
	}
	var (
		mu  sync.Mutex
		all []float64
		wg  sync.WaitGroup
	)
	began := time.Now()
	for c := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewSource(int64(c)))
			var mine []float64
			var failed error
			for time.Since(began) < length && failed == nil {
				at := time.Now()
				_, _, failed = e.search(queries[rng.Intn(len(queries))], 10)
				mine = append(mine, time.Since(at).Seconds()*1000)
			}
			mu.Lock()
			defer mu.Unlock()
			all = append(all, mine...)
			if failed != nil {
				err = failed
			}
		}()
	}
	wg.Wait()
	if err != nil {
		return 0, 0, err
	}
	return p95(all), round(float64(len(all))/time.Since(began).Seconds(), 0), nil
}

// restart kills the engine right after an update and starts it again. It
// returns the time until a search is answered, and whether the document of the
// update and all others are still found then.
func restart(h *host, e engine, word, path string) (float64, bool, error) {
	// A common word counts the documents.
	const common = "the"
	before, _, err := e.search(common, 1)
	if err != nil {
		return 0, false, err
	}
	h.crash()
	began := time.Now()
	if err := e.launch(); err != nil {
		return 0, false, err
	}
	for {
		after, _, err := e.search(common, 1)
		if err == nil && after > 0 {
			took := round(time.Since(began).Seconds(), 1)
			_, top, err := e.search(word, 10)
			return took, err == nil && after == before && slices.Contains(top, path), err
		}
		if time.Since(began) > h.wait {
			return 0, false, fmt.Errorf("no answer after the restart: %d hits, %w", after, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// grow writes ten copies of the documents. In each copy, 5% of the words get the
// number of the copy, so that the copies differ and the vocabulary grows.
func grow(args []string) error {
	fl := flag.NewFlagSet("grow", flag.ExitOnError)
	src, out := fl.String("src", "", "directory of Markdown documents"), fl.String("out", "", "new directory")
	_ = fl.Parse(args)
	if err := os.Mkdir(*out, 0o755); err != nil {
		return err
	}
	return eachDocument(*src, func(path, text string) error {
		for c := range 10 {
			rng := rand.New(rand.NewSource(int64(c)<<32 + int64(len(path)*31+len(text))))
			mark := fmt.Sprintf("c%d", c)
			changed := wordRE.ReplaceAllStringFunc(text, func(w string) string {
				if rng.Intn(20) == 0 {
					return w + mark
				}
				return w
			})
			file := filepath.Join(*out, mark, filepath.FromSlash(path))
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(file, []byte(changed), 0o644); err != nil {
				return err
			}
		}
		return nil
	})
}
