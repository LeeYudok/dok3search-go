package ocr

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/parser"
)

type capturedReq struct {
	Model     string `json:"model"`
	MaxTokens int    `json:"max_tokens"`
	Messages  []struct {
		Role    string `json:"role"`
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			ImageURL struct {
				URL string `json:"url"`
			} `json:"image_url"`
		} `json:"content"`
	} `json:"messages"`
}

func chatJSON(content string) string {
	b, _ := json.Marshal(map[string][]map[string]map[string]string{
		"choices": {{"message": {"role": "assistant", "content": content}}},
	})
	return string(b)
}

func newTestClient(t *testing.T, srv *httptest.Server, cfg Config) *Client {
	t.Helper()
	cfg.Endpoint = srv.URL
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c.retryDelay = time.Millisecond
	return c
}

func TestRecognizeSendsOpenAIVisionRequest(t *testing.T) {
	var got capturedReq
	var auth, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &got); err != nil {
			t.Errorf("request JSON: %v", err)
		}
		fmt.Fprint(w, chatJSON("```text\n계약서 제1조\nArticle 1\n```"))
	}))
	defer srv.Close()

	c := newTestClient(t, srv, Config{Model: "my-vl", APIKey: "k-123"})
	img := parser.OCRImage{MIME: "image/png", Data: []byte("\x89PNGfake")}
	text, err := c.Recognize(img)
	if err != nil {
		t.Fatal(err)
	}
	if text != "계약서 제1조\nArticle 1" {
		t.Fatalf("text = %q (code fence should be stripped)", text)
	}
	if path != "/v1/chat/completions" || auth != "Bearer k-123" {
		t.Fatalf("path=%q auth=%q", path, auth)
	}
	if got.Model != "my-vl" || got.MaxTokens != DefaultMaxTokens || len(got.Messages) != 1 {
		t.Fatalf("request = %+v", got)
	}
	parts := got.Messages[0].Content
	if len(parts) != 2 || parts[0].Type != "text" || parts[0].Text != DefaultPrompt || parts[1].Type != "image_url" {
		t.Fatalf("content parts = %+v", parts)
	}
	wantURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(img.Data)
	if parts[1].ImageURL.URL != wantURL {
		t.Fatalf("image url = %q", parts[1].ImageURL.URL)
	}
}

func TestRecognizeCachesByImageContent(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		fmt.Fprint(w, chatJSON(fmt.Sprintf("text %d", n)))
	}))
	defer srv.Close()
	dir := t.TempDir()
	c := newTestClient(t, srv, Config{CacheDir: dir})
	a := parser.OCRImage{MIME: "image/jpeg", Data: []byte{0xFF, 0xD8, 0xFF, 1}}
	b := parser.OCRImage{MIME: "image/jpeg", Data: []byte{0xFF, 0xD8, 0xFF, 2}}
	for i, want := range []string{"text 1", "text 1", "text 2"} {
		img := a
		if i == 2 {
			img = b
		}
		got, err := c.Recognize(img)
		if err != nil || got != want {
			t.Fatalf("call %d = %q, %v; want %q", i, got, err, want)
		}
	}
	// A new client (a restart) reads the same cache.
	c2 := newTestClient(t, srv, Config{CacheDir: dir})
	if got, _ := c2.Recognize(a); got != "text 1" || hits.Load() != 2 {
		t.Fatalf("after restart got %q with %d requests", got, hits.Load())
	}
	// A different model must not reuse another model's transcription.
	c3 := newTestClient(t, srv, Config{CacheDir: dir, Model: "other"})
	if got, _ := c3.Recognize(a); got != "text 3" {
		t.Fatalf("other model got %q", got)
	}
}

func TestRecognizeRetriesOnceOnServerError(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, chatJSON("ok"))
	}))
	defer srv.Close()
	c := newTestClient(t, srv, Config{})
	got, err := c.Recognize(parser.OCRImage{MIME: "image/png", Data: []byte("x")})
	if err != nil || got != "ok" || hits.Load() != 2 {
		t.Fatalf("got %q, %v after %d requests", got, err, hits.Load())
	}
}

func TestRecognizeDoesNotRetryClientErrors(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "model does not support images", http.StatusBadRequest)
	}))
	defer srv.Close()
	dir := t.TempDir()
	c := newTestClient(t, srv, Config{CacheDir: dir})
	img := parser.OCRImage{MIME: "image/png", Data: []byte("x")}
	if _, err := c.Recognize(img); err == nil || !strings.Contains(err.Error(), "status 400") {
		t.Fatalf("err = %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("requests = %d, want 1", hits.Load())
	}
	// Failures are not cached.
	_, _ = c.Recognize(img)
	if hits.Load() != 2 {
		t.Fatalf("failure was cached")
	}
	if _, err := c.Recognize(parser.OCRImage{MIME: "image/gif", Data: []byte("x")}); err == nil {
		t.Fatal("gif accepted")
	}
}

func TestRecognizeBoundsConcurrency(t *testing.T) {
	var inFlight, peak atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := inFlight.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		inFlight.Add(-1)
		fmt.Fprint(w, chatJSON("t"))
	}))
	defer srv.Close()
	c := newTestClient(t, srv, Config{Concurrency: 2})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _ = c.Recognize(parser.OCRImage{MIME: "image/png", Data: []byte{byte(i)}})
		}(i)
	}
	wg.Wait()
	if peak.Load() > 2 {
		t.Fatalf("peak concurrent requests = %d, want <= 2", peak.Load())
	}
}

func TestNewRejectsNonAirgapEndpoints(t *testing.T) {
	for _, ep := range []string{"https://10.0.0.5/v1/chat/completions", "http://8.8.8.8", "http://ocr.example.com", "http://u:p@127.0.0.1", "http://169.254.169.254"} {
		if _, err := New(Config{Endpoint: ep}); err == nil {
			t.Fatalf("endpoint %q accepted", ep)
		} else if !strings.Contains(err.Error(), "DOK3_OCR_ENDPOINT") {
			t.Fatalf("error for %q does not name the setting: %v", ep, err)
		}
	}
	c, err := New(Config{Endpoint: "http://192.168.0.20:8000"})
	if err != nil || c.Endpoint() != "http://192.168.0.20:8000/v1/chat/completions" || c.Model() != DefaultModel {
		t.Fatalf("lan endpoint: %v %+v", err, c)
	}
}
