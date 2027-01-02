package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/indexmgr"
	"github.com/LeeYudok/dok3search-go/internal/parser"
	"github.com/LeeYudok/dok3search-go/internal/search"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

func TestConfigBindGuards(t *testing.T) {
	// DOK3_SOURCE_DIR rejects non-loopback unless explicitly allowed.
	_, err := LoadConfigFromEnv(func(k string) string {
		switch k {
		case "DOK3_BIND":
			return "0.0.0.0"
		case "DOK3_SOURCE_DIR":
			return "/tmp"
		}
		return ""
	})
	if err == nil {
		t.Fatal("expected non-loopback DOK3_SOURCE_DIR to fail")
	}

	// DOK3_ENABLE_ADMIN ALWAYS rejects non-loopback even with DOK3_ALLOW_NON_LOOPBACK_BIND=true.
	_, err = LoadConfigFromEnv(func(k string) string {
		switch k {
		case "DOK3_BIND":
			return "0.0.0.0"
		case "DOK3_SOURCE_DIR":
			return "/tmp"
		case "DOK3_ALLOW_NON_LOOPBACK_BIND":
			return "true"
		case "DOK3_ENABLE_ADMIN":
			return "true"
		}
		return ""
	})
	if err == nil {
		t.Fatal("expected DOK3_ENABLE_ADMIN on 0.0.0.0 to fail")
	}
}

func TestConfigAdminToken(t *testing.T) {
	good := strings.Repeat("a", 32)

	t.Run("short token fails without leaking value", func(t *testing.T) {
		secret := "short-secret-value"
		_, err := LoadConfigFromEnv(func(k string) string {
			if k == "DOK3_ADMIN_TOKEN" {
				return secret
			}
			return ""
		})
		if err == nil {
			t.Fatal("expected short DOK3_ADMIN_TOKEN to fail")
		}
		if !strings.Contains(err.Error(), "DOK3_ADMIN_TOKEN") {
			t.Fatalf("error must name DOK3_ADMIN_TOKEN: %v", err)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaked token value: %v", err)
		}
	})

	cases := []struct {
		name        string
		bind        string
		token       string
		enableAdmin string
		wantErr     bool
		wantToken   string
	}{
		{"0.0.0.0 with admin token starts", "0.0.0.0", good, "", false, good},
		{"0.0.0.0 with enable admin and token still fails", "0.0.0.0", good, "true", true, ""},
		{"admin token is trimmed", "127.0.0.1", "  " + good + "  ", "", false, good},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{
				"DOK3_BIND":         tc.bind,
				"DOK3_ADMIN_TOKEN":  tc.token,
				"DOK3_ENABLE_ADMIN": tc.enableAdmin,
			}
			cfg, err := LoadConfigFromEnv(func(k string) string { return env[k] })
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected config error")
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadConfigFromEnv: %v", err)
			}
			if cfg.AdminToken != tc.wantToken {
				t.Fatalf("AdminToken = %q, want %q", cfg.AdminToken, tc.wantToken)
			}
		})
	}
}

