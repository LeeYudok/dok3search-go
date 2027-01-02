//go:build unix

package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
)

// scoreRow is one line of the scorecard.
type scoreRow struct {
	name   string
	weight float64
	value  func(r result) float64
	// A share is scored as it is. Of other values less is better: up to enough
	// they get all points, above it enough/value of them. Without enough, the
	// limit is 1.2 times the best engine, and best/value counts above it. A value
	// of 0 was not measured and gets no points.
	share  bool
	enough float64
}

func scoreRows() []scoreRow {
	share := func(kind string) func(r result) float64 {
		return func(r result) float64 {
			hits, asked := r.correct("test", kind)
			return float64(hits) / float64(max(asked, 1))
		}
	}
	var rows []scoreRow
	for _, k := range kinds {
		row := scoreRow{name: k.name, weight: k.weight, share: true, value: share(k.name)}
		if k.ranked {
			row.value = func(r result) float64 { return r.rankScore(k.name) }
		}
		rows = append(rows, row)
	}
	return append(rows,
		scoreRow{name: "recall", weight: 4, share: true, value: func(r result) float64 { v, _ := r.recall(); return v }},
		scoreRow{name: "precision", weight: 2, share: true, value: func(r result) float64 { _, v := r.recall(); return v }},
		scoreRow{name: "keyword_p95_ms", weight: 4, enough: 10, value: func(r result) float64 { return r.KeywordP95 }},
		scoreRow{name: "phrase_p95_ms", weight: 3, enough: 10, value: func(r result) float64 { return r.PhraseP95 }},
		scoreRow{name: "busy_p95_ms", weight: 6, enough: 20, value: func(r result) float64 { return r.BusyP95 }},
		scoreRow{name: "update_s", weight: 3, enough: 1, value: func(r result) float64 { return r.UpdateS }},
		scoreRow{name: "index_peak_gb", weight: 5, value: func(r result) float64 { return r.IndexPeakGB }},
		scoreRow{name: "index_s", weight: 5, value: func(r result) float64 { return r.IndexS }},
		scoreRow{name: "disk_gb", weight: 5, value: func(r result) float64 { return r.DiskGB }},
		scoreRow{name: "restart_s", weight: 5, enough: 10, value: func(r result) float64 { return r.RestartS }},
		scoreRow{name: "kept", weight: 5, share: true, value: func(r result) float64 {
			if r.Kept {
				return 1
			}
			return 0
		}},
	)
}

// points scores a value; best is the best value of all engines.
func (row scoreRow) points(v, best float64) float64 {
	switch {
	case row.share:
		return row.weight * v
	case v <= 0:
		return 0
	case row.enough > 0:
		return row.weight * min(1, row.enough/v)
	case v <= best*1.2:
		return row.weight
	}
	return row.weight * best / v
}

func score(paths []string) error {
	if len(paths) == 0 {
		return fmt.Errorf("score needs result files")
	}
	var results []result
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
	}
	head, line := "| 항목 | 배점 |", "|---|---:|"
	for _, r := range results {
		head += " " + r.Engine + " |"
		line += "---:|"
	}
	fmt.Println(head + "\n" + line)
	totals := make([]float64, len(results))
	for _, row := range scoreRows() {
		best := math.Inf(1)
		for _, r := range results {
			if v := row.value(r); v > 0 {
				best = min(best, v)
			}
		}
		fmt.Printf("| %s | %g |", row.name, row.weight)
		for i, r := range results {
			v := row.value(r)
			got := row.points(v, best)
			totals[i] += got
			switch {
			case row.share:
				fmt.Printf(" %.0f%% (%.1f) |", v*100, got)
			case v <= 0:
				fmt.Print(" 실패 (0) |")
			default:
				fmt.Printf(" %g (%.1f) |", v, got)
			}
		}
		fmt.Println()
	}
	fmt.Print("| 합계 | 100 |")
	for _, t := range totals {
		fmt.Printf(" %.1f |", t)
	}
	fmt.Println()

	// The smallest and the largest value of the runs.
	fmt.Println("\n" + strings.Replace(head, "| 항목 | 배점 |", "| 가장 작은 값~큰 값 | |", 1) + "\n" + line)
	for _, v := range timed {
		fmt.Printf("| %s | |", v.name)
		for _, r := range results {
			fmt.Printf(" %g~%g |", r.Spread[v.name][0], r.Spread[v.name][1])
		}
		fmt.Println()
	}
	fmt.Print("| 측정 횟수 | |")
	for _, r := range results {
		fmt.Printf(" %d |", max(r.Runs, 1))
	}
	fmt.Print("\n| 판정이 달라진 질문 | |")
	for _, r := range results {
		fmt.Printf(" %d |", r.Unstable)
	}
	fmt.Println()
	for _, r := range results {
		if r.Failed != "" {
			fmt.Printf("\n%s 실패: %.300s\n", r.Engine, r.Failed)
		}
	}
	return nil
}
