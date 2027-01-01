package analyzer

import (
	"slices"
	"testing"
)

func TestEnglishForms(t *testing.T) {
	for _, c := range [][2]string{
		{"directories", "directory"}, {"directory", "directories"}, {"running", "run"}, {"run", ""}, {"caches", "cache"},
		{"cache", "caching"}, {"limited", "limit"}, {"stopping", "stop"}, {"boxes", "box"}, {"process", "processes"},
		{"status", ""}, {"utf8", ""}, {"세션들", ""},
	} {
		forms := EnglishForms(c[0])
		if c[1] != "" && !slices.Contains(forms, c[1]) {
			t.Errorf("%s: %v lacks %s", c[0], forms, c[1])
		}
		if slices.Contains(forms, c[0]) {
			t.Errorf("%s is among its own forms %v", c[0], forms)
		}
	}
	for _, w := range []string{"run", "utf8", "세션들"} {
		if f := EnglishForms(w); len(f) != 0 {
			t.Errorf("%s: got %v, want none", w, f)
		}
	}
}