func TestServerAdminTokenStartsOnAllInterfaces(t *testing.T) {
	token := strings.Repeat("t", 32)
	cfg, err := LoadConfigFromEnv(func(k string) string {
		switch k {
		case "DOK3_BIND":
			return "0.0.0.0"
		case "DOK3_ADMIN_TOKEN":
			return token
		}
		return ""
	})
	if err != nil {
		t.Fatalf("LoadConfigFromEnv: %v", err)
	}
	cfg.Port = 0

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- runServer(ctx, cfg, func(addr string) {
			addrCh <- addr
		})
	}()

	var addr string
	select {
	case addr = <-addrCh:
	case err := <-errCh:
		t.Fatalf("server exited early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for server listen")
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("split listen address %q: %v", addr, err)
	}
	baseURL := "http://127.0.0.1:" + port

	noToken, err := http.Get(baseURL + "/api/v1/sources")
	if err != nil {
		t.Fatalf("GET sources without token: %v", err)
	}
	noToken.Body.Close()
	if noToken.StatusCode != http.StatusUnauthorized {
		t.Fatalf("sources without token status = %d, want 401", noToken.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodGet, baseURL+"/api/v1/sources", nil)
	req.Header.Set("X-Admin-Token", token)
	withToken, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET sources with token: %v", err)
	}
	withToken.Body.Close()
	if withToken.StatusCode != http.StatusOK {
		t.Fatalf("sources with token status = %d, want 200", withToken.StatusCode)
	}

	meResp, err := http.Get(baseURL + "/api/v1/auth/me")
	if err != nil {
		t.Fatalf("GET auth/me: %v", err)
	}
	var me domain.Principal
	if err := json.NewDecoder(meResp.Body).Decode(&me); err != nil {
		meResp.Body.Close()
		t.Fatalf("decode auth/me: %v", err)
	}
	meResp.Body.Close()
	if me.IsAdmin {
		t.Fatal("default principal must not be admin without DOK3_ENABLE_ADMIN")
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("server shutdown error: %v", err)
	}
}

func TestServerPersistentStartupSearchAndAdmin(t *testing.T) {
	srcDir := t.TempDir()
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "guide.md"), []byte("# 폐쇄망 가이드\n\n순수 Go 검색 엔진\n"), 0o644); err != nil {
		t.Fatalf("write guide.md: %v", err)
	}

	cfg, err := LoadConfigFromEnv(func(k string) string {
		switch k {
		case "DOK3_BIND":
			return "127.0.0.1"
		case "DOK3_PORT":
			return "18089"
		case "DOK3_SOURCE_DIR":
			return srcDir
		case "DOK3_DATA_DIR":
			return dataDir
		case "DOK3_ENABLE_ADMIN":
			return "true"
		case "DOK3_FAST_STARTUP":
			return "false"
		}
		return ""
	})
	if err != nil {
		t.Fatalf("LoadConfigFromEnv: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addrCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- runServer(ctx, cfg, func(addr string) {
			addrCh <- addr
		})
	}()

	var addr string
	select {
	case addr = <-addrCh:
	case err := <-errCh:
		t.Fatalf("server exited early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for server listen")
	}

	baseURL := "http://" + addr
	resp, err := http.Get(baseURL + "/health/ready")
	if err != nil {
		t.Fatalf("GET /health/ready: %v", err)
	}
	var hr domain.HealthReadyResponse
	_ = json.NewDecoder(resp.Body).Decode(&hr)
	resp.Body.Close()
	if hr.DocumentCount != 1 {
		t.Fatalf("health document_count = %d, want 1", hr.DocumentCount)
	}

	sResp, err := http.Post(baseURL+"/api/v1/search", "application/json", bytes.NewBufferString(`{"query":"폐쇄망","limit":5}`))
	if err != nil {
		t.Fatalf("POST /api/v1/search: %v", err)
	}
	var sr domain.SearchResponse
	_ = json.NewDecoder(sResp.Body).Decode(&sr)
	sResp.Body.Close()
	if sr.TotalHits != 1 {
		t.Fatalf("search total_hits = %d, want 1", sr.TotalHits)
	}

	// Admin NRT upsert via PUT /api/v1/documents/{id}.
	putReq, _ := http.NewRequest(http.MethodPut, baseURL+"/api/v1/documents/nrt-1", bytes.NewBufferString(`{"title":"NRT Doc","body":"realtime upsert check"}`))
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil {
		t.Fatalf("PUT nrt-1: %v", err)
	}
	putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT nrt-1 status = %d, want 200", putResp.StatusCode)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("server shutdown error: %v", err)
	}

	// Verify durable sources.json and index_jobs.json were persisted on disk.
	if _, err := os.Stat(filepath.Join(dataDir, "sources.json")); err != nil {
		t.Fatalf("sources.json not persisted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "index_jobs.json")); err != nil {
		t.Fatalf("index_jobs.json not persisted: %v", err)
	}
}

