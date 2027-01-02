//go:build unix

package main

import (
	"os"
	"path/filepath"
	"slices"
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
		{limited, 0, 2, 0},
		{relative, 0, 1, 0},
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
		loose, strict := p.reads(text)
		p.add(path, loose, strict)
	}
	if len(p.strict) != 1 || !p.strict["a"] || len(p.loose) != 3 || p.loose["d"] {
		t.Fatalf("strict %v loose %v", p.strict, p.loose)
	}
	if !p.accepts(1, []string{"a"}) || !p.accepts(3, []string{"a", "b"}) || p.accepts(1, []string{"d"}) || p.accepts(9, []string{"a"}) || p.accepts(0, nil) {
		t.Fatal("wrong judgement")
	}
}

func TestRankScore(t *testing.T) {
	r := result{Questions: []answer{
		{Split: "test", Kind: "error", Rank: 1}, {Split: "test", Kind: "error", Rank: 2}, {Split: "test", Kind: "error", Rank: 3},
		{Split: "test", Kind: "error", Rank: 4}, {Split: "test", Kind: "error"}, {Split: "test", Kind: "natural", Rank: 1}, {Split: "dev", Kind: "error", Rank: 1},
	}}
	if got, want := r.rankScore("error"), (1+0.5+1.0/3)/5; got != want {
		t.Errorf("got %g, want %g", got, want)
	}
	if got := r.rankScore("ko_ko"); got != 0 {
		t.Errorf("no questions: got %g", got)
	}
}

func TestJudgeNone(t *testing.T) {
	q := question{split: "test", kind: "none", query: "zxqvortak"}
	if !judge(q, 0, nil, nil).Hit || judge(q, 2, []string{"a.md", "b.md"}, nil).Hit || judge(q, 0, []string{"a.md"}, nil).Hit {
		t.Fatal("only no result is right")
	}
	ranked := judge(question{kind: "error", gold: []string{"b.md", "c.md"}}, 9, []string{"a.md", "c.md", "b.md"}, nil)
	if ranked.Rank != 2 || !ranked.Hit {
		t.Fatalf("%+v", ranked)
	}
}

func TestCombine(t *testing.T) {
	run := func(indexS float64, rank int, kept bool) result {
		return result{IndexS: indexS, Kept: kept, Questions: []answer{{Rank: rank, Hit: rank > 0}, {Rank: 1, Hit: true}}}
	}
	res := combine([]result{run(16.5, 1, true), run(12.5, 2, true), run(13, 1, true)})
	if res.IndexS != 13 || res.Spread["index_s"] != [2]float64{12.5, 16.5} || res.Runs != 3 || res.Unstable != 1 || !res.Kept || res.Questions[0].Rank != 1 {
		t.Fatalf("%+v", res)
	}
	if combine([]result{run(1, 1, true), run(1, 1, false)}).Kept {
		t.Fatal("one run lost documents")
	}
	if one := combine([]result{run(7, 1, true)}); one.IndexS != 7 || one.Unstable != 0 {
		t.Fatalf("%+v", one)
	}
}

func TestEdits(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{{"rebase", "rebase", 0}, {"rebsae", "rebase", 1}, {"", "abc", 3}, {"설정", "설치", 1}, {"zxqvortak", "zxqvort", 2}, {"kitten", "sitting", 3}} {
		if got := edits([]rune(c.a), []rune(c.b)); got != c.want {
			t.Errorf("%s %s: got %d, want %d", c.a, c.b, got, c.want)
		}
	}
	var words []string
	eachWord("max_conn=10, 설정을 a-b", func(w string) { words = append(words, w) })
	if !slices.Equal(words, []string{"max", "conn", "10", "설정을", "a", "b"}) {
		t.Errorf("%q", words)
	}
}

func TestProblems(t *testing.T) {
	questions := []question{
		{"test", "none", "zxqvortak", []string{"-"}},
		{"test", "none", "ERR_wplomkuj", []string{"-"}},
		{"dev", "none", "configurashun", []string{"-"}},
		{"test", "error", "disk full", []string{"a.md", "gone.md"}},
		{"dev", "error", "old question", []string{"gone.md"}},
	}
	dir := t.TempDir()
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.md", "# Errors\n\nThe configuration reports an error when the disk is full.\n")
	c, err := scan(dir, questions, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := c.problems(questions, false)
	want := []string{
		`"ERR_wplomkuj": "err" is within 3 letters of "an" in the documents`,
		`"configurashun": "configurashun" is within 3 letters of "configuration" in the documents`,
		`"disk full": no document gone.md`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
	if all := c.problems(questions, true); len(all) != len(want)+len(kinds)+4 {
		t.Errorf("a finished set: %q", all)
	}
}
