package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/agent"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func liveTools(t *testing.T) ServerConfig {
	t.Helper()
	tool := func(env, name string) string {
		path := os.Getenv(env)
		if path == "" {
			path = name
		}
		bin, err := exec.LookPath(path)
		if err != nil {
			t.Skipf("%s unavailable", name)
		}
		return bin
	}
	return ServerConfig{LiveFD: tool("DOK3_LIVE_FD", "fd"), LiveRG: tool("DOK3_LIVE_RG", "rg")}
}

func TestLiveDisabledAndFailureStatus(t *testing.T) {
	a, svc := openRuntime(t, t.TempDir())
	p := domain.AnonymousPublic()
	query := domain.SearchRequest{Query: "needle"}
	raw := func() string {
		resp, err := svc.Search(p, query)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(resp)
		return string(b)
	}
	before := raw()
	query.Live = true
	missing := filepath.Join(t.TempDir(), "missing")
	a.configureLive(ServerConfig{LiveFD: missing, LiveRG: missing})
	if svc.LiveEnabled() || raw() != before || strings.Contains(before, "live") || !strings.Contains(before, `"hits":[]`) {
		t.Fatal(before)
	}
	if _, status := liveCommand(context.Background(), "", missing, nil); status != "missing_tool" {
		t.Fatal(status)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, status := liveCommand(ctx, "", missing, nil); status != "timeout" {
		t.Fatal(status)
	}
	var b boundedOutput
	if _, err := b.Write(make([]byte, liveListLimit+1)); err == nil || !b.overflow || b.buf.Len() != 0 {
		t.Fatal("unbounded stdout")
	}
}

func TestLiveScopeBeforeTools(t *testing.T) {
	a, svc := openRuntime(t, t.TempDir())
	secret, _ := domain.TryInternalScope("restricted")
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"private.txt": "needle restricted"})
	if _, err := a.CreateSource(domain.CreateSourceRequest{SourceID: "restricted", Path: dir, AclScope: &secret}); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, dir, map[string]string{"new.txt": "needle"})
	// An attempted fd invocation would change the status to missing_tool.
	svc.SetLiveSearch(&liveSearch{a, filepath.Join(dir, "missing"), ""})
	for _, scope := range []*domain.AclScope{nil, &secret} {
		got, err := svc.Search(domain.AnonymousPublic(), domain.SearchRequest{Query: "needle", Live: true, RequestedScope: scope})
		raw, _ := json.Marshal(got)
		if err != nil || got.LiveStatus != "ok" || got.TotalHits+got.TotalUnfilteredHits+len(got.CategoryCounts)+len(got.SourceFacets) != 0 || strings.Contains(string(raw), "restricted") || strings.Contains(string(raw), "private.txt") {
			t.Fatalf("%s %v", raw, err)
		}
	}
}

