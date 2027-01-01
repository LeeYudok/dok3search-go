//go:build unix

package main

import (
	"encoding/json"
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

func TestASCIIJSON(t *testing.T) {
	const text = "한글 😀 <a> \\u00e9 é"
	raw, err := json.Marshal(text)
	if err != nil {
		t.Fatal(err)
	}
	escaped := asciiJSON(raw)
	for _, b := range escaped {
		if b >= 0x80 {
			t.Fatalf("not ASCII: %s", escaped)
		}
	}
	var got string
	if err := json.Unmarshal(escaped, &got); err != nil || got != text {
		t.Fatalf("got %q, %v", got, err)
	}
}
