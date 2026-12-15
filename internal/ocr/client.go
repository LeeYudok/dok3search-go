// Package ocr recognizes text in page images with an on-prem vision model
// served behind an OpenAI-compatible chat completions endpoint (vLLM,
// llama.cpp server, Ollama, LM Studio and similar). It implements
// parser.OCREngine and keeps a content-addressed disk cache so that rebuilding
// the index never sends the same image to the model twice.
package ocr

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/classifier"
	"github.com/LeeYudok/dok3search-go/internal/parser"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

const (
	// DefaultModel is the vision model name sent when none is configured.
	DefaultModel = "qwen2.5-vl-7b-instruct"
	// DefaultTimeout bounds one recognition request.
	DefaultTimeout = 120 * time.Second
	// DefaultConcurrency bounds simultaneous requests to the model server.
	DefaultConcurrency = 2
	// DefaultMaxTokens bounds the length of one page transcription.
	DefaultMaxTokens = 4096
	// DefaultPrompt asks for a verbatim transcription.
	DefaultPrompt = "Transcribe all text in this image exactly as written, in natural reading order. " +
		"Preserve line breaks and table rows. Keep Korean, English, numbers and symbols unchanged. " +
		"Output only the transcribed text, with no commentary. If there is no text, output nothing."

	maxResponseBytes = 4 << 20
	cacheVersion     = "v1"
)

// Config configures a Client.
type Config struct {
	// Endpoint is an http:// URL on loopback or RFC1918 (air-gap guard);
	// an empty path means /v1/chat/completions.
	Endpoint string
	Model    string
	// APIKey, when set, is sent as a Bearer token (vLLM --api-key).
	APIKey      string
	Prompt      string
	Timeout     time.Duration
	Concurrency int
	MaxTokens   int
	// CacheDir, when set, stores recognized text keyed by image content.
	CacheDir string
}

// Client is a parser.OCREngine backed by an OpenAI-compatible vision model.
type Client struct {
	endpoint  string
	model     string
	apiKey    string
	prompt    string
	maxTokens int
	cacheDir  string
	client    *http.Client
	slots     chan struct{}
	// retryDelay is the pause before the single retry of a failed request.
	retryDelay time.Duration
}

var _ parser.OCREngine = (*Client)(nil)

// New validates cfg and returns a Client.
func New(cfg Config) (*Client, error) {
	ep, err := classifier.ValidateAirgapEndpoint(cfg.Endpoint, "DOK3_OCR_ENDPOINT")
	if err != nil {
		return nil, err
	}
	c := &Client{
		endpoint:   ep,
		model:      strings.TrimSpace(cfg.Model),
		apiKey:     strings.TrimSpace(cfg.APIKey),
		prompt:     strings.TrimSpace(cfg.Prompt),
		maxTokens:  cfg.MaxTokens,
		cacheDir:   cfg.CacheDir,
		retryDelay: time.Second,
	}
	if c.model == "" {
		c.model = DefaultModel
	}
	if c.prompt == "" {
		c.prompt = DefaultPrompt
	}
	if c.maxTokens <= 0 {
		c.maxTokens = DefaultMaxTokens
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	n := cfg.Concurrency
	if n <= 0 {
		n = DefaultConcurrency
	}
	c.slots = make(chan struct{}, n)
	c.client = &http.Client{
		Timeout: timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return c, nil
}

// Endpoint returns the validated endpoint URL.
func (c *Client) Endpoint() string { return c.endpoint }

// Model returns the model name sent with each request.
func (c *Client) Model() string { return c.model }

type contentPart struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *imageURL `json:"image_url,omitempty"`
}

type imageURL struct {
	URL string `json:"url"`
}

type visionMsg struct {
	Role    string        `json:"role"`
	Content []contentPart `json:"content"`
}

type visionReq struct {
	Model       string      `json:"model"`
	Temperature float64     `json:"temperature"`
	MaxTokens   int         `json:"max_tokens"`
	Messages    []visionMsg `json:"messages"`
}

type chatResp struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

// Recognize returns the text in img, from the cache when the same image was
// recognized before with the same model and prompt.
func (c *Client) Recognize(img parser.OCRImage) (string, error) {
	if img.MIME != "image/png" && img.MIME != "image/jpeg" {
		return "", fmt.Errorf("ocr: unsupported image type %q", img.MIME)
	}
	key := c.cacheKey(img)
	if text, ok := c.cacheGet(key); ok {
		return text, nil
	}
	c.slots <- struct{}{}
	text, err := c.recognizeWithRetry(img)
	<-c.slots
	if err != nil {
		return "", err
	}
	c.cachePut(key, text)
	return text, nil
}

func (c *Client) recognizeWithRetry(img parser.OCRImage) (string, error) {
	text, err := c.request(img)
	var perm *permanentError
	if err == nil || errors.As(err, &perm) {
		return text, err
	}
	time.Sleep(c.retryDelay)
	return c.request(img)
}

// permanentError marks failures a retry cannot fix (4xx other than 429,
// malformed responses).
type permanentError struct{ msg string }

func (e *permanentError) Error() string { return e.msg }

func (c *Client) request(img parser.OCRImage) (string, error) {
	payload := visionReq{
		Model:       c.model,
		Temperature: 0,
		MaxTokens:   c.maxTokens,
		Messages: []visionMsg{{
			Role: "user",
			Content: []contentPart{
				{Type: "text", Text: c.prompt},
				{Type: "image_url", ImageURL: &imageURL{URL: "data:" + img.MIME + ";base64," + base64.StdEncoding.EncodeToString(img.Data)}},
			},
		}},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", &permanentError{msg: "ocr: encode request: " + err.Error()}
	}
	req, err := http.NewRequest(http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return "", &permanentError{msg: "ocr: build request: " + err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("ocr: request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return "", fmt.Errorf("ocr: read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		msg := fmt.Sprintf("ocr: model server returned status %d", resp.StatusCode)
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			return "", errors.New(msg)
		}
		return "", &permanentError{msg: msg}
	}
	var cr chatResp
	if err := json.Unmarshal(raw, &cr); err != nil || len(cr.Choices) == 0 {
		return "", &permanentError{msg: "ocr: invalid chat completions response"}
	}
	return cleanTranscription(cr.Choices[0].Message.Content), nil
}

// cleanTranscription drops a Markdown code fence some models wrap output in.
func cleanTranscription(s string) string {
	t := strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	if strings.HasPrefix(t, "```") && strings.HasSuffix(t, "```") && len(t) >= 6 {
		t = strings.TrimSuffix(t, "```")
		if nl := strings.IndexByte(t, '\n'); nl >= 0 {
			t = t[nl+1:]
		} else {
			t = ""
		}
		t = strings.TrimSpace(t)
	}
	return t
}

func (c *Client) cacheKey(img parser.OCRImage) string {
	h := sha256.New()
	for _, part := range []string{cacheVersion, c.model, c.prompt, img.MIME} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	h.Write(img.Data)
	return hex.EncodeToString(h.Sum(nil))
}

func (c *Client) cachePath(key string) string {
	return filepath.Join(c.cacheDir, key[:2], key+".txt")
}

func (c *Client) cacheGet(key string) (string, bool) {
	if c.cacheDir == "" {
		return "", false
	}
	b, err := os.ReadFile(c.cachePath(key))
	if err != nil {
		return "", false
	}
	return string(b), true
}

func (c *Client) cachePut(key, text string) {
	if c.cacheDir == "" {
		return
	}
	// A failed cache write only costs a repeat request later.
	_ = storage.AtomicWrite(c.cachePath(key), []byte(text))
}
