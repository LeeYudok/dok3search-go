package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"

	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/api"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

type liveFixture struct {
	Query                    string
	Before, Write, Expected  map[string]string
	Move, Removed, Forbidden []string
	Delete                   string
}

type liveSample struct {
	Run                                                 int
	Mode, Phase                                         string
	LatencyUS, ElapsedUS                                int64
	Missing, Duplicates, Deleted, Forbidden, Unexpected int
	Hits                                                []string
}

func liveHTTP(t *testing.T, a *adminRuntime) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(api.NewHandler(api.Config{Search: a.svc}))
	t.Cleanup(srv.Close)
	return srv
}

func measureLive(t *testing.T, srv *httptest.Server, f liveFixture, run int, mode, phase string, changed time.Time) liveSample {
	t.Helper()
	req, _ := json.Marshal(domain.SearchRequest{Query: f.Query, Live: mode != "index"})
	start := time.Now()
	res, err := srv.Client().Post(srv.URL+"/api/v1/search", "application/json", bytes.NewReader(req))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var got domain.SearchResponse
	if err := json.NewDecoder(res.Body).Decode(&got); err != nil || res.StatusCode != 200 {
		t.Fatal(res.StatusCode, err)
	}
	end := time.Now()
	row := liveSample{Run: run, Mode: mode, Phase: phase, LatencyUS: end.Sub(start).Microseconds(), ElapsedUS: end.Sub(changed).Microseconds(), Hits: []string{}}
	if mode != "index" && got.LiveStatus != "ok" {
		t.Fatalf("%s status %q", mode, got.LiveStatus)
	}
	seen := map[string]bool{}
	for _, hit := range got.Hits {
		path := strings.SplitN(hit.DocumentID, ":", 2)[1]
		row.Hits = append(row.Hits, path+"/"+hit.Origin+"/"+hit.State)
		if seen[path] {
			row.Duplicates++
		}
		seen[path] = true
		if slices.Contains(f.Removed, path) {
			row.Deleted++
		}
		if slices.Contains(f.Forbidden, filepath.Base(path)) {
			row.Forbidden++
		}
		want, ok := f.Expected[path]
		if !ok {
			row.Unexpected++
			continue
		}
		if mode == "combined" {
			if phase == "after" {
				want = "current"
			}
			origin := "live"
			if want == "current" {
				origin = "index"
			}
			if hit.State != want || hit.Origin != origin {
				t.Errorf("state %v", row)
			}
		}
	}
	for path := range f.Expected {
		if !seen[path] {
			row.Missing++
		}
	}
	if row.Forbidden > 0 || got.TotalHits != len(row.Hits) || got.TotalUnfilteredHits != len(row.Hits) || ((mode != "index" || phase == "after") && row.Missing+row.Duplicates+row.Unexpected > 0) {
		t.Errorf("unexpected result %+v counts %d/%d", row, got.TotalHits, got.TotalUnfilteredHits)
	}
	return row
}

func liveTrial(t *testing.T, cfg ServerConfig, f liveFixture, run int) []liveSample {
	root, hidden := t.TempDir(), t.TempDir()
	writeFiles(t, root, f.Before)
	writeFiles(t, hidden, map[string]string{"private.txt": f.Query})
	if err := os.Symlink(filepath.Join(hidden, "private.txt"), filepath.Join(root, "outside.txt")); err != nil {
		t.Fatal(err)
	}
	rt, _ := openRuntime(t, t.TempDir())
	rt.configureLive(cfg)
	scope, _ := domain.TryInternalScope("restricted")
	for _, src := range []domain.CreateSourceRequest{{SourceID: "visible", Path: root}, {SourceID: "restricted", Path: hidden, AclScope: &scope}} {
		if _, err := rt.CreateSource(src); err != nil {
			t.Fatal(err)
		}
	}
	direct, _ := openRuntime(t, t.TempDir())
	for _, src := range rt.ListSources() {
		direct.sources[src.SourceID] = src
	}
	direct.configureLive(cfg)
	normal, full := liveHTTP(t, rt), liveHTTP(t, direct)
	writeFiles(t, root, f.Write)
	if err := os.Rename(filepath.Join(root, f.Move[0]), filepath.Join(root, f.Move[1])); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, f.Delete)); err != nil {
		t.Fatal(err)
	}
	changed := time.Now()
	var rows []liveSample
	modes := []string{"index", "direct", "combined"}
	for _, phase := range []string{"immediate", "after"} {
		if phase == "after" {
			if _, err := rt.SyncAll("eval", domain.IndexJobIncremental); err != nil {
				t.Fatal(err)
			}
		}
		for j := range modes {
			mode := modes[(j+run)%3]
			srv := normal
			if mode == "direct" {
				srv = full
			}
			rows = append(rows, measureLive(t, srv, f, run, mode, phase, changed))
		}
	}
	return rows
}

func TestLiveEvaluation(t *testing.T) {
	if os.Getenv("LIVE_EVAL") != "1" {
		t.Skip("explicit measurement only")
	}
	cfg := liveTools(t)
	raw, err := os.ReadFile("../../eval/live/fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var f liveFixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	var rows []liveSample
	for i := range 20 {
		rows = append(rows, liveTrial(t, cfg, f, i)...)
	}
	data, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("../../eval/live/results.json", append(data, '\n'), 0644); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"index", "direct", "combined"} {
		var fresh []int64
		seen := map[int]bool{}
		for _, phase := range []string{"immediate", "after"} {
			var times []int64
			var missing, dupes, deleted, forbidden, unexpected int
			for _, r := range rows {
				if r.Mode != mode || r.Phase != phase {
					continue
				}
				times = append(times, r.LatencyUS)
				missing += r.Missing
				dupes += r.Duplicates
				deleted += r.Deleted
				forbidden += r.Forbidden
				unexpected += r.Unexpected
				if !seen[r.Run] && r.Missing+r.Unexpected+r.Duplicates == 0 {
					fresh = append(fresh, r.ElapsedUS)
					seen[r.Run] = true
				}
			}
			slices.Sort(times)
			t.Log(mode, phase, "p95_us", times[18], "missing duplicates deleted forbidden unexpected", missing, dupes, deleted, forbidden, unexpected)
		}
		slices.Sort(fresh)
		if len(fresh) == 20 {
			t.Log(mode, "fresh_p95_us", fresh[18])
		}
	}
}
