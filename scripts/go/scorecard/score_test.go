//go:build unix

package main

import (
	"math"
	"testing"
)

func TestPoints(t *testing.T) {
	share, limited, relative := scoreRow{weight: 10, share: true}, scoreRow{weight: 10, enough: 5}, scoreRow{weight: 5}
	for _, c := range []struct {
		row           scoreRow
		v, best, want float64
	}{
		{share, 0.7, 0, 7},
		{share, 0, 0, 0},
		{limited, 4, 0.02, 10},
		{limited, 10, 2, 5},
		{limited, math.Inf(1), 2, 0},
		{relative, 1.2, 1, 5},
		{relative, 2, 1, 2.5},
	} {
		if got := c.row.points(c.v, c.best); got != c.want {
			t.Errorf("%v: %g points, want %g", c.v, got, c.want)
		}
	}
	total := 0.0
	for _, row := range scoreRows() {
		total += row.weight
	}
	if total != 100 {
		t.Errorf("the weights add up to %g", total)
	}
}

func TestKoreanWord(t *testing.T) {
	w := newKoreanWord("설정")
	for text, want := range map[string]bool{"설정": true, "기본 설정을 바꾼다": true, "설정(config)": true, "재설정": false, "설정값": false} {
		if got := w.re.MatchString(text); got != want {
			t.Errorf("%q: got %v, want %v", text, got, want)
		}
	}
}

func TestPhraseAccepts(t *testing.T) {
	p := newPhrase(`"peer dependencies"`)
	for path, text := range map[string]string{"a": "the peer  dependencies.", "b": "peer-dependencies", "c": "peer dependenciesx", "d": "peer of dependencies"} {
		p.add(path, text)
	}
	if len(p.strict) != 1 || !p.strict["a"] || len(p.loose) != 3 || p.loose["d"] {
		t.Fatalf("strict %v loose %v", p.strict, p.loose)
	}
	if !p.accepts(1, []string{"a"}) || !p.accepts(3, []string{"a", "b"}) || p.accepts(1, []string{"d"}) || p.accepts(9, []string{"a"}) || p.accepts(0, nil) {
		t.Fatal("wrong judgement")
	}
}
