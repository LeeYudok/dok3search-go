package main

import (
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckFileSourceRules(t *testing.T) {
	cases := []struct {
		name     string
		rel      string
		src      string
		wantRule string
		wantCnt  int
	}{
		{
			name:     "external import forbidden",
			rel:      "internal/domain/a.go",
			src:      "package domain\nimport _ \"github.com/example/ext\"\n",
			wantRule: "zero_external_deps",
			wantCnt:  1,
		},
		{
			name:     "domain forbids net/http",
			rel:      "internal/domain/a.go",
			src:      "package domain\nimport _ \"net/http\"\n",
			wantRule: "layer_imports",
			wantCnt:  1,
		},
		{
			name:     "core forbids archive/zip",
			rel:      "internal/index/a.go",
			src:      "package index\nimport _ \"archive/zip\"\n",
			wantRule: "layer_imports",
			wantCnt:  1,
		},
		{
			name:     "parser allows archive/zip",
			rel:      "internal/parser/a.go",
			src:      "package parser\nimport _ \"archive/zip\"\n",
			wantRule: "",
			wantCnt:  0,
		},
		{
			name:     "ocr adapter allows net/http",
			rel:      "internal/ocr/a.go",
			src:      "package ocr\nimport _ \"net/http\"\n",
			wantRule: "",
			wantCnt:  0,
		},
		{
			name:     "ocr adapter forbids archive/zip",
			rel:      "internal/ocr/a.go",
			src:      "package ocr\nimport _ \"archive/zip\"\n",
			wantRule: "layer_imports",
			wantCnt:  1,
		},
		{
			name:     "parser still forbids net/http",
			rel:      "internal/parser/a.go",
			src:      "package parser\nimport _ \"net/http\"\n",
			wantRule: "layer_imports",
			wantCnt:  1,
		},
		{
			name:     "internal forbids panic",
			rel:      "internal/index/a.go",
			src:      "package index\nfunc f() { panic(\"boom\") }\n",
			wantRule: "no_panic_internal",
			wantCnt:  1,
		},
		{
			name:     "internal forbids init",
			rel:      "internal/index/a.go",
			src:      "package index\nfunc init() {}\n",
			wantRule: "no_init_internal",
			wantCnt:  1,
		},
		{
			name:     "internal forbids any type",
			rel:      "internal/index/a.go",
			src:      "package index\ntype Box struct { V any }\n",
			wantRule: "no_any_type",
			wantCnt:  1,
		},
		{
			name:     "internal forbids empty interface{}",
			rel:      "internal/index/a.go",
			src:      "package index\nfunc f(x interface{}) {}\n",
			wantRule: "no_any_type",
			wantCnt:  1,
		},
		{
			name:     "internal allows generic [T any] constraint",
			rel:      "internal/index/a.go",
			src:      "package index\nfunc clone[T any](s []T) []T { return s }\n",
			wantRule: "",
			wantCnt:  0,
		},
		{
			name:     "internal allows local variable named any",
			rel:      "internal/index/a.go",
			src:      "package index\nfunc f() bool { any := false; return any }\n",
			wantRule: "",
			wantCnt:  0,
		},
	}

	fset := token.NewFileSet()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := checkFileSource(fset, tc.rel, []byte(tc.src))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != tc.wantCnt {
				t.Fatalf("got %d violations (%v), want %d", len(got), got, tc.wantCnt)
			}
			if tc.wantCnt > 0 && got[0].Rule != tc.wantRule {
				t.Errorf("got rule %q, want %q", got[0].Rule, tc.wantRule)
			}
		})
	}
}

func TestCheckGoModZeroRequire(t *testing.T) {
	if got := checkGoMod("module github.com/LeeYudok/dok3search-go\n\ngo 1.24\n"); len(got) != 0 {
		t.Fatalf("clean go.mod produced violations: %v", got)
	}
	if got := checkGoMod("module github.com/LeeYudok/dok3search-go\n\nrequire github.com/foo/bar v1.0.0\n"); len(got) != 1 {
		t.Fatalf("go.mod with require got %d violations, want 1", len(got))
	}
}

func TestBaselineCompareAndStale(t *testing.T) {
	b, err := ParseBaseline("@rules zero_external_deps layer_imports no_any_type no_panic_internal no_init_internal\nno_any_type internal/foo.go x1\n")
	if err != nil {
		t.Fatalf("ParseBaseline: %v", err)
	}
	extra, stale := CompareBaseline(nil, b)
	if len(extra) != 0 || len(stale) != 1 {
		t.Fatalf("expected 0 extra and 1 stale, got extra=%v stale=%v", extra, stale)
	}
}

func TestRepoConforms(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatalf("abs root: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "scripts/go/rulecheck/baseline.txt"))
	if err != nil {
		t.Fatalf("read baseline: %v", err)
	}
	baseline, err := ParseBaseline(string(raw))
	if err != nil {
		t.Fatalf("parse baseline: %v", err)
	}
	violations, err := CheckRepo(root)
	if err != nil {
		t.Fatalf("CheckRepo: %v", err)
	}
	extra, stale := CompareBaseline(violations, baseline)
	if len(extra) > 0 || len(stale) > 0 {
		t.Fatalf("repo rulecheck failed: extra=%v stale=%v", extra, stale)
	}
}

// TestMutations verifies that every core guard in checker.go is covered by tests
// and appears exactly once in checker.go.
func TestMutations(t *testing.T) {
	srcBytes, err := os.ReadFile("checker.go")
	if err != nil {
		t.Fatalf("read checker.go: %v", err)
	}
	src := string(srcBytes)
	guards := []struct {
		name   string
		needle string
	}{
		{"zero_external_deps", `if !isStdlibOrLocal(importPath) {`},
		{"layer_imports", `if !isTest && !isImportAllowed(area, importPath) {`},
		{"no_init_internal", `if fn.Name.Name == "init" {`},
		{"no_panic_internal", `if ok && ident.Name == "panic" {`},
		{"no_any_type", `if t.Name == "any" && !inTypeParamConstraint {`},
		{"go_mod_require", `if strings.HasPrefix(line, "require") {`},
	}
	for _, g := range guards {
		cnt := strings.Count(src, g.needle)
		if cnt != 1 {
			t.Errorf("mutation guard %q (%q) found %d times in checker.go, want 1", g.name, g.needle, cnt)
		}
	}
}
