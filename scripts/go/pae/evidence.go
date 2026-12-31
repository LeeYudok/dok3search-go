package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// recommendedTokens is the max_tokens value named in the tool descriptions.
const recommendedTokens = 2000

var evidenceBudgets = []int{0, 1000, 2000, 4000} // 0 is the baseline

type answer struct {
	ID     string `json:"id"`
	Budget int    `json:"max_tokens"`
	Input  int    `json:"input_tokens"`
	Answer string `json:"answer"`
	Calls  []struct {
		Name   string `json:"name"`
		Tokens int    `json:"response_tokens"`
	} `json:"calls"`
}

type budgetScore struct{ correct, cited, input, over int }

// judgeBudgets grades the recorded answers again with the question set and
// returns the smallest budget that meets every criterion of eval/evidence, or 0.
func judgeBudgets(dir string) (int, []string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "evidence", "questions.tsv"))
	if err != nil {
		return 0, nil, err
	}
	type rule struct {
		must []*regexp.Regexp
		gold []string
	}
	rules := make(map[string]rule)
	for line := range strings.Lines(string(raw)) {
		f := strings.Split(strings.TrimRight(line, "\r\n"), "\t")
		if strings.HasPrefix(line, "#") {
			continue
		}
		if len(f) != 6 {
			return 0, nil, fmt.Errorf("malformed question %q", line)
		}
		r := rule{gold: strings.Split(f[5], "|")}
		for _, p := range strings.Split(f[4], " ;; ") {
			re, err := regexp.Compile(p)
			if err != nil {
				return 0, nil, err
			}
			r.must = append(r.must, re)
		}
		rules[f[0]] = r
	}
	raw, err = os.ReadFile(filepath.Join(dir, "evidence", "2027-01-01.json"))
	if err != nil {
		return 0, nil, err
	}
	var answers []answer
	if err := json.Unmarshal(raw, &answers); err != nil {
		return 0, nil, err
	}
	scores := make(map[int]budgetScore)
	seen := make(map[string]bool)
	for _, a := range answers {
		r, ok := rules[a.ID]
		id := fmt.Sprint(a.ID, "/", a.Budget)
		if !ok || seen[id] || a.Input <= 0 {
			return 0, nil, fmt.Errorf("invalid or duplicate answer %s", id)
		}
		seen[id] = true
		s := scores[a.Budget]
		s.input += a.Input
		correct, cited := a.Answer != "", false
		for _, re := range r.must {
			correct = correct && re.MatchString(a.Answer)
		}
		for _, g := range r.gold {
			cited = cited || strings.Contains(a.Answer, g)
		}
		if correct {
			s.correct++
		}
		if cited {
			s.cited++
		}
		for _, c := range a.Calls {
			if a.Budget > 0 && c.Name == "kb_search" && c.Tokens > a.Budget {
				s.over++
			}
		}
		scores[a.Budget] = s
	}
	if len(rules) == 0 || len(seen) != len(rules)*len(evidenceBudgets) || len(scores) != len(evidenceBudgets) {
		return 0, nil, fmt.Errorf("%d answers, want %d", len(seen), len(rules)*len(evidenceBudgets))
	}
	base, best := scores[0], 0
	var lines []string
	for _, b := range evidenceBudgets {
		s, ok := scores[b]
		if !ok {
			return 0, nil, fmt.Errorf("no answers for max_tokens %d", b)
		}
		met := b > 0 && s.correct >= base.correct && s.cited >= base.cited && s.input < base.input && s.over == 0
		if met && best == 0 {
			best = b
		}
		lines = append(lines, fmt.Sprintf("      [%s] max_tokens %d: %d correct, %d cited, %d input tokens, %d over the limit",
			map[bool]string{true: "met", false: "not met"}[met], b, s.correct, s.cited, s.input, s.over))
	}
	return best, lines, nil
}
