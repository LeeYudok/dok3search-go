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

	// 6. Unknown /api/foo returns JSON 404; /documents/foo.md returns SPA index.html; /missing.js returns 404.
	api404, _ := http.Get(ts.URL + "/api/v1/nonexistent")
	api404.Body.Close()
	if api404.StatusCode != http.StatusNotFound {
		t.Fatalf("/api 404 status = %d", api404.StatusCode)
	}

	spaDoc, _ := http.Get(ts.URL + "/documents/local-markdown:guide.md")
	spaDoc.Body.Close()
	if spaDoc.StatusCode != http.StatusOK {
		t.Fatalf("/documents/*.md SPA fallback status = %d, want 200", spaDoc.StatusCode)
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
	if err := os.WriteFile(filepath.Join(staticDir, "favicon.svg"), []byte("<svg/>"), 0o644); err != nil {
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

	// The page names the scripts of its version, so browsers must ask again.
	for _, path := range []string{"/", "/admin", "/documents/a", "/favicon.svg"} {
		page, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		page.Body.Close()
		if cc := page.Header.Get("Cache-Control"); page.StatusCode != http.StatusOK || cc != "no-cache" {
			t.Errorf("%s: status = %d, Cache-Control = %q, want no-cache", path, page.StatusCode, cc)
		}
	}
}

func TestDocumentAssetsAndInlinePDF(t *testing.T) {
	pngBytes := []byte("\x89PNG\r\n\x1a\nfake")
	jpgBytes := []byte("\xff\xd8\xff\xe0fake")
	bmpBytes := []byte("BMfake")
	svgBytes := []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)
	pdfBytes := []byte("%PDF-1.4\n%fake\n")

	ops, _ := domain.TryInternalScope("ops")
	st := storage.NewInMemoryStore(nil)
	pngHash, _ := st.PutOriginal(pngBytes)
	jpgHash, _ := st.PutOriginal(jpgBytes)
	bmpHash, _ := st.PutOriginal(bmpBytes)
	svgHash, _ := st.PutOriginal(svgBytes)

	pubPDF := "guide.pdf"
	pubTxt := "notes.txt"
	docs := []domain.Document{
		{
			ID: "pdf-1", SourceID: "local", Source: "local", Title: "Guide", Summary: "PDF guide",
			Category: "guide", Tag: "pdf", Tags: []string{"pdf"}, Language: "ko", Version: "v1",
			SourceURI: "file:///guide.pdf", SamplePath: &pubPDF, AclScope: domain.PublicScope(),
			Body: "pdf text",
			Assets: map[string]string{
				"img.png":        pngHash,
				"sub/pic.jpg":    jpgHash,
				"sub/my pic.bmp": bmpHash,
				"vector.svg":     svgHash,
			},
		},
		{
			ID: "txt-1", SourceID: "local", Source: "local", Title: "Notes", Summary: "Plain text",
			Category: "guide", Tag: "txt", Tags: []string{"txt"}, Language: "en", Version: "v1",
			SourceURI: "file:///notes.txt", SamplePath: &pubTxt, AclScope: domain.PublicScope(),
			Body: "hello plain text",
		},
		{
			ID: "priv-asset", SourceID: "local", Source: "local", Title: "Private", Summary: "Secret",
			Category: "policy", Tag: "secret", Tags: []string{"secret"}, Language: "en", Version: "v1",
			SourceURI: "file:///secret.pdf", AclScope: ops, Body: "secret",
			Assets: map[string]string{"img.png": pngHash},
		},
	}
	originals := map[string][]byte{
		"pdf-1":      pdfBytes,
		"txt-1":      []byte("hello plain text"),
		"priv-asset": pdfBytes,
	}
	filenames := map[string]string{
		"pdf-1":      "guide.pdf",
		"txt-1":      "notes.txt",
		"priv-asset": "secret.pdf",
	}
	if _, err := st.ReplaceAllBatch(docs, originals, filenames); err != nil {
		t.Fatal(err)
	}

	idx := index.NewInMemory("gen-assets", analyzer.NewBuiltinEngine())
	svc := search.NewService(idx, st)
	ts := httptest.NewServer(NewHandler(Config{Search: svc, DefaultPrincipal: domain.AnonymousPublic(), Mode: "test"}))
	defer ts.Close()

	// Asset MIME types and SVG sandbox CSP.
	for _, tc := range []struct {
		url      string
		wantCT   string
		wantCSP  bool
		wantBody []byte
	}{
		{"/api/v1/documents/pdf-1/assets/img.png", "image/png", false, pngBytes},
		{"/api/v1/documents/pdf-1/assets/sub/pic.jpg", "image/jpeg", false, jpgBytes},
		{"/api/v1/documents/pdf-1/assets/sub/my%20pic.bmp", "image/bmp", false, bmpBytes},
		{"/api/v1/documents/pdf-1/assets/vector.svg", "image/svg+xml", true, svgBytes},
	} {
		resp, err := http.Get(ts.URL + tc.url)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.url, err)
		}
		var body bytes.Buffer
		_, _ = body.ReadFrom(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", tc.url, resp.StatusCode)
		}
		if ct := resp.Header.Get("Content-Type"); ct != tc.wantCT {
			t.Fatalf("GET %s Content-Type = %q, want %q", tc.url, ct, tc.wantCT)
		}
		if tc.wantCSP && !strings.Contains(resp.Header.Get("Content-Security-Policy"), "sandbox") {
			t.Fatalf("GET %s missing SVG sandbox CSP: %q", tc.url, resp.Header.Get("Content-Security-Policy"))
		}
		if !bytes.Equal(body.Bytes(), tc.wantBody) {
			t.Fatalf("GET %s body mismatch", tc.url)
		}
	}

	// ACL enforcement and missing/traversal rejection.
	for _, tc := range []struct {
		url  string
		want int
	}{
		{"/api/v1/documents/priv-asset/assets/img.png", http.StatusForbidden},
		{"/api/v1/documents/pdf-1/assets/missing.png", http.StatusNotFound},
		{"/api/v1/documents/pdf-1/assets/%2e%2e/secret.png", http.StatusNotFound},
	} {
		resp, err := http.Get(ts.URL + tc.url)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.url, err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Fatalf("GET %s status = %d, want %d", tc.url, resp.StatusCode, tc.want)
		}
	}

	// Original default attachment vs inline PDF vs inline non-PDF.
	defResp, err := http.Get(ts.URL + "/api/v1/documents/pdf-1/original")
	if err != nil {
		t.Fatal(err)
	}
	defResp.Body.Close()
	if defResp.Header.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(defResp.Header.Get("Content-Disposition"), "attachment;") {
		t.Fatalf("default original headers unexpected: ct=%q cd=%q", defResp.Header.Get("Content-Type"), defResp.Header.Get("Content-Disposition"))
	}
	if defResp.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("default original X-Frame-Options = %q, want DENY", defResp.Header.Get("X-Frame-Options"))
	}

	inlineResp, err := http.Get(ts.URL + "/api/v1/documents/pdf-1/original?inline=1")
	if err != nil {
		t.Fatal(err)
	}
	inlineResp.Body.Close()
	if inlineResp.Header.Get("Content-Type") != "application/pdf" || !strings.HasPrefix(inlineResp.Header.Get("Content-Disposition"), "inline;") {
		t.Fatalf("inline pdf headers unexpected: ct=%q cd=%q", inlineResp.Header.Get("Content-Type"), inlineResp.Header.Get("Content-Disposition"))
	}
	if inlineResp.Header.Get("X-Frame-Options") != "SAMEORIGIN" || !strings.Contains(inlineResp.Header.Get("Content-Security-Policy"), "frame-ancestors 'self'") {
		t.Fatalf("inline pdf framing headers unexpected: xfo=%q csp=%q", inlineResp.Header.Get("X-Frame-Options"), inlineResp.Header.Get("Content-Security-Policy"))
	}

	nonPDFResp, err := http.Get(ts.URL + "/api/v1/documents/txt-1/original?inline=1")
	if err != nil {
		t.Fatal(err)
	}
	nonPDFResp.Body.Close()
	if nonPDFResp.Header.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(nonPDFResp.Header.Get("Content-Disposition"), "attachment;") {
		t.Fatalf("inline non-pdf must stay attachment: ct=%q cd=%q", nonPDFResp.Header.Get("Content-Type"), nonPDFResp.Header.Get("Content-Disposition"))
	}
}
