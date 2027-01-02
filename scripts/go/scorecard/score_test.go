//go:build unix

package main

import (
	"slices"
	"testing"
)

func TestPoints(t *testing.T) {
	count, limited := scoreRow{weight: 10, count: true}, scoreRow{weight: 10, enough: 5}
	for _, c := range []struct {
		row    scoreRow
		values []float64
		want   float64
	}{
		{count, []float64{7, 8, 3}, 10},
		{count, []float64{4, 8, 3}, 5},
		{count, []float64{0, 0, 0}, 10},
		{limited, []float64{4, 0.02}, 10},
		{limited, []float64{10, 2, 50}, 2},
		{scoreRow{weight: 5}, []float64{1.2, 1}, 5},
		{scoreRow{weight: 5}, []float64{2, 1}, 2.5},
	} {
		if got := c.row.points(c.values); got != c.want {
			t.Errorf("%v: %g points, want %g", c.values, got, c.want)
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

func TestOriginals(t *testing.T) {
	got := originals([]string{"c000/a/x.md", "c002/a/x.md", "b/y.md", "c001/b/y.md", "c000/c.md"})
	if want := []string{"a/x.md", "b/y.md", "c.md"}; !slices.Equal(got, want) {
		t.Errorf("originals = %v, want %v", got, want)
	}
}
