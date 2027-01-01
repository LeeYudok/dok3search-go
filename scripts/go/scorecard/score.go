//go:build unix

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
)

// scoreRow is one line of the scorecard.
type scoreRow struct {
	name   string
	weight float64
	value  func(r result) float64
	// enough is a value that is good whatever the others reach; more is better
	// only for the numbers of correct answers.
	enough float64
	count  bool
}

func scoreRows() []scoreRow {
	var rows []scoreRow
	for _, k := range kinds {
		rows = append(rows, scoreRow{name: k, weight: 10, count: true, value: func(r result) float64 { return float64(r.correct("test", k)) }})
	}
	return append(rows,
		scoreRow{name: "keyword_p95_ms", weight: 10, enough: 100, value: func(r result) float64 { return r.KeywordP95 }},
		scoreRow{name: "phrase_p95_ms", weight: 10, enough: 100, value: func(r result) float64 { return r.PhraseP95 }},
		scoreRow{name: "update_s", weight: 10, enough: 5, value: func(r result) float64 { return r.UpdateS }},
		scoreRow{name: "index_peak_gb", weight: 10, value: func(r result) float64 { return r.IndexPeakGB }},
		scoreRow{name: "index_s", weight: 5, value: func(r result) float64 { return r.IndexS }},
		scoreRow{name: "disk_gb", weight: 5, value: func(r result) float64 { return r.DiskGB }},
	)
}

// points compares mine, the first value, with the best of the others.
func (row scoreRow) points(values []float64) float64 {
	mine, others := values[0], values[1:]
	if row.count {
		if best := slices.Max(others); mine < best-1 {
			return row.weight * mine / best
		}
		return row.weight
	}
	if best := slices.Min(others); mine > max(row.enough, best*1.2) {
		return row.weight * best / mine
	}
	return row.weight
}

func score(paths []string) error {
	if len(paths) < 2 {
		return fmt.Errorf("score needs the result of dok3 and of at least one other engine")
	}
	var results []result
	head, line := "| 항목 | 배점 |", "|---|---:|"
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		var r result
		if err := json.Unmarshal(raw, &r); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		results = append(results, r)
		head += " " + r.Engine + " |"
		line += "---:|"
	}
	fmt.Println(head + " 점수 |\n" + line + "---:|")
	total := 0.0
	for _, row := range scoreRows() {
		var values []float64
		cells := ""
		for _, r := range results {
			v := row.value(r)
			values = append(values, v)
			cells += fmt.Sprintf(" %g |", v)
		}
		got := row.points(values)
		total += got
		fmt.Printf("| %s | %g |%s %.1f |\n", row.name, row.weight, cells, got)
	}
	fmt.Printf("| 합계 | 100 |%s %.1f |\n", strings.Repeat(" |", len(results)), total)
	return nil
}