func TestIncrementalNoOpSkipsRebuildAndSeedMode(t *testing.T) {
	srcDir := t.TempDir()
	dataDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(srcDir, "a.md"), []byte("# A\ncontent\n"), 0o644)

	cfg, err := LoadConfigFromEnv(func(k string) string {
		switch k {
		case "DOK3_SOURCE_DIR":
			return srcDir
		case "DOK3_DATA_DIR":
			return dataDir
		}
		return ""
	})
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	eng, _ := buildAnalyzerEngine(cfg)
	st, _ := storage.OpenFileStore(dataDir)
	mgr, _, _ := indexmgr.OpenManager(dataDir, eng, st)
	t.Cleanup(mgr.Close) // unmap before t.TempDir cleanup (required on Windows)
	svc := search.NewService(mgr.Index(), st)
	rt := newAdminRuntime(svc, mgr, parser.NewRegistry(), dataDir, srcDir, 0, nil)

	r1, err := rt.SyncAll("test1", domain.IndexJobFull)
	if err != nil || !r1.Rebuilt {
		t.Fatalf("first sync = %+v, err=%v", r1, err)
	}
	r2, err := rt.SyncAll("test2", domain.IndexJobIncremental)
	if err != nil || r2.Rebuilt {
		t.Fatalf("second incremental sync should skip rebuild (rebuilt=false), got %+v, err=%v", r2, err)
	}

	// Default seed mode produces at least the built-in operations manual.
	docs, _, _ := loadSeedDocuments("")
	if len(docs) == 0 || docs[0].ID != "dok3search-manual" {
		t.Fatalf("unexpected seed docs: %+v", docs)
	}
}

// The admin page reads deleted_documents and active_epoch and reports an error
// when they are missing, although the source is gone.
func TestDeleteSourceReportsWhatThePageReads(t *testing.T) {
	srcDir, extraDir := t.TempDir(), t.TempDir()
	for _, name := range []string{"a.md", "b.md"} {
		if err := os.WriteFile(filepath.Join(extraDir, name), []byte("# "+name+"\n\n본문\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{"DOK3_SOURCE_DIR": srcDir, "DOK3_DATA_DIR": t.TempDir(), "DOK3_ENABLE_ADMIN": "true", "DOK3_FAST_STARTUP": "false"}
	cfg, err := LoadConfigFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	cfg.Port = 0
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrCh, errCh := make(chan string, 1), make(chan error, 1)
	go func() { errCh <- runServer(ctx, cfg, func(addr string) { addrCh <- addr }) }()
	var base string
	select {
	case addr := <-addrCh:
		base = "http://" + addr + "/api/v1/sources"
	case err := <-errCh:
		t.Fatalf("server exited early: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("timeout waiting for server listen")
	}

	body, err := json.Marshal(map[string]string{"source_id": "extra", "label": "Extra", "path": extraDir, "kind": "local_dir"})
	if err != nil {
		t.Fatal(err)
	}
	created, err := http.Post(base, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	created.Body.Close()
	if created.StatusCode >= 300 {
		t.Fatalf("create status = %d", created.StatusCode)
	}

	req, err := http.NewRequest(http.MethodDelete, base+"/extra", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got struct {
		SourceID         string  `json:"source_id"`
		DeletedDocuments *int    `json:"deleted_documents"`
		ActiveEpoch      *uint64 `json:"active_epoch"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || got.SourceID != "extra" || got.DeletedDocuments == nil || *got.DeletedDocuments != 2 || got.ActiveEpoch == nil || *got.ActiveEpoch == 0 {
		t.Fatalf("delete status = %d, body = %+v", resp.StatusCode, got)
	}
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("server shutdown error: %v", err)
	}
}
