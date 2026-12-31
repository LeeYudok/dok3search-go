// Command fusioneval compares keyword, vector, hybrid and RRF ranking on a
// running server (#57, #58).
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

type arm struct{ Name, Mode, Fusion string }

var arms = []arm{{"keyword", "keyword", ""}, {"semantic", "semantic", ""}, {"hybrid", "hybrid", ""}, {"rrf", "hybrid", "rrf"}}

type result struct {
	Kind   string    `json:"kind"`
	Query  string    `json:"query"`
	Arm    string    `json:"arm"`
	Total  int       `json:"total"`
	Rank   int       `json:"rank"` // 0: gold not in the top 10
	Top    []string  `json:"top10"`
	First  float64   `json:"first_ms"` // includes embedding the query
	Millis []float64 `json:"ms"`
}

type response struct {
	Total int `json:"total_hits"`
	Hits  []struct {
		Path string `json:"sample_path"`
	} `json:"hits"`
	Embedding *struct {
		Used   string `json:"used"`
		Reason string `json:"reason"`
	} `json:"embedding"`
}

func main() {
	base := flag.String("url", "http://127.0.0.1:31790", "server address")
	file := flag.String("questions", "eval/fusion/questions.tsv", "question set")
	model := flag.Bool("model", false, "the server uses an embedding model; stop on any fallback")
	runs := flag.Int("runs", 10, "timed runs per question after the first request")
	out := flag.String("out", "", "write raw results as JSON")
	flag.Parse()
	if err := run(*base, *file, *model, *runs, *out); err != nil {
		fmt.Fprintln(os.Stderr, "fusioneval:", err)
		os.Exit(1)
	}
}

func run(base, file string, model bool, runs int, out string) error {
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var results []result
	for line := range strings.Lines(string(raw)) {
		f := strings.Split(strings.TrimRight(line, "\r\n"), "\t")
		if len(f) != 4 || strings.HasPrefix(line, "#") {
			continue
		}
		got := make([]result, len(arms))
		for i := range runs + 1 { // arms alternate so load changes hit them alike
			for a, arm := range arms {
				resp, ms, err := search(base, f[1], f[2], arm)
				if err != nil {
					return err
				}
				if arm.Mode != "keyword" && model != (resp.Embedding != nil && resp.Embedding.Used == "model") {
					return fmt.Errorf("%q, %s: unexpected embedding %+v", f[1], arm.Name, resp.Embedding)
				}
				if i > 0 {
					got[a].Millis = append(got[a].Millis, ms)
					continue
				}
				got[a] = result{Kind: f[0], Query: f[1], Arm: arm.Name, Total: resp.Total, Top: []string{}, First: ms}
				for n, h := range resp.Hits {
					got[a].Top = append(got[a].Top, h.Path)
					if got[a].Rank == 0 && slices.Contains(strings.Split(f[3], "|"), h.Path) {
						got[a].Rank = n + 1
					}
				}
			}
		}
		results = append(results, got...)
	}
	fmt.Println("| arm | kind | n | hit@3 | MRR | median ms | p95 ms | first p95 ms |\n|---|---|---:|---:|---:|---:|---:|---:|")
	for _, a := range arms {
		for _, kind := range []string{"identifier", "error", "natural", ""} {
			n, hit, mrr := 0, 0, 0.0
			var ms, first []float64
			for _, r := range results {
				if r.Arm != a.Name || kind != "" && r.Kind != kind {
					continue
				}
				n++
				if r.Rank > 0 {
					mrr += 1 / float64(r.Rank)
				}
				if r.Rank > 0 && r.Rank <= 3 {
					hit++
				}
				ms = append(ms, r.Millis...)
				first = append(first, r.First)
			}
			if n == 0 {
				continue
			}
			slices.Sort(ms)
			slices.Sort(first)
			name := kind
			if name == "" {
				name = "all"
			}
			fmt.Printf("| %s | %s | %d | %d | %.3f | %.2f | %.2f | %.2f |\n", a.Name, name, n, hit, mrr/float64(n), pct(ms, 50), pct(ms, 95), pct(first, 95))
		}
	}
	if out == "" {
		return nil
	}
	b, err := json.MarshalIndent(results, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(out, append(b, '\n'), 0o644)
}

func pct(sorted []float64, p int) float64 {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[max((len(sorted)*p+99)/100-1, 0)]
}

func search(base, query, tag string, a arm) (response, float64, error) {
	var got response
	req := map[string]any{"query": query, "search_mode": a.Mode, "limit": 10, "filters": map[string]any{"tags": []string{tag}}}
	if a.Fusion != "" {
		req["fusion"] = a.Fusion
	}
	body, err := json.Marshal(req)
	if err != nil {
		return got, 0, err
	}
	start := time.Now()
	resp, err := http.Post(base+"/api/v1/search", "application/json", bytes.NewReader(body))
	if err != nil {
		return got, 0, err
	}
	defer resp.Body.Close()
	err = json.NewDecoder(resp.Body).Decode(&got)
	ms := float64(time.Since(start).Microseconds()) / 1000
	if err == nil && resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("HTTP %s", resp.Status)
	}
	return got, ms, err
}
