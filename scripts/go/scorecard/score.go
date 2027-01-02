//go:build unix

package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
)

// scoreRow is one line of the scorecard.
type scoreRow struct {
	name   string
	weight float64
	value  func(r result) float64
	// A share is scored as it is. Of other values less is better: up to enough
	// they get all points, above it enough/value of them. Without enough, the
	// limit is 1.2 times the best engine, and best/value counts above it.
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
	weights := map[string]float64{"identifier": 6, "error": 6, "natural": 8, "ko_en": 7, "ko_ko": 8, "typo": 4, "phrase": 5}
	for _, k := range kinds {
		rows = append(rows, scoreRow{name: k, weight: weights[k], share: true, value: share(k)})
	}
	return append(rows,
		scoreRow{name: "recall", weight: 4, share: true, value: func(r result) float64 { v, _ := r.recall(); return v }},
		scoreRow{name: "precision", weight: 2, share: true, value: func(r result) float64 { _, v := r.recall(); return v }},
		scoreRow{name: "keyword_p95_ms", weight: 5, enough: 100, value: func(r result) float64 { return r.KeywordP95 }},
		scoreRow{name: "phrase_p95_ms", weight: 5, enough: 100, value: func(r result) float64 { return r.PhraseP95 }},
		scoreRow{name: "busy_p95_ms", weight: 7, enough: 100, value: func(r result) float64 { return r.BusyP95 }},
		scoreRow{name: "large_p95_ms", weight: 5, enough: 100, value: func(r result) float64 { return r.LargeP95 }},
		scoreRow{name: "update_s", weight: 3, enough: 5, value: func(r result) float64 { return r.UpdateS }},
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
	case math.IsInf(v, 1):
		return 0
	case row.share:
		return row.weight * v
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
	large := map[string]float64{}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		var r result
		if err := json.Unmarshal(raw, &r); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		if r.Large {
			large[r.Engine] = r.KeywordP95
		} else {
			results = append(results, r)
		}
	}
	head, line := "| 항목 | 배점 |", "|---|---:|"
	for i := range results {
		r := &results[i]
		// Not measured, or stopped at the memory limit.
		r.LargeP95 = math.Inf(1)
		if v, ok := large[r.Engine]; ok {
			r.LargeP95 = v
		}
		head += " " + r.Engine + " |"
		line += "---:|"
	}
	fmt.Println(head + "\n" + line)
	totals := make([]float64, len(results))
	for _, row := range scoreRows() {
		best := math.Inf(1)
		for _, r := range results {
			best = min(best, row.value(r))
		}
		fmt.Printf("| %s | %g |", row.name, row.weight)
		for i, r := range results {
			v := row.value(r)
			got := row.points(v, best)
			totals[i] += got
			switch {
			case math.IsInf(v, 1):
				fmt.Printf(" 실패 (0) |")
			case row.share:
				fmt.Printf(" %.0f%% (%.1f) |", v*100, got)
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
	return nil
}
