// Package embedding ranks documents with a local OpenAI-compatible embedding
// model instead of the built-in hash embedding (#57).
package embedding

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"

	"github.com/LeeYudok/dok3search-go/internal/classifier"
)

const (
	defaultDimensions = 1024
	maxDimensions     = 8192
	batchSize         = 16
	maxResponseBytes  = 32 << 20
)

// errRejected marks a request the server will not accept however often it is sent.
var errRejected = errors.New("embedding: request rejected")

type client struct {
	endpoint, model, apiKey string
	dims                    int
	http                    *http.Client
}

func newClient(cfg Config) (*client, error) {
	ep, err := classifier.ValidateAirgapEndpoint(cfg.Endpoint, "DOK3_EMBEDDING_ENDPOINT")
	if err != nil {
		return nil, err
	}
	if u, err := url.Parse(strings.TrimSpace(cfg.Endpoint)); err == nil && strings.Trim(u.Path, "/") == "" {
		u.Path = "/v1/embeddings"
		ep = u.String()
	}
	return &client{
		endpoint: ep, model: cfg.Model, apiKey: cfg.APIKey, dims: cfg.Dimensions,
		http: &http.Client{
			// No proxy: the text must not leave the configured host.
			Transport:     &http.Transport{},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// queryText adds the instruction Qwen3-Embedding expects on queries only.
func (c *client) queryText(q string) string {
	if strings.Contains(strings.ToLower(c.model), "qwen3-embedding") {
		return "Instruct: Given a web search query, retrieve relevant passages that answer the query\nQuery:" + q
	}
	return q
}

// embed returns one unit vector of c.dims values per text.
func (c *client) embed(ctx context.Context, texts []string) ([][]float32, error) {
	body, err := json.Marshal(struct {
		Model string   `json:"model"`
		Input []string `json:"input"`
	}{c.model, texts})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, err
	}
	switch {
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusRequestEntityTooLarge || resp.StatusCode == http.StatusUnprocessableEntity:
		return nil, errRejected
	case resp.StatusCode != http.StatusOK:
		return nil, errors.New("embedding: server returned " + resp.Status)
	}
	var got struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		return nil, errors.New("embedding: invalid response")
	}
	out := make([][]float32, len(texts))
	for _, d := range got.Data {
		if d.Index < 0 || d.Index >= len(out) || len(d.Embedding) < c.dims {
			return nil, errors.New("embedding: response does not match the request or DOK3_EMBEDDING_DIMENSIONS")
		}
		v := d.Embedding[:c.dims]
		sum := 0.0
		for _, x := range v {
			sum += float64(x) * float64(x)
		}
		if sum == 0 || math.IsNaN(sum) || math.IsInf(sum, 0) {
			return nil, errors.New("embedding: unusable vector")
		}
		for i := range v {
			v[i] = float32(float64(v[i]) / math.Sqrt(sum))
		}
		out[d.Index] = v
	}
	for _, v := range out {
		if v == nil {
			return nil, errors.New("embedding: vector missing in response")
		}
	}
	return out, nil
}
