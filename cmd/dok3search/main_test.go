package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/domain"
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
}
