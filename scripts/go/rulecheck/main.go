package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	root := flag.String("root", ".", "repository root directory")
	baselinePath := flag.String("baseline", "scripts/go/rulecheck/baseline.txt", "baseline file path relative to root")
	flag.Parse()

	absRoot, err := filepath.Abs(*root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rulecheck error: resolve root: %v\n", err)
		os.Exit(2)
	}

	bPath := *baselinePath
	if !filepath.IsAbs(bPath) {
		bPath = filepath.Join(absRoot, bPath)
	}
	rawBaseline, err := os.ReadFile(bPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rulecheck error: read baseline: %v\n", err)
		os.Exit(2)
	}
	baseline, err := ParseBaseline(string(rawBaseline))
	if err != nil {
		fmt.Fprintf(os.Stderr, "rulecheck error: %v\n", err)
		os.Exit(2)
	}

	violations, err := CheckRepo(absRoot)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rulecheck error: %v\n", err)
		os.Exit(2)
	}

	extra, stale := CompareBaseline(violations, baseline)
	if len(extra) > 0 || len(stale) > 0 {
		for _, v := range extra {
			fmt.Fprintf(os.Stderr, "VIOLATION: %s\n", v.String())
		}
		for _, s := range stale {
			fmt.Fprintf(os.Stderr, "STALE BASELINE: %s\n", s)
		}
		os.Exit(1)
	}

	fmt.Printf("rulecheck passed (%d rules checked, 0 violations)\n", len(AllRules))
}
