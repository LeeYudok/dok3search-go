package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/auth"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/index"
	"github.com/LeeYudok/dok3search-go/internal/search"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

func setupTestServer(t *testing.T, authCfg auth.Config, defaultPrincipal domain.Principal) *httptest.Server {
	t.Helper()
	ops, _ := domain.TryInternalScope("ops")
	sp := "src/auth.go"
	docs := []domain.Document{
		{
			ID: "pub-1", RevisionID: "sha256:p1", SourceID: "local-markdown", Source: "local",
			Title: "Rust 소유권", Summary: "소유권 요약", Category: "guide",
			Tag: "rust", Tags: []string{"rust"}, Language: "ko", Version: "v1",
			SourceURI: "file:///src/auth.go", SamplePath: &sp, AclScope: domain.PublicScope(),
			Body: "Rust ownership and verifyUser guide",
			Sections: []domain.DocumentSection{
				{SectionID: "intro", Heading: "Intro", Anchor: "intro", Order: 0, LineStart: 1, LineEnd: 5, Body: "Rust ownership body"},
			},
		},
		{
			ID: "priv-1", RevisionID: "sha256:s1", SourceID: "local-markdown", Source: "local",
			Title: "Internal Secret", Summary: "Secret", Category: "policy",
			Tag: "secret", Tags: []string{"secret"}, Language: "en", Version: "v1",
			SourceURI: "file:///secret.md", AclScope: ops, Body: "top secret token",
		},
	}

	st := storage.NewInMemoryStore(docs)
	idx := index.NewInMemory("gen-api", analyzer.NewBuiltinEngine())
	for _, d := range st.ListDocuments() {
		idx.UpsertDocument(d)
	}
	idx.Commit(nil)
	svc := search.NewService(idx, st)

	staticDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("<html>spa</html>"), 0o644)

	handler := NewHandler(Config{
		Search:           svc,
		DefaultPrincipal: defaultPrincipal,
		Mode:             "test-go",
		Auth:             authCfg,
		StaticDir:        staticDir,
	})
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	return ts
}

func TestAPIEndpointsSecurityHeadersAndACL(t *testing.T) {
	ts := setupTestServer(t, auth.DefaultConfig(), domain.AnonymousPublic())

	// 1. /health/ready + security headers.
	resp, err := http.Get(ts.URL + "/health/ready")
	if err != nil {
		t.Fatalf("GET /health/ready: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d", resp.StatusCode)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("missing security headers: %v", resp.Header)
	}

	// 2. POST /api/v1/search respects ACL & returns cursor.
	searchResp, err := http.Post(ts.URL+"/api/v1/search", "application/json", bytes.NewBufferString(`{"query":"ownership","limit":1}`))
	if err != nil {
		t.Fatalf("POST /api/v1/search: %v", err)
	}
	defer searchResp.Body.Close()
	if searchResp.StatusCode != http.StatusOK {
		t.Fatalf("search status = %d", searchResp.StatusCode)
	}
	var sr domain.SearchResponse
	if err := json.NewDecoder(searchResp.Body).Decode(&sr); err != nil {
		t.Fatalf("decode search: %v", err)
	}
	if sr.TotalHits != 1 || sr.Hits[0].DocumentID != "pub-1" {
		t.Fatalf("unexpected search hits: %+v", sr.Hits)
	}

	// 3. GET /api/v1/documents/priv-1 returns 403 Forbidden.
	privResp, err := http.Get(ts.URL + "/api/v1/documents/priv-1")
	if err != nil {
		t.Fatalf("GET priv-1: %v", err)
	}
	privResp.Body.Close()
	if privResp.StatusCode != http.StatusForbidden {
		t.Fatalf("priv-1 status = %d, want 403", privResp.StatusCode)
	}

	// 4. POST /api/v1/search/analyze returns tokens.
	anResp, err := http.Post(ts.URL+"/api/v1/search/analyze", "application/json", bytes.NewBufferString(`{"text":"writeX 폐쇄망배포"}`))
	if err != nil {
		t.Fatalf("POST analyze: %v", err)
	}
	defer anResp.Body.Close()
	if anResp.StatusCode != http.StatusOK {
		t.Fatalf("analyze status = %d", anResp.StatusCode)
	}

	// 5. Admin route rejected for non-admin with 403.
	admResp, err := http.Get(ts.URL + "/api/v1/index/jobs")
	if err != nil {
		t.Fatalf("GET admin jobs: %v", err)
	}
	admResp.Body.Close()
	if admResp.StatusCode != http.StatusForbidden {
		t.Fatalf("admin jobs status = %d, want 403", admResp.StatusCode)
	}

	// 6. Unknown /api/foo returns JSON 404; /docs/foo.md returns SPA index.html; /missing.js returns 404.
	api404, _ := http.Get(ts.URL + "/api/v1/nonexistent")
	api404.Body.Close()
	if api404.StatusCode != http.StatusNotFound {
		t.Fatalf("/api 404 status = %d", api404.StatusCode)
	}

	spaDoc, _ := http.Get(ts.URL + "/docs/local-markdown:guide.md")
	spaDoc.Body.Close()
	if spaDoc.StatusCode != http.StatusOK {
		t.Fatalf("/docs/*.md SPA fallback status = %d, want 200", spaDoc.StatusCode)
	}

	missingAsset, _ := http.Get(ts.URL + "/assets/missing.js")
	missingAsset.Body.Close()
	if missingAsset.StatusCode != http.StatusNotFound {
		t.Fatalf("missing asset status = %d, want 404", missingAsset.StatusCode)
	}

	// 7. /metrics returns Prometheus text from loopback.
	metResp, err := http.Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer metResp.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(metResp.Body)
	if metResp.StatusCode != http.StatusOK || !strings.Contains(buf.String(), "dok3_http_requests_total") {
		t.Fatalf("/metrics status=%d body=%s", metResp.StatusCode, buf.String())
	}
}

func TestStaticCacheHeadersAndGzipSkip(t *testing.T) {
	staticDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(staticDir, "fonts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("<html>ok</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "fonts", "test.woff2"), []byte("wOF2fake"), 0o644); err != nil {
		t.Fatal(err)
	}

	st := storage.NewInMemoryStore(nil)
	idx := index.NewInMemory("gen-static", analyzer.NewBuiltinEngine())
	svc := search.NewService(idx, st)
	h := NewHandler(Config{Search: svc, Mode: "test", StaticDir: staticDir})
	ts := httptest.NewServer(h)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/fonts/test.woff2", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Fatalf("Cache-Control = %q", cc)
	}
	if ce := resp.Header.Get("Content-Encoding"); ce != "" {
		t.Fatalf("expected no gzip for .woff2, got Content-Encoding=%q", ce)
	}
}
