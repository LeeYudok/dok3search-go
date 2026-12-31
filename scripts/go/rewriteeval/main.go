// Command rewriteeval measures query_rewrite against a running server (#52).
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

type arm struct {
	Name    string
	Human   bool // send the hand-picked terms instead of the question
	Rewrite bool
}

var arms = []arm{{"raw", false, false}, {"auto", false, true}, {"human", true, false}, {"human+auto", true, true}}

type result struct {
	Kind     string    `json:"kind"`
	Query    string    `json:"query"`
	Arm      string    `json:"arm"`
	Used     string    `json:"rewritten_to,omitempty"`
	Searches int       `json:"extra_searches"`
	Total    int       `json:"total"`
	Rank     int       `json:"rank"` // 0: gold not in the top 10
	Top      []string  `json:"top10"`
	Millis   []float64 `json:"ms"`
}

func main() {
	base := flag.String("url", "http://127.0.0.1:31790", "server address")
	file := flag.String("questions", "eval/rewrite/questions.tsv", "question set")
	split := flag.String("split", "dev", "dev or test")
	runs := flag.Int("runs", 10, "timed runs per question after one warm-up")
	out := flag.String("out", "", "write raw results as JSON")
	flag.Parse()
	if err := run(*base, *file, *split, *runs, *out); err != nil {
		fmt.Fprintln(os.Stderr, "rewriteeval:", err)
		os.Exit(1)
	}
}

func run(base, file, split string, runs int, out string) error {
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var results []result
	for line := range strings.Lines(string(raw)) {
		f := strings.Split(strings.TrimRight(line, "\r\n"), "\t")
		if len(f) != 6 || f[0] != split {
			continue
		}
		got := make([]result, len(arms))
		for n := range runs + 1 {
			for i := range arms {
				a := (i + n + len(results)) % len(arms) // rotate the order between runs
				r, ms, err := ask(base, arms[a], f)
				if err != nil {
					return fmt.Errorf("%s %q: %w", arms[a].Name, f[2], err)
				}
				if n == 0 {
					got[a] = r
				} else if !slices.Equal(got[a].Top, r.Top) {
					return fmt.Errorf("%s %q: results changed between runs", arms[a].Name, f[2])
				} else {
					got[a].Millis = append(got[a].Millis, ms)
				}
			}
		}
		results = append(results, got...)
	}
	if len(results) == 0 {
		return fmt.Errorf("no %q questions in %s", split, file)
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

func ask(base string, a arm, f []string) (result, float64, error) {
	r := result{Kind: f[1], Query: f[2], Arm: a.Name, Top: []string{}}
	var req struct {
		Query   string `json:"query"`
		Limit   int    `json:"limit"`
		Filters struct {
			Tags []string `json:"tags"`
		} `json:"filters"`
		Rewrite bool `json:"query_rewrite"`
	}
	req.Query, req.Limit, req.Rewrite = f[2], 10, a.Rewrite
	req.Filters.Tags = []string{f[4]}
	if a.Human {
		req.Query = f[3]
	}
	body, err := json.Marshal(req)
	if err != nil {
		return r, 0, err
	}
	start := time.Now()
	resp, err := http.Post(base+"/api/v1/search", "application/json", bytes.NewReader(body))
	if err != nil {
		return r, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return r, 0, fmt.Errorf("HTTP %s", resp.Status)
	}
	var data struct {
		Total int `json:"total_hits"`
		Hits  []struct {
			Path string `json:"sample_path"`
		} `json:"hits"`
		Rewrite struct {
			Query    string `json:"query"`
			Searches int    `json:"searches"`
		} `json:"query_rewrite"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return r, 0, err
	}
	ms := float64(time.Since(start).Microseconds()) / 1000
	r.Used, r.Searches, r.Total = data.Rewrite.Query, data.Rewrite.Searches, data.Total
	gold := strings.Split(f[5], "|")
	for i, h := range data.Hits {
		r.Top = append(r.Top, h.Path)
		if r.Rank == 0 && slices.Contains(gold, h.Path) {
			r.Rank = i + 1
		}
	}
	return r, ms, nil
}

func report(results []result) {
	fmt.Println("| kind | arm | n | hit@3 | MRR | extra searches (mean / max) | median ms | p95 ms |")
	fmt.Println("|---|---|---:|---:|---:|---:|---:|---:|")
	for _, kind := range []string{"ident", "error", "phrase", "korean", "plain", "all"} {
		for _, a := range arms {
			var n, hit, sum, most int
			var mrr float64
			var ms []float64
			for _, r := range results {
				if kind != "all" && r.Kind != kind || r.Arm != a.Name {
					continue
				}
				n++
				if r.Rank > 0 {
					mrr += 1 / float64(r.Rank)
					if r.Rank <= 3 {
						hit++
					}
				}
				sum += r.Searches
				most = max(most, r.Searches)
				ms = append(ms, r.Millis...)
			}
			if len(ms) == 0 {
				continue
			}
			slices.Sort(ms)
			fmt.Printf("| %s | %s | %d | %d | %.3f | %.2f / %d | %.2f | %.2f |\n", kind, a.Name, n, hit, mrr/float64(n),
				float64(sum)/float64(n), most, ms[len(ms)/2], ms[(len(ms)*95+99)/100-1])
		}
	}
	for i := 0; i+3 < len(results); i += len(arms) {
		raw, auto, human, both := results[i], results[i+1], results[i+2], results[i+3]
		note := ""
		if raw.Rank >= 1 && raw.Rank <= 3 && (auto.Rank == 0 || auto.Rank > 3) {
			note += " LOST"
		}
		if human.Total != both.Total || !slices.Equal(human.Top, both.Top) {
			note += " HUMAN-CHANGED"
		}
		fmt.Printf("raw=%d auto=%d human=%d total=%d%s  %s  =>  %s\n", raw.Rank, auto.Rank, human.Rank, auto.Total, note, auto.Query, auto.Used)
	}
}
