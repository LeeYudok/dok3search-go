package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

const evalDir = "../../../eval"

// The committed evidence must justify the current defaults.
func TestCommittedEvidence(t *testing.T) {
	for _, tp := range topics {
		ev, err := load(evalDir, tp)
		if err != nil {
			t.Fatalf("%s: %v", tp.name, err)
		}
		if ok, lines := decide(tp, ev); !ok {
			t.Errorf("%v", lines)
		}
		tp.defaultOn = !tp.defaultOn
		if ok, _ := decide(tp, ev); ok {
			t.Errorf("%s: the opposite default must fail", tp.name)
		}
	}
}

// Every damaged measurement must be rejected or flip a criterion.
func TestGateDetectsMutations(t *testing.T) {
	scope, rewrite, fusion, model := topics[0], topics[1], topics[2], topics[3]
	edit := func(kind, arm string, change func(*measurement)) func([]measurement) []measurement {
		return func(ms []measurement) []measurement {
			for i := range ms {
				if ms[i].Kind == kind && ms[i].Arm == arm {
					change(&ms[i])
					break
				}
			}
			return ms
		}
	}
	cases := []struct {
		name   string
		topic  topic
		index  int // criterion that must change; -1: load must fail
		mutate func([]measurement) []measurement
	}{
		{"scope loses a hit", scope, 0, edit("common", "auto", func(m *measurement) { m.Top = nil })},
		{"other version appears", scope, 1, edit("absent", "auto", func(m *measurement) { m.Top, m.Total = []string{"java99/x.md"}, 1 })},
		{"unscoped result changes", scope, 2, edit("noscope", "auto", func(m *measurement) { m.Total++ })},
		{"default differs from auto", scope, 3, edit("common", "default", func(m *measurement) { m.Total++ })},
		{"human terms change", rewrite, 2, edit("ident", "human+auto", func(m *measurement) { m.Total++ })},
		{"rrf loses a hit", fusion, 0, edit("identifier", "rrf", func(m *measurement) { m.Top = nil })},
		{"rrf slows down", fusion, 2, func(ms []measurement) []measurement {
			for i := range ms {
				if ms[i].Arm == "rrf" {
					ms[i].Millis = []float64{1e6}
				}
			}
			return ms
		}},
		{"fusion result removed", fusion, -1, func(ms []measurement) []measurement { return ms[1:] }},
		{"model finds nothing", model, 0, func(ms []measurement) []measurement {
			for i := range ms {
				if ms[i].Arm == "model/semantic" {
					ms[i].Top = nil
				}
			}
			return ms
		}},
		{"new queries not timed", model, 2, func(ms []measurement) []measurement {
			for i := range ms {
				ms[i].First = 0
			}
			return ms
		}},
		{"result removed", scope, -1, func(ms []measurement) []measurement { return ms[1:] }},
		{"result duplicated", scope, -1, func(ms []measurement) []measurement { return append(ms[1:], ms[1]) }},
		{"question swapped", rewrite, -1, edit("ident", "auto", func(m *measurement) { m.Query += "?" })},
		{"no timing", rewrite, -1, edit("ident", "auto", func(m *measurement) { m.Millis = nil })},
		{"empty file", rewrite, -1, func([]measurement) []measurement { return nil }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, filepath.FromSlash(c.topic.file))
			src := filepath.Join(evalDir, filepath.FromSlash(c.topic.file))
			raw, err := os.ReadFile(src)
			if err != nil {
				t.Fatal(err)
			}
			questions, err := os.ReadFile(questionFile(evalDir, c.topic))
			if err != nil {
				t.Fatal(err)
			}
			var ms []measurement
			if err := json.Unmarshal(raw, &ms); err != nil {
				t.Fatal(err)
			}
			raw, err = json.Marshal(c.mutate(ms))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			qf := questionFile(dir, c.topic)
			if err := os.MkdirAll(filepath.Dir(qf), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(qf, questions, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			ev, err := load(dir, c.topic)
			if c.index < 0 {
				if err == nil {
					t.Fatal("damaged evidence was accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.topic.judge(ev)[c.index].pass {
				t.Fatal("mutation was not detected")
			}
		})
	}
}

func TestBudgetGate(t *testing.T) {
	best, lines, err := judgeBudgets(evalDir)
	if err != nil || best != recommendedTokens {
		t.Fatalf("supports %d, %v\n%v", best, err, lines)
	}
	questions, err := os.ReadFile(filepath.Join(evalDir, "evidence", "questions.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(evalDir, "evidence", "2027-01-01.json"))
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func([]answer) []answer{
		"wrong answer": func(as []answer) []answer {
			for i := range as {
				if as[i].Budget == recommendedTokens {
					as[i].Answer = "?"
					break
				}
			}
			return as
		},
		"over the limit": func(as []answer) []answer {
			for i := range as {
				if as[i].Budget == recommendedTokens {
					as[i].Calls[0].Name, as[i].Calls[0].Tokens = "kb_search", recommendedTokens+1
				}
			}
			return as
		},
		"answer removed": func(as []answer) []answer { return as[1:] },
	} {
		var as []answer
		if err := json.Unmarshal(raw, &as); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "evidence"), 0o755); err != nil {
			t.Fatal(err)
		}
		changed, err := json.Marshal(change(as))
		if err != nil {
			t.Fatal(err)
		}
		for file, data := range map[string][]byte{"questions.tsv": questions, "2027-01-01.json": changed} {
			if err := os.WriteFile(filepath.Join(dir, "evidence", file), data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if best, _, err := judgeBudgets(dir); err == nil && best == recommendedTokens {
			t.Errorf("%s was not detected", name)
		}
	}
}
