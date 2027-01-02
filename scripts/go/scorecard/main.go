//go:build unix

// Command scorecard measures one search engine and scores dok3search-go
// against the others (see eval/scorecard/README.md). Run it from the
// repository root:
//
//	scorecard run -engine dok3 -src DOCS -work NEW_DIR -bin PATH -out FILE
//	scorecard grow -src DOCS -out NEW_DIR
//	scorecard run -large -src NEW_DIR ... (after grow)
//	scorecard score FILE...
//
// The engines are dok3, dok3search-rs, elasticsearch, solr and meilisearch.
package main

import (
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

var kinds = []string{"identifier", "error", "natural", "ko_en", "ko_ko", "typo", "phrase"}

type question struct {
	split, kind, query string
	gold               []string
}

type answer struct {
	Split  string   `json:"split"`
	Kind   string   `json:"kind"`
	Query  string   `json:"query"`
	Hit    bool     `json:"hit"`
	Rank   int      `json:"rank,omitempty"`
	Total  int      `json:"total,omitempty"`
	Strict int      `json:"strict,omitempty"`
	Loose  int      `json:"loose,omitempty"`
	Top    []string `json:"top"`
}

// wordAnswer is the result of searching a Korean word: Truth documents have it,
// Found were found and Both is the number of those that have it.
type wordAnswer struct {
	Word  string `json:"word"`
	Truth int    `json:"truth"`
	Found int    `json:"found"`
	Both  int    `json:"both"`
}

type result struct {
	Engine      string  `json:"engine"`
	Large       bool    `json:"large,omitempty"`
	Documents   int     `json:"documents"`
	IndexS      float64 `json:"index_s"`
	IndexPeakGB float64 `json:"index_peak_gb"`
	DiskGB      float64 `json:"disk_gb"`
	KeywordP95  float64 `json:"keyword_p95_ms"`
	PhraseP95   float64 `json:"phrase_p95_ms"`
	UpdateS     float64 `json:"update_s"`
	PeakGB      float64 `json:"peak_gb"`
	BusyP95     float64 `json:"busy_p95_ms"`
	BusyPerS    float64 `json:"busy_per_s"`
	RestartS    float64 `json:"restart_s"`
	Kept        bool    `json:"kept"`
	// KeywordP95 of the run on the tenfold documents, filled in by score.
	LargeP95  float64      `json:"-"`
	Questions []answer     `json:"questions"`
	Words     []wordAnswer `json:"words"`
}

// correct returns the numbers of correct answers and of questions.
func (r result) correct(split, kind string) (hits, asked int) {
	for _, q := range r.Questions {
		if q.Split == split && q.Kind == kind {
			asked++
			if q.Hit {
				hits++
			}
		}
	}
	return hits, asked
}

// recall is the mean share of the documents with a word that were found,
// precision the mean share of the found documents that have it.
func (r result) recall() (recall, precision float64) {
	for _, w := range r.Words {
		recall += float64(w.Both) / float64(max(w.Truth, 1)) / float64(len(r.Words))
		precision += float64(w.Both) / float64(max(w.Found, 1)) / float64(len(r.Words))
	}
	return recall, precision
}

func main() {
	err := fmt.Errorf("usage: scorecard run|grow|score (see eval/scorecard/README.md)")
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "run":
			err = run(os.Args[2:])
		case "grow":
			err = grow(os.Args[2:])
		case "score":
			err = score(os.Args[2:])
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "scorecard:", err)
		os.Exit(1)
	}
}

func round(v float64, digits int) float64 {
	p := math.Pow10(digits)
	return math.Round(v*p) / p
}

func readQuestions(path string) ([]question, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []question
	for n, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 4 {
			return nil, fmt.Errorf("%s:%d: want 4 columns", path, n+1)
		}
		out = append(out, question{f[0], f[1], f[2], strings.Split(f[3], "|")})
	}
	return out, nil
}

// eachDocument calls fn for every Markdown file under src: the files of a
// directory by name, then its subdirectories. The order is part of the
// measurement, because engines break ties by it.
func eachDocument(src string, fn func(path, text string) error) error {
	return eachIn(src, "", fn)
}

