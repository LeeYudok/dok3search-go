package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// TestConfigMeasurement is opt-in. The in-process index needs no server or port.
func TestConfigMeasurement(t *testing.T) {
	if os.Getenv("CONFIG_EVAL") != "1" {
		t.Skip("set CONFIG_EVAL=1 to measure")
	}
	lookup := func(name string) string {
		f, err := exec.LookPath(name)
		if err != nil {
			t.Skip(name + " unavailable")
		}
		return f
	}
	parsers := configParsers{lookup("jq"), lookup("yq")}
	fd, rg := lookup("fd"), lookup("rg")
	dir := t.TempDir()
	rows := fixtures(t)
	svc := configService(rows)
	p := domain.AnonymousPublic()
	for _, row := range rows {
		if err := os.WriteFile(filepath.Join(dir, row.File), []byte(row.Body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(file string, args ...string) []string {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, file, args...)
		cmd.Dir = dir
		cmd.Env = []string{}
		var out configOutput
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		return strings.Fields(out.buf.String())
	}
	var path []json.RawMessage
	if err := json.Unmarshal([]byte(portSegments), &path); err != nil {
		t.Fatal(err)
	}
	type sample struct {
		Method     string            `json:"method"`
		Search     int64             `json:"search_ns"`
		Fetch      int64             `json:"fetch_ns"`
		Extract    int64             `json:"extract_ns"`
		Candidates []string          `json:"candidates"`
		Status     map[string]string `json:"status"`
		TP, FP, FN int
	}
	var samples []sample
	for range 5 {
		for _, method := range []string{"string", "fd_rg", "index"} {
			r := sample{Method: method, Candidates: []string{}, Status: map[string]string{}}
			start := time.Now()
			switch method {
			case "string":
				r.Candidates = run(rg, "-l", "port", ".")
			case "fd_rg":
				files := run(fd, "-e", "json", "-e", "yml", "-e", "yaml")
				if len(files) == 0 {
					t.Fatal("no files")
				}
				r.Candidates = run(rg, append([]string{"-l", "port"}, files...)...)
			case "index":
				no := false
				resp, err := svc.Search(p, domain.SearchRequest{Query: "port", Limit: 100, IncludeSnippets: &no})
				if err != nil {
					t.Fatal(err)
				}
				for _, hit := range resp.Hits {
					r.Candidates = append(r.Candidates, strings.TrimPrefix(hit.DocumentID, "id-"))
				}
			}
			r.Search = time.Since(start).Nanoseconds()
			for i, file := range r.Candidates {
				r.Candidates[i] = strings.TrimPrefix(file, "./")
			}
			sort.Strings(r.Candidates)
			for _, file := range r.Candidates {
				if method == "string" {
					r.Status[file] = "match"
					continue
				}
				start = time.Now()
				var body string
				if method == "index" {
					doc, err := svc.GetDocument(p, "id-"+file)
					if err != nil {
						t.Fatal(err)
					}
					body = doc.Body
				} else {
					b, err := os.ReadFile(filepath.Join(dir, file))
					if err != nil {
						t.Fatal(err)
					}
					body = string(b)
				}
				r.Fetch += time.Since(start).Nanoseconds()
				start = time.Now()
				result := parsers.extract(filepath.Ext(file), body, path)
				r.Extract += time.Since(start).Nanoseconds()
				if strings.Contains(string(rawJSON(result)), "CANARY") {
					t.Fatal("sensitive output")
				}
				r.Status[file] = result.Status
			}
			for _, row := range rows {
				status := r.Status[row.File]
				predicted := status == "match" || status == "value" || status == "null"
				active := row.Status == "value" || row.Status == "null"
				switch {
				case predicted && active:
					r.TP++
				case predicted:
					r.FP++
				case active:
					r.FN++
				}
			}
			if method != "string" && (r.TP != 4 || r.FP != 0 || r.FN != 0) {
				t.Errorf("%s TP=%d FP=%d FN=%d", method, r.TP, r.FP, r.FN)
			}
			samples = append(samples, r)
		}
	}
	data, err := json.MarshalIndent(map[string]any{"go": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH, "samples": samples}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile("../../eval/config/results.json", append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
}
