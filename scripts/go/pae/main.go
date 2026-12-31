// Command pae is the evaluation gate for search defaults. It reads only the
// question sets and the raw measurements, recomputes every figure itself, and
// exits 0 only when each feature's default matches the evidence.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type measurement struct {
	Kind     string    `json:"kind"`
	Query    string    `json:"query"`
	Arm      string    `json:"arm"`
	Total    int       `json:"total"`
	Searches int       `json:"extra_searches"`
	Top      []string  `json:"top10"`
	First    float64   `json:"first_ms"`
	Millis   []float64 `json:"ms"`
}

type question struct {
	kind, query, tag string
	gold             []string
}

type criterion struct {
	name string
	pass bool
	note string
}

// evidence holds one topic's held-out questions and its results by arm and query.
type evidence struct {
	questions []question
	results   map[string]map[string]measurement
}

type topic struct {
	name      string
	file      string
	defaultOn bool // the default in the code that the evidence must justify
	arms      []string
	judge     func(evidence) []criterion
	questions string // question file; empty means questions.tsv next to file
}

var topics = []topic{
	{"scope (#51 auto_scope)", "scope/2027-01-01.json", true, []string{"none", "none-terms", "manual", "auto", "default"}, judgeScope, ""},
	{"rewrite (#52 query_rewrite)", "rewrite/2027-01-01.json", false, []string{"raw", "auto", "human", "human+auto"}, judgeRewrite, ""},
	{"fusion (#58 rrf)", "fusion/2027-01-01.json", false, []string{"keyword", "semantic", "hybrid", "rrf"}, judgeFusion, ""},
	{"embedding (#57 model recommended)", "embedding/2027-01-01.json", true, embeddingArms, judgeEmbedding, "fusion/questions.tsv"},
}

func main() {
	dir := flag.String("eval", "eval", "evaluation directory")
	flag.Parse()
	ok := true
	for _, t := range topics {
		ev, err := load(*dir, t)
		if err != nil {
			fmt.Printf("FAIL  %s: %v\n", t.name, err)
			ok = false
			continue
		}
		verdict, lines := decide(t, ev)
		ok = ok && verdict
		for _, l := range lines {
			fmt.Println(l)
		}
	}
	best, lines, err := judgeBudgets(*dir)
	state := "PASS"
	if err != nil || best != recommendedTokens {
		state, ok = "FAIL", false
	}
	fmt.Printf("%s  evidence (#53 max_tokens): recommended %d, evidence supports %d\n", state, recommendedTokens, best)
	if err != nil {
		fmt.Println("     ", err)
	}
	for _, l := range lines {
		fmt.Println(l)
	}
	if !ok {
		fmt.Println("pae: FAIL")
		os.Exit(1)
	}
	fmt.Println("pae: PASS")
}

func decide(t topic, ev evidence) (bool, []string) {
	all := true
	var lines []string
	for _, c := range t.judge(ev) {
		all = all && c.pass
		lines = append(lines, fmt.Sprintf("      [%s] %s: %s", map[bool]string{true: "met", false: "not met"}[c.pass], c.name, c.note))
	}
	state := map[bool]string{true: "on", false: "off"}
	head := fmt.Sprintf("PASS  %s: default %s, evidence supports %s", t.name, state[t.defaultOn], state[all])
	if all != t.defaultOn {
		head = "FAIL" + head[4:]
	}
	return all == t.defaultOn, append([]string{head}, lines...)
}

func questionFile(dir string, t topic) string {
	if t.questions != "" {
		return filepath.Join(dir, filepath.FromSlash(t.questions))
	}
	return filepath.Join(dir, filepath.Dir(filepath.FromSlash(t.file)), "questions.tsv")
}

