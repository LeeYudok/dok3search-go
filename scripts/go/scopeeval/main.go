// Command scopeeval measures auto_scope against a running server (#51).
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"
)

type question struct{ split, kind, query, terms, tag, gold string }

type result struct {
	Kind    string    `json:"kind"`
	Query   string    `json:"query"`
	Arm     string    `json:"arm"`
	Status  string    `json:"status,omitempty"`
	Total   int       `json:"total"`
	Rank    int       `json:"rank"` // 0: gold not in the top 10
	Foreign int       `json:"other_version_in_top3"`
	Same    bool      `json:"same_as_none"`
	Top     []string  `json:"top10"`
	Millis  []float64 `json:"ms"`
}

var arms = []string{"none", "none-terms", "manual", "auto", "default"}

func main() {
	base := flag.String("url", "http://127.0.0.1:31790", "server address")
	file := flag.String("questions", "eval/scope/questions.tsv", "question set")
	split := flag.String("split", "dev", "dev or test")
	runs := flag.Int("runs", 10, "timed runs per question after one warm-up")
	out := flag.String("out", "", "write raw results as JSON")
	flag.Parse()
	if err := run(*base, *file, *split, *runs, *out); err != nil {
		fmt.Fprintln(os.Stderr, "scopeeval:", err)
		os.Exit(1)
	}
}

func run(base, file, split string, runs int, out string) error {
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var qs []question
	for line := range strings.Lines(string(raw)) {
		f := strings.Split(strings.TrimRight(line, "\r\n"), "\t")
		if len(f) == 6 && f[0] == split {
			qs = append(qs, question{f[0], f[1], f[2], f[3], f[4], f[5]})
		}
	}
	if len(qs) == 0 {
		return fmt.Errorf("no %q questions in %s", split, file)
	}
	var results []result
	for qi, q := range qs {
		got := make([]result, len(arms))
		for n := range runs + 1 {
			for i := range arms {
				a := (i + n + qi) % len(arms) // rotate the order between runs
				r, ms, err := ask(base, q, arms[a])
				if err != nil {
					return fmt.Errorf("%s %q: %w", arms[a], q.query, err)
				}
				if n == 0 {
					got[a] = r
					continue
				}
				if !slices.Equal(got[a].Top, r.Top) {
					return fmt.Errorf("%s %q: results changed between runs", arms[a], q.query)
				}
				got[a].Millis = append(got[a].Millis, ms)
			}
		}
		for i := range got {
			got[i].Same = got[i].Total == got[0].Total && reflect.DeepEqual(got[i].Top, got[0].Top)
		}
		results = append(results, got...)
	}
	report(results)
	if out == "" {
		return nil
	}
	b, err := json.MarshalIndent(results, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(out, append(b, '\n'), 0o644)
}

func ask(base string, q question, arm string) (result, float64, error) {
	type filters struct {
		Tags []string `json:"tags,omitempty"`
	}
	req := struct {
		Query     string  `json:"query"`
		Limit     int     `json:"limit"`
		Filters   filters `json:"filters"`
		AutoScope *bool   `json:"auto_scope,omitempty"`
	}{Query: q.query, Limit: 10}
	auto := arm == "auto"
	if arm != "default" {
		req.AutoScope = &auto
	}
	switch arm {
	case "none-terms":
		req.Query = q.terms
	case "manual":
		req.Query = q.terms
		if q.tag != "-" {
			req.Filters.Tags = []string{q.tag}
		}
	}
	body, err := json.Marshal(req)
	if err != nil {
		return result{}, 0, err
	}
	start := time.Now()
	resp, err := http.Post(base+"/api/v1/search", "application/json", bytes.NewReader(body))
	if err != nil {
		return result{}, 0, err
	}
	defer resp.Body.Close()
	var data struct {
		Total int `json:"total_hits"`
		Hits  []struct {
			Path string `json:"sample_path"`
		} `json:"hits"`
		AutoScope struct {
			Status string `json:"status"`
		} `json:"auto_scope"`
	}
	if resp.StatusCode != http.StatusOK {
		return result{}, 0, fmt.Errorf("HTTP %s", resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return result{}, 0, err
	}
	ms := float64(time.Since(start).Microseconds()) / 1000
	r := result{Kind: q.kind, Query: q.query, Arm: arm, Status: data.AutoScope.Status, Total: data.Total, Top: []string{}}
	for i, h := range data.Hits {
		r.Top = append(r.Top, h.Path)
		if h.Path == q.gold && r.Rank == 0 {
			r.Rank = i + 1
		}
		folder, _, _ := strings.Cut(h.Path, "/")
		if i < 3 && strings.HasPrefix(q.tag, "java") && strings.HasPrefix(folder, "java") && folder != q.tag {
			r.Foreign++
		}
	}
	return r, ms, nil
}

func report(results []result) {
	fmt.Println("| kind | arm | n | hit@3 | questions with other version | no result | same as none | median ms | p95 ms |")
	fmt.Println("|---|---|---:|---:|---:|---:|---:|---:|---:|")
	for _, kind := range []string{"common", "specific", "absent", "other", "noscope"} {
		for _, arm := range arms {
			var n, hit, foreign, empty, same int
			var ms []float64
			for _, r := range results {
				if r.Kind != kind || r.Arm != arm {
					continue
				}
				n++
				if r.Rank >= 1 && r.Rank <= 3 {
					hit++
				}
				if r.Foreign > 0 {
					foreign++
				}
				if r.Total == 0 {
					empty++
				}
				if r.Same {
					same++
				}
				ms = append(ms, r.Millis...)
			}
			if n == 0 {
				continue
			}
			slices.Sort(ms)
			hits := fmt.Sprint(hit)
			if kind == "absent" || kind == "noscope" {
				hits = "-" // these questions have no gold document
			}
			var med, p95 float64
			if len(ms) > 0 {
				med, p95 = ms[len(ms)/2], ms[(len(ms)*95+99)/100-1]
			}
			fmt.Printf("| %s | %s | %d | %s | %d | %d | %d | %.2f | %.2f |\n", kind, arm, n, hits, foreign, empty, same, med, p95)
		}
	}
	for _, r := range results {
		if r.Arm == "auto" {
			fmt.Printf("%-9s %-24s rank=%d total=%d same=%v  %s\n", r.Kind, r.Status, r.Rank, r.Total, r.Same, r.Query)
		}
	}
}