func eachIn(src, dir string, fn func(path, text string) error) error {
	entries, err := os.ReadDir(filepath.Join(src, filepath.FromSlash(dir)))
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		rel := path.Join(dir, e.Name())
		raw, err := os.ReadFile(filepath.Join(src, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		if err := fn(rel, strings.ToValidUTF8(string(raw), "\uFFFD")); err != nil {
			return err
		}
	}
	for _, e := range entries {
		if e.IsDir() {
			if err := eachIn(src, path.Join(dir, e.Name()), fn); err != nil {
				return err
			}
		}
	}
	return nil
}

// phrase counts the documents that hold a quoted phrase. Engines disagree on
// what that is: "peer dependencies" may or may not match "peer-dependencies"
// or "peer dependencies'". strict holds the files every reading accepts, loose
// those at least one reading accepts.
type phrase struct {
	narrow, wide  *regexp.Regexp
	strict, loose map[string]bool
}

var wordRE = regexp.MustCompile(`[\pL\pN_]+`)

func newPhrase(query string) *phrase {
	words := wordRE.FindAllString(strings.ToLower(query), -1)
	return &phrase{
		narrow: regexp.MustCompile(`(?:^|[^\pL\pN_])` + strings.Join(words, `\s+`) + `(?:$|[^\pL\pN_])`),
		wide:   regexp.MustCompile(strings.Join(words, `[^\pL\pN]+`)),
		strict: map[string]bool{}, loose: map[string]bool{},
	}
}

func (p *phrase) add(path, lower string) {
	if p.wide.MatchString(lower) {
		p.loose[path] = true
		if p.narrow.MatchString(lower) {
			p.strict[path] = true
		}
	}
}

func (p *phrase) accepts(total int, top []string) bool {
	lo, hi, n := float64(len(p.strict)), float64(len(p.loose)), float64(total)
	return len(top) > 0 && !slices.ContainsFunc(top, func(path string) bool { return !p.loose[path] }) &&
		n >= min(lo-1, lo*0.95) && n <= max(hi+1, hi*1.05)
}

func p95(v []float64) float64 {
	slices.Sort(v)
	return round(v[max((len(v)*95+99)/100-1, 0)], 2)
}

func run(args []string) (err error) {
	fl := flag.NewFlagSet("run", flag.ExitOnError)
	var o options
	fl.StringVar(&o.engine, "engine", "", "dok3, dok3search-rs, elasticsearch, solr or meilisearch")
	fl.StringVar(&o.src, "src", "", "directory of Markdown documents")
	fl.StringVar(&o.work, "work", "", "new directory for the engine's data")
	fl.StringVar(&o.bin, "bin", "", "the engine's executable")
	fl.StringVar(&o.javaHome, "java-home", "", "JDK for Solr")
	fl.StringVar(&o.evalDir, "eval", "eval/scorecard", "directory of questions.tsv")
	fl.StringVar(&o.glossary, "glossary", "", "glossary for the synonyms of elasticsearch, solr and meilisearch")
	fl.Float64Var(&o.maxGB, "max-gb", 8, "stop the engine above this much memory")
	fl.DurationVar(&o.wait, "wait", 30*time.Minute, "longest wait for the index and for an update")
	name := fl.String("name", "", "name in the result (default: the engine)")
	large := fl.Bool("large", false, "measure only the indexing and the keyword search")
	out := fl.String("out", "", "result file")
	_ = fl.Parse(args)
	for _, p := range []*string{&o.src, &o.work, &o.bin, &o.evalDir} {
		if *p == "" {
			return fmt.Errorf("run needs -engine, -src, -work, -bin and -out")
		}
		if *p, err = filepath.Abs(*p); err != nil {
			return err
		}
	}
	var questions []question
	for _, file := range []string{"dev.tsv", "questions.tsv"} {
		list, err := readQuestions(filepath.Join(o.evalDir, file))
		if err != nil {
			return err
		}
		questions = append(questions, list...)
	}
	words, err := readWords(filepath.Join(o.evalDir, "words.txt"))
	if err != nil {
		return err
	}
	if err := os.Mkdir(o.work, 0o755); err != nil {
		return err
	}
	h := &host{options: o}
	e, err := newEngine(h)
	if err != nil {
		return err
	}

	res := result{Engine: cmp.Or(*name, o.engine), Large: *large}
	phrases := map[string]*phrase{}
	for _, q := range questions {
		if q.kind == "phrase" {
			phrases[q.query] = newPhrase(q.query)
		}
	}
	if err := eachDocument(o.src, func(path, text string) error {
		res.Documents++
		lower := strings.ToLower(text)
		if *large {
			return nil
		}
		for _, p := range phrases {
			p.add(path, lower)
		}
		for _, w := range words {
			if w.re.MatchString(text) {
				w.truth[path] = true
			}
		}
		return nil
	}); err != nil {
		return err
	}

	const probe = "scorecard-probe.md"
	if _, err := os.Stat(filepath.Join(o.src, probe)); err == nil {
		return fmt.Errorf("%s already exists in %s", probe, o.src)
	}
	defer func() {
		h.stop()
		if _, ok := e.(dok3); ok {
			_ = os.Remove(filepath.Join(o.src, probe))
		}
	}()
	h.began = time.Now()
	if err := e.index(); err != nil {
		return err
	}
	res.IndexS = round(time.Since(h.began).Seconds(), 1)
	res.IndexPeakGB = round(float64(h.peak.Load())/1e9, 2)
	dir, err := e.data()
	if err != nil {
		return err
	}
	var size int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, err := d.Info(); err == nil { // the engine may just have deleted it
				size += fi.Size()
			}
		}
		return nil
	})
	res.DiskGB = round(float64(size)/1e9, 2)

	// Round 0 warms up and is judged; the other rounds are timed.
	var keywordMS, phraseMS []float64
	for round := range 4 {
		for _, q := range questions {
			if *large && q.kind == "phrase" {
				continue
			}
			began := time.Now()
			total, top, err := e.search(q.query, 10)
			if err != nil {
				return err
			}
			ms := time.Since(began).Seconds() * 1000
			switch {
			case round > 0 && q.kind == "phrase":
				phraseMS = append(phraseMS, ms)
			case round > 0:
				keywordMS = append(keywordMS, ms)
			default:
				a := answer{Split: q.split, Kind: q.kind, Query: q.query, Top: top}
				if p := phrases[q.query]; q.kind == "phrase" {
					a.Total, a.Strict, a.Loose = total, len(p.strict), len(p.loose)
					a.Hit = p.accepts(total, top)
				} else {
					a.Rank = slices.IndexFunc(top, func(path string) bool { return slices.Contains(q.gold, path) }) + 1
					a.Hit = a.Rank > 0 && a.Rank <= 3
				}
				res.Questions = append(res.Questions, a)
			}
		}
	}
	res.KeywordP95 = p95(keywordMS)
	if *large {
		res.PeakGB = round(float64(h.peak.Load())/1e9, 2)
		return write(res, *out)
	}
	res.PhraseP95 = p95(phraseMS)
	if res.BusyP95, res.BusyPerS, err = busy(e, questions); err != nil {
		return err
	}
	for _, w := range words {
		_, found, err := e.search(w.text, everything)
		if err != nil {
			return err
		}
		a := wordAnswer{Word: w.text, Truth: len(w.truth), Found: len(found)}
		for _, path := range found {
			if w.truth[path] {
				a.Both++
			}
		}
		res.Words = append(res.Words, a)
	}

	var updates []float64
	var last string
	for n := range 3 {
		word := fmt.Sprintf("probeword%dx%d", n, time.Now().Unix())
		began := time.Now()
		if err := e.update(probe, "# Probe\n\n"+word+"\n"); err != nil {
			return err
		}
		for {
			_, top, err := e.search(word, 10)
			if err != nil {
				return err
			}
			if slices.Contains(top, probe) {
				break
			}
			if time.Since(began) > o.wait {
				return fmt.Errorf("the update never became visible")
			}
			time.Sleep(50 * time.Millisecond)
		}
		updates = append(updates, time.Since(began).Seconds())
		last = word
	}
	if res.RestartS, res.Kept, err = restart(h, e, last, probe); err != nil {
		return err
	}
	slices.Sort(updates)
	res.UpdateS = round(updates[1], 2)
	res.PeakGB = round(float64(h.peak.Load())/1e9, 2)

	return write(res, *out)
}

func write(res result, path string) error {
	raw, err := json.MarshalIndent(res, "", " ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
		return err
	}
	fmt.Printf("%s: %d documents, index %gs %gGB, disk %gGB, p95 keyword %gms phrase %gms busy %gms, update %gs, restart %gs kept %v, peak %gGB\n",
		res.Engine, res.Documents, res.IndexS, res.IndexPeakGB, res.DiskGB, res.KeywordP95, res.PhraseP95, res.BusyP95, res.UpdateS, res.RestartS, res.Kept, res.PeakGB)
	return nil
}