// load fails closed: every held-out question needs exactly one result per arm.
func load(dir string, t topic) (evidence, error) {
	ev := evidence{results: make(map[string]map[string]measurement)}
	path := filepath.Join(dir, filepath.FromSlash(t.file))
	raw, err := os.ReadFile(questionFile(dir, t))
	if err != nil {
		return ev, err
	}
	for line := range strings.Lines(string(raw)) {
		f := strings.Split(strings.TrimRight(line, "\r\n"), "\t")
		if strings.HasPrefix(line, "#") {
			continue
		}
		if len(f) == 4 { // sets without a dev split
			ev.questions = append(ev.questions, question{f[0], f[1], f[2], strings.Split(f[3], "|")})
			continue
		}
		if len(f) != 6 {
			return ev, fmt.Errorf("malformed question %q", line)
		}
		if f[0] == "test" {
			ev.questions = append(ev.questions, question{f[1], f[2], f[4], strings.Split(f[5], "|")})
		}
	}
	raw, err = os.ReadFile(path)
	if err != nil {
		return ev, err
	}
	var ms []measurement
	if err := json.Unmarshal(raw, &ms); err != nil {
		return ev, err
	}
	for _, m := range ms {
		if ev.results[m.Arm] == nil {
			ev.results[m.Arm] = make(map[string]measurement)
		}
		if _, dup := ev.results[m.Arm][m.Query]; dup {
			return ev, fmt.Errorf("%s: duplicate result for %q", m.Arm, m.Query)
		}
		ev.results[m.Arm][m.Query] = m
	}
	if want := len(ev.questions) * len(t.arms); want == 0 || len(ms) != want {
		return ev, fmt.Errorf("%d results, want %d", len(ms), want)
	}
	for _, arm := range t.arms {
		for _, q := range ev.questions {
			m, ok := ev.results[arm][q.query]
			if !ok || m.Kind != q.kind || len(m.Millis) == 0 || m.Total < len(m.Top) {
				return ev, fmt.Errorf("%s: missing or invalid result for %q", arm, q.query)
			}
		}
	}
	return ev, nil
}

func rank(m measurement, gold []string) int {
	return slices.IndexFunc(m.Top, func(p string) bool { return slices.Contains(gold, p) }) + 1
}

func hit3(m measurement, gold []string) bool {
	r := rank(m, gold)
	return r >= 1 && r <= 3
}

func same(a, b measurement) bool { return a.Total == b.Total && slices.Equal(a.Top, b.Top) }

func judgeScope(ev evidence) []criterion {
	var hits, manual, answerable, foreign, versioned, changed, unscoped, differs int
	for _, q := range ev.questions {
		auto := ev.results["auto"][q.query]
		if !same(auto, ev.results["default"][q.query]) {
			differs++
		}
		if q.kind == "noscope" {
			unscoped++
			if !same(auto, ev.results["none"][q.query]) {
				changed++
			}
			continue
		}
		if q.kind != "absent" {
			answerable++
			if hit3(auto, q.gold) {
				hits++
			}
			if hit3(ev.results["manual"][q.query], q.gold) {
				manual++
			}
		}
		if q.kind != "other" {
			versioned++
			if slices.ContainsFunc(auto.Top[:min(3, len(auto.Top))], func(p string) bool {
				folder, _, _ := strings.Cut(p, "/")
				return strings.HasPrefix(folder, "java") && folder != q.tag
			}) {
				foreign++
			}
		}
	}
	return []criterion{
		{"hit@3 not below manual tags", hits >= manual, fmt.Sprintf("%d vs %d of %d", hits, manual, answerable)},
		{"no other JDK version in the top 3", foreign == 0, fmt.Sprintf("%d of %d questions", foreign, versioned)},
		{"unscoped questions unchanged", changed == 0, fmt.Sprintf("%d of %d changed", changed, unscoped)},
		{"omitted option behaves like true", differs == 0, fmt.Sprintf("%d of %d differ", differs, len(ev.questions))},
	}
}

