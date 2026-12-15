package classifier

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

const (
	// DefaultModel is the default offline OpenAI-compatible classifier model name.
	DefaultModel       = "qwen2.5-3b-instruct"
	llmTimeout         = 3 * time.Second
	maxPromptBodyRunes = 2000
)

// Result holds validated classification metadata returned by the offline LLM.
type Result struct {
	Category string
	Summary  string
	Tags     []string
	Keywords []string
}

// ValidateEndpoint enforces the air-gap SSRF guard: http:// ONLY, no userinfo,
// host must be localhost, ::1, 127.0.0.0/8, or RFC1918 private IPv4 (10/8, 172.16/12, 192.168/16).
func ValidateEndpoint(raw string) (string, error) {
	return ValidateAirgapEndpoint(raw, "DOK3_CLASSIFIER_ENDPOINT")
}

// ValidateAirgapEndpoint applies the ValidateEndpoint air-gap guard to the
// OpenAI-compatible endpoint configured by setting (named in errors), and
// defaults an empty path to /v1/chat/completions.
func ValidateAirgapEndpoint(raw, setting string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "http://") {
		return "", domain.NewError(domain.ErrKindInvalidInput, setting+" must use http:// (air-gap guard)")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return "", domain.NewError(domain.ErrKindInvalidInput, "invalid "+setting+" URL")
	}
	if u.User != nil {
		return "", domain.NewError(domain.ErrKindInvalidInput, setting+" must not include credentials")
	}
	host := u.Hostname()
	if !isAllowedAirgapHost(host) {
		return "", domain.NewError(domain.ErrKindInvalidInput, fmt.Sprintf("%s host %q rejected by air-gap guard (use localhost, ::1, 127.x, or RFC1918 IP)", setting, host))
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/v1/chat/completions"
	}
	return u.String(), nil
}

func isAllowedAirgapHost(host string) bool {
	if strings.EqualFold(host, "localhost") || host == "::1" {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	v4 := ip.To4()
	if v4 == nil {
		return ip.IsLoopback()
	}
	if v4.IsLoopback() {
		return true
	}
	// RFC1918: 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16 (rejects 169.254.0.0/16 metadata).
	return v4[0] == 10 ||
		(v4[0] == 172 && v4[1] >= 16 && v4[1] <= 31) ||
		(v4[0] == 192 && v4[1] == 168)
}

// OfflineLLMClassifier calls a validated local/LAN OpenAI-compatible chat completions endpoint.
type OfflineLLMClassifier struct {
	endpoint string
	model    string
	client   *http.Client
}

// NewOfflineLLMClassifier validates endpoint and constructs the classifier.
func NewOfflineLLMClassifier(endpointRaw, model string) (*OfflineLLMClassifier, error) {
	ep, err := ValidateEndpoint(endpointRaw)
	if err != nil {
		return nil, err
	}
	m := strings.TrimSpace(model)
	if m == "" {
		m = DefaultModel
	}
	return &OfflineLLMClassifier{
		endpoint: ep,
		model:    m,
		client: &http.Client{
			Timeout: llmTimeout,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

type chatMsg struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatReq struct {
	Model       string    `json:"model"`
	Temperature float64   `json:"temperature"`
	Messages    []chatMsg `json:"messages"`
}

type chatResp struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

type llmJSONPayload struct {
	Category string   `json:"category"`
	Summary  string   `json:"summary"`
	Tags     []string `json:"tags"`
	Keywords []string `json:"keywords"`
}

// Classify sends a bounded document excerpt to the local LLM and validates the JSON response.
func (c *OfflineLLMClassifier) Classify(doc domain.Document) (Result, error) {
	runes := []rune(doc.Body)
	if len(runes) > maxPromptBodyRunes {
		runes = runes[:maxPromptBodyRunes]
	}
	payload := chatReq{
		Model:       c.model,
		Temperature: 0,
		Messages: []chatMsg{
			{
				Role:    "system",
				Content: "Classify the document into JSON with keys: category (guide, manual, code, policy, design), summary (<=200 chars), tags (array of strings), keywords (array of strings).",
			},
			{
				Role:    "user",
				Content: fmt.Sprintf("Title: %s\n\n%s", doc.Title, string(runes)),
			},
		},
	}
	rawReq, err := json.Marshal(payload)
	if err != nil {
		return Result{}, err
	}
	resp, err := c.client.Post(c.endpoint, "application/json", bytes.NewReader(rawReq))
	if err != nil {
		return Result{}, fmt.Errorf("classifier request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Result{}, fmt.Errorf("classifier returned status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return Result{}, err
	}
	var cr chatResp
	if err := json.Unmarshal(body, &cr); err != nil || len(cr.Choices) == 0 {
		return Result{}, fmt.Errorf("invalid classifier response envelope")
	}
	var parsed llmJSONPayload
	if err := json.Unmarshal([]byte(cr.Choices[0].Message.Content), &parsed); err != nil {
		return Result{}, fmt.Errorf("invalid classifier JSON content: %w", err)
	}
	cat, err := domain.ValidateClassificationCategory(parsed.Category)
	if err != nil {
		return Result{}, err
	}
	sum, err := domain.ValidateClassificationSummary(parsed.Summary)
	if err != nil {
		return Result{}, err
	}
	tags, err := domain.NormalizeClassificationTerms("tags", parsed.Tags)
	if err != nil {
		return Result{}, err
	}
	kws, err := domain.NormalizeClassificationTerms("keywords", parsed.Keywords)
	if err != nil {
		return Result{}, err
	}
	return Result{Category: cat, Summary: sum, Tags: tags, Keywords: kws}, nil
}
