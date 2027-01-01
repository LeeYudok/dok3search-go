package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/index"
	"github.com/LeeYudok/dok3search-go/internal/search"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

func manualServer(t *testing.T, manualDir string) func(path string) *http.Response {
	t.Helper()
	static := t.TempDir()
	if err := os.WriteFile(filepath.Join(static, "index.html"), []byte("spa"), 0o644); err != nil {
		t.Fatal(err)
	}
	svc := search.NewService(index.NewInMemory("gen-manual", analyzer.NewBuiltinEngine()), storage.NewInMemoryStore(nil))
	ts := httptest.NewServer(NewHandler(Config{Search: svc, StaticDir: static, ManualDir: manualDir}))
	t.Cleanup(ts.Close)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return func(path string) *http.Response {
		resp, err := client.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
}

func TestManualSite(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"index.html":        `<script>go()</script><script type="module" src="/docs/latest/_astro/a.js"></script>`,
		"404.html":          "no page",
		"search/index.html": "search page",
		"_astro/a.js":       "x",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	get := manualServer(t, dir)
	for _, c := range []struct {
		path     string
		status   int
		location string
		body     string
	}{
		{"/docs", 302, "/docs/latest/", ""},
		{"/docs/", 302, "/docs/latest/", ""},
		{"/docs/latest/", 200, "", "go()"},
		{"/docs/latest/search/", 200, "", "search page"},
		{"/docs/latest/search", 302, "/docs/latest/search/", ""},
		{"/docs/latest/_astro/a.js", 200, "", "x"},
		{"/docs/latest/missing/", 404, "", "no page"},
		{"/docs/latest/%2e%2e/%2e%2e/index.html", 200, "", "go()"},
		// Links to documents from before the manual had this address.
		{"/docs/local-markdown%3Aa%2Fb.md?q=x%20y", 302, "/documents/local-markdown%3Aa%2Fb.md?q=x%20y", ""},
		{"/docs/local-markdown:a/b.md", 302, "/documents/local-markdown:a/b.md", ""},
		{"/documents/local-markdown%3Aa%2Fb.md", 200, "", "spa"},
	} {
		resp := get(c.path)
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != c.status || resp.Header.Get("Location") != c.location || !strings.Contains(string(body), c.body) {
			t.Errorf("%s: %d, location %q, body %q", c.path, resp.StatusCode, resp.Header.Get("Location"), body)
		}
	}
	csp := get("/docs/latest/").Header.Get("Content-Security-Policy")
	// printf 'go()' | openssl dgst -sha256 -binary | base64
	if want := "'sha256-5KYv+PUboo5h+0+YAtGRPbwv5d/QxzHslP4YGnUaxRw='"; !strings.Contains(csp, want) || strings.Count(csp, "sha256-") != 1 || strings.Contains(csp, "script-src 'unsafe") {
		t.Errorf("Content-Security-Policy = %q, want %s", csp, want)
	}
}

func TestManualWorkerMayRunWebAssembly(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"index.html", "worker.js"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	csp := manualServer(t, dir)("/docs/latest/worker.js").Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "'wasm-unsafe-eval'") {
		t.Errorf("Content-Security-Policy = %q", csp)
	}
}

func TestManualMissing(t *testing.T) {
	get := manualServer(t, "")
	if got := get("/docs/latest/").StatusCode; got != http.StatusNotFound {
		t.Errorf("status = %d, want 404", got)
	}
}