func judgeRewrite(ev evidence) []criterion {
	var hits, rawHits, lost, changed, most int
	var mrr, rawMRR float64
	var ms []float64
	for _, q := range ev.questions {
		raw, auto := ev.results["raw"][q.query], ev.results["auto"][q.query]
		if hit3(raw, q.gold) {
			rawHits++
			if !hit3(auto, q.gold) {
				lost++
			}
		}
		if hit3(auto, q.gold) {
			hits++
		}
		if r := rank(raw, q.gold); r > 0 {
			rawMRR += 1 / float64(r)
		}
		if r := rank(auto, q.gold); r > 0 {
			mrr += 1 / float64(r)
		}
		if !same(ev.results["human"][q.query], ev.results["human+auto"][q.query]) {
			changed++
		}
		most = max(most, auto.Searches)
		ms = append(ms, auto.Millis...)
	}
	slow := p95(ms)
	n := float64(len(ev.questions))
	return []criterion{
		{"hit@3 and MRR above raw", hits > rawHits && mrr > rawMRR, fmt.Sprintf("%d vs %d of %.0f, %.3f vs %.3f", hits, rawHits, n, mrr/n, rawMRR/n)},
		{"no raw hit lost", lost == 0, fmt.Sprintf("%d lost", lost)},
		{"hand-picked terms unchanged", changed == 0, fmt.Sprintf("%d changed", changed)},
		{"at most 5 extra searches, p95 within 50 ms", most <= 5 && slow <= 50, fmt.Sprintf("%d searches, p95 %.1f ms", most, slow)},
	}
}

var embeddingArms = []string{"hash/keyword", "hash/semantic", "hash/hybrid", "hash/rrf", "model/keyword", "model/semantic", "model/hybrid", "model/rrf"}

type score struct {
	hits   map[string]int // by kind
	total  int
	mrr    float64
	ms     []float64
	firsts []float64
}

func (ev evidence) score(arm string) score {
	s := score{hits: make(map[string]int)}
	for _, q := range ev.questions {
		m := ev.results[arm][q.query]
		if hit3(m, q.gold) {
			s.hits[q.kind]++
			s.total++
		}
		if r := rank(m, q.gold); r > 0 {
			s.mrr += 1 / float64(r) / float64(len(ev.questions))
		}
		s.ms = append(s.ms, m.Millis...)
		s.firsts = append(s.firsts, m.First)
	}
	return s
}

// worse lists the kinds in which s has fewer hits than base.
func (s score) worse(base score) []string {
	out := []string{}
	for kind, n := range base.hits {
		if s.hits[kind] < n {
			out = append(out, kind)
		}
	}
	slices.Sort(out)
	return out
}

func p95(ms []float64) float64 {
	sorted := slices.Sorted(slices.Values(ms))
	return sorted[(len(sorted)*95+99)/100-1]
}

func judgeFusion(ev evidence) []criterion {
	base, rrf := ev.score("hybrid"), ev.score("rrf")
	worse := rrf.worse(base)
	return []criterion{
		{"hit@3 not below hybrid in any kind", len(worse) == 0, fmt.Sprintf("%d vs %d, worse: %v", rrf.total, base.total, worse)},
		{"MRR at least 0.02 higher", rrf.mrr >= base.mrr+0.02, fmt.Sprintf("%.3f vs %.3f", rrf.mrr, base.mrr)},
		{"p95 within 1.2 times hybrid", p95(rrf.ms) <= 1.2*p95(base.ms), fmt.Sprintf("%.2f vs %.2f ms", p95(rrf.ms), p95(base.ms))},
	}
}

func judgeEmbedding(ev evidence) []criterion {
	hash, model := ev.score("hash/semantic"), ev.score("model/semantic")
	worse := model.worse(hash)
	first := p95(model.firsts)
	return []criterion{
		{"semantic hit@3 higher, no kind lower", model.total > hash.total && len(worse) == 0, fmt.Sprintf("%d vs %d, worse: %v", model.total, hash.total, worse)},
		{"semantic MRR not lower", model.mrr >= hash.mrr, fmt.Sprintf("%.3f vs %.3f", model.mrr, hash.mrr)},
		{"p95 of a new query within 1 s", first > 0 && first <= 1000, fmt.Sprintf("%.0f ms", first)},
	}
}
