// Run from the repository root. Write only relative corpus labels and timings.
package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/index"
	"github.com/LeeYudok/dok3search-go/internal/search"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}

type corpus struct {
	lang, call string
	docs       []domain.Document
	truth      []search.CallSite
}

func load(lang string) corpus {
	c := corpus{lang: lang, call: "os.ReadFile"}
	patterns := []string{"internal/storage/*.go", "internal/index/*.go", "internal/parser/*.go"}
	var labels map[string][][2]int
	if lang == "java" {
		c.call = "client.send"
		patterns = []string{"eval/ast-grep/java/*.java"}
		data, e := os.ReadFile("eval/ast-grep/labels.json")
		check(e)
		check(json.Unmarshal(data, &labels))
	}
	for _, pattern := range patterns {
		paths, e := filepath.Glob(pattern)
		check(e)
		if len(paths) == 0 {
			panic(pattern)
		}
		for _, path := range paths {
			data, e := os.ReadFile(path)
			check(e)
			file := filepath.ToSlash(path)
			c.docs = append(c.docs, domain.Document{ID: file, Title: filepath.Base(file), SamplePath: &file, Language: lang, Body: string(data), AclScope: domain.PublicScope()})
			if lang == "java" {
				name := filepath.Base(path)
				points, ok := labels[name]
				if !ok {
					panic(name)
				}
				delete(labels, name)
				for _, pt := range points {
					c.truth = append(c.truth, search.CallSite{File: file, Line: pt[0], Column: pt[1]})
				}
				continue
			}
			fs := token.NewFileSet()
			f, e := parser.ParseFile(fs, file, data, parser.SkipObjectResolution)
			check(e)
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				id, ok := sel.X.(*ast.Ident)
				if ok && id.Name+"."+sel.Sel.Name == c.call {
					pos := fs.PositionFor(id.Pos(), false)
					c.truth = append(c.truth, search.CallSite{File: file, Line: pos.Line, Column: pos.Column})
				}
				return true
			})
		}
	}
	if len(labels) > 0 || len(c.truth) == 0 {
		panic("incomplete labels")
	}
	return c
}

func (c corpus) keyword() search.CallResult {
	r := search.CallResult{Status: "ok", Candidates: len(c.docs), Sites: []search.CallSite{}}
	for _, d := range c.docs {
		for offset := 0; ; {
			n := strings.Index(d.Body[offset:], c.call)
			if n < 0 {
				break
			}
			offset += n
			prefix := d.Body[:offset]
			r.Sites = append(r.Sites, search.CallSite{File: d.ID, Line: 1 + strings.Count(prefix, "\n"), Column: offset - strings.LastIndex(prefix, "\n"), Text: c.call})
			offset += len(c.call)
		}
	}
	return r
}

type score struct {
	Truth, Found, FalsePositives, Misses []string
}

func keys(sites []search.CallSite, positions bool) []string {
	set := map[string]bool{}
	for _, s := range sites {
		k := s.File
		if positions {
			k += fmt.Sprintf(":%d:%d", s.Line, s.Column)
		}
		set[k] = true
	}
	return append([]string{}, slices.Sorted(maps.Keys(set))...)
}

func compare(truth, found []search.CallSite, positions bool) score {
	s := score{keys(truth, positions), keys(found, positions), []string{}, []string{}}
	for _, v := range s.Found {
		if !slices.Contains(s.Truth, v) {
			s.FalsePositives = append(s.FalsePositives, v)
		}
	}
	for _, v := range s.Truth {
		if !slices.Contains(s.Found, v) {
			s.Misses = append(s.Misses, v)
		}
	}
	return s
}

type row struct {
	Language, Call, Method string
	Documents, Candidates  int
	Files, Positions       score
	SamplesUS              []int64
	MedianUS               float64
	P95US                  int64
}

func measure(c corpus) []row {
	idx := index.NewInMemory("eval", analyzer.NewBuiltinEngine())
	var all []domain.SearchHit
	for _, d := range c.docs {
		idx.UpsertDocument(d)
		all = append(all, domain.SearchHit{DocumentID: d.ID})
	}
	idx.Commit(nil)
	svc := search.NewService(idx, storage.NewInMemoryStore(c.docs))
	svc.ASTGrepPath = os.Getenv("DOK3_AST_GREP_PATH")
	p := domain.AnonymousPublic()
	_, method, _ := strings.Cut(c.call, ".")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var result search.CallResult
		switch r.URL.Path {
		case "/keyword":
			result = c.keyword()
		case "/ast":
			result = svc.FilterCalls(p, all, c.call, &c.lang)
		case "/index+ast":
			resp, e := svc.Search(p, domain.SearchRequest{Query: method, Limit: 100})
			check(e)
			result = svc.FilterCalls(p, resp.Hits, c.call, &c.lang)
		}
		check(json.NewEncoder(w).Encode(result))
	}))
	defer server.Close()
	client := server.Client()
	client.Timeout = 5 * time.Second
	var rows []row
	for _, name := range []string{"keyword", "ast", "index+ast"} {
		row := row{Language: c.lang, Call: c.call, Method: name, Documents: len(c.docs)}
		for i := 0; i < 20; i++ {
			start := time.Now()
			resp, e := client.Get(server.URL + "/" + name)
			check(e)
			var r search.CallResult
			check(json.NewDecoder(resp.Body).Decode(&r))
			check(resp.Body.Close())
			row.SamplesUS = append(row.SamplesUS, time.Since(start).Microseconds())
			if r.Status != "ok" {
				panic(r.Status)
			}
			if i > 0 && (row.Candidates != r.Candidates || !slices.Equal(row.Positions.Found, keys(r.Sites, true))) {
				panic("unstable results")
			}
			row.Candidates = r.Candidates
			row.Files = compare(c.truth, r.Sites, false)
			row.Positions = compare(c.truth, r.Sites, true)
		}
		times := slices.Sorted(slices.Values(row.SamplesUS))
		row.MedianUS = float64(times[9]+times[10]) / 2
		row.P95US = times[18]
		rows = append(rows, row)
	}
	return rows
}

func main() {
	java, golang := load("java"), load("go")
	dir, e := os.MkdirTemp("", "calls-")
	check(e)
	defer os.RemoveAll(dir)
	wd, e := os.Getwd()
	check(e)
	check(os.Chdir(dir))
	defer os.Chdir(wd)
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	check(enc.Encode(struct {
		OS, Arch, Go string
		Rows         []row
	}{runtime.GOOS, runtime.GOARCH, runtime.Version(), append(measure(java), measure(golang)...)}))
}