func TestLiveFilesAndMCP(t *testing.T) {
	cfg := liveTools(t)
	a, svc := openRuntime(t, t.TempDir())
	dir, hidden := t.TempDir(), t.TempDir()
	writeFiles(t, dir, map[string]string{"old.txt": "quartzneedle obsolete", "keep.txt": "quartzneedle stable", "change.txt": "irrelevant"})
	writeFiles(t, hidden, map[string]string{"secret.txt": "quartzneedle secret"})
	if _, err := a.CreateSource(domain.CreateSourceRequest{SourceID: "visible", Path: dir, ExtraExtensions: []string{"xml"}}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "old.txt")); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, dir, map[string]string{"change.txt": "quartzneedle updated", "sub/new.xml": "quartzneedle added", "ignored.json": "quartzneedle", ".private/x.txt": "quartzneedle", "target/x.txt": "quartzneedle", "node_modules/x.txt": "quartzneedle", "vendor/x.txt": "quartzneedle", "literal.txt": "-x.*", "other.txt": "-x123"})
	if runtime.GOOS != "windows" {
		if err := os.Symlink(hidden, filepath.Join(dir, "link")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(hidden, "secret.txt"), filepath.Join(dir, "old.txt")); err != nil {
			t.Fatal(err)
		}
		writeFiles(t, dir, map[string]string{"-line\nbreak.txt": "literalnewline"})
	}
	p := domain.AnonymousPublic()
	run := func(req domain.SearchRequest) domain.SearchResponse {
		got, err := svc.Search(p, req)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	req := domain.SearchRequest{Query: "quartzneedle"}
	off, _ := json.Marshal(run(req))
	server := agent.NewMCPServer(svc, p)
	list := func() string {
		resp, _ := server.HandleMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		return string(resp.Result)
	}
	if strings.Contains(list(), `"live"`) {
		t.Fatal("advertised inactive tool")
	}
	a.configureLive(cfg)
	same, _ := json.Marshal(run(req))
	if !bytes.Equal(off, same) || !strings.Contains(list(), `"live"`) {
		t.Fatal("activation changed ordinary search or failed discovery")
	}
	req.Live = true
	req.Limit = 1
	seen := map[string]string{}
	for page := 1; page <= 3; page++ {
		req.Page = page
		got := run(req)
		if got.LiveStatus != "ok" || got.TotalHits != 3 || got.TotalPages != 3 || got.TotalUnfilteredHits != 3 || len(got.Hits) != 1 || len(got.SourceFacets) != 1 || got.SourceFacets[0].Count != 3 {
			t.Fatalf("%+v", got)
		}
		h := got.Hits[0]
		seen[h.DocumentID] = h.Origin + "/" + h.State
	}
	if seen["visible:keep.txt"] != "index/current" || seen["visible:change.txt"] != "live/modified" || seen["visible:sub/new.xml"] != "live/new" {
		t.Fatal(seen)
	}
	for query, want := range map[string]string{"-x.*": "literal.txt", "path:sub/ ext:xml quartzneedle": "sub/new.xml"} {
		got := run(domain.SearchRequest{Query: query, Live: true})
		if got.TotalHits != 1 || got.Hits[0].DocumentID != "visible:"+want {
			t.Fatal(got)
		}
	}
	if runtime.GOOS != "windows" && run(domain.SearchRequest{Query: "literalnewline", Live: true}).TotalHits != 1 {
		t.Fatal("newline path lost")
	}
	resp, _ := server.HandleMessage(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"kb_search","arguments":{"query":"quartzneedle","live":true,"include_snippets":false}}}`)
	if !bytes.Contains(resp.Result, []byte(`"live_status":"ok"`)) || !bytes.Contains(resp.Result, []byte(`"total_hits":3`)) || bytes.Contains(resp.Result, []byte("updated")) {
		t.Fatal(string(resp.Result))
	}
	writeFiles(t, dir, map[string]string{"binary.pdf": "quartzneedle"})
	if got := run(req); got.LiveStatus != "unsupported_format" || got.TotalHits != 3 {
		t.Fatal(got)
	}
}

func TestLiveHiddenDocumentBeforeRG(t *testing.T) {
	cfg := liveTools(t)
	dir := t.TempDir()
	a, svc := openRuntime(t, t.TempDir())
	if _, err := a.CreateSource(domain.CreateSourceRequest{SourceID: "folder", Path: dir}); err != nil {
		t.Fatal(err)
	}
	scope, _ := domain.TryInternalScope("restricted")
	if _, err := a.UpsertDocument("folder:private.txt", domain.UpsertDocumentRequest{Title: "private", Body: "needle", AclScope: &scope}); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, dir, map[string]string{"private.txt": "needle secret"})
	svc.SetLiveSearch(&liveSearch{a, cfg.LiveFD, filepath.Join(dir, "absent")})
	req := domain.SearchRequest{Query: "needle", Live: true}
	got, err := svc.Search(domain.AnonymousPublic(), req)
	if err != nil || got.LiveStatus != "ok" || got.TotalHits != 0 || got.TotalUnfilteredHits != 0 {
		t.Fatal(got, err)
	}
	writeFiles(t, dir, map[string]string{"public.txt": "needle"})
	got, err = svc.Search(domain.AnonymousPublic(), req)
	if err != nil || got.LiveStatus != "missing_tool" || got.TotalHits != 0 {
		t.Fatal(got, err)
	}
}

func TestLiveRestrictedSourceRefresh(t *testing.T) {
	cfg := liveTools(t)
	root := t.TempDir()
	a, svc := openRuntime(t, t.TempDir())
	a.configureLive(cfg)
	scope, _ := domain.TryInternalScope("restricted")
	writeFiles(t, root, map[string]string{"docs/private.txt": "needle"})
	if _, err := a.CreateSource(domain.CreateSourceRequest{SourceID: "private", Path: root, AclScope: &scope}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.CreateSource(domain.CreateSourceRequest{SourceID: "overlap", Path: filepath.Join(root, "docs")}); err == nil {
		t.Fatal("public subtree registered")
	}
	writeFiles(t, root, map[string]string{"fresh.txt": "needle", "docs/private.txt": "needle changed"})
	permitted := domain.Principal{AllowedScopes: []domain.AclScope{domain.PublicScope(), scope}}
	for _, refresh := range []bool{false, true} {
		if refresh {
			if _, err := a.SyncAll("test", domain.IndexJobIncremental); err != nil {
				t.Fatal(err)
			}
		}
		for _, requested := range []domain.AclScope{domain.PublicScope(), scope} {
			got, err := svc.Search(permitted, domain.SearchRequest{Query: "needle", Live: true, RequestedScope: &requested})
			want := 0
			if requested == scope {
				want = 2
			}
			if err != nil || got.LiveStatus != "ok" || got.TotalHits != want || got.TotalUnfilteredHits != want {
				t.Fatal(got, err)
			}
			for _, hit := range got.Hits {
				if hit.AclScope != scope || (hit.Origin == "index") != refresh {
					t.Fatal(hit)
				}
			}
		}
	}
}
