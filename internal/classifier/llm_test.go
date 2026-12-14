package classifier

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func TestValidateEndpointAirgapGuard(t *testing.T) {
	allowed := []string{
		"http://127.0.0.1:11434",
		"http://localhost:8000/v1/chat/completions",
		"http://[::1]:8081",
		"http://10.0.1.5:8080",
		"http://172.16.0.10:8080",
		"http://192.168.1.20:8080",
	}
	for _, ep := range allowed {
		if _, err := ValidateEndpoint(ep); err != nil {
			t.Errorf("ValidateEndpoint(%q) rejected valid airgap endpoint: %v", ep, err)
		}
	}

	rejected := []string{
		"https://127.0.0.1:8080",
		"http://169.254.169.254/latest/meta-data",
		"http://8.8.8.8:8080",
		"http://api.openai.com/v1/chat/completions",
		"http://user:pass@127.0.0.1:8080",
	}
	for _, ep := range rejected {
		if _, err := ValidateEndpoint(ep); err == nil {
			t.Errorf("ValidateEndpoint(%q) accepted forbidden endpoint", ep)
		}
	}
}

func TestOfflineLLMClassifierMock(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"category\":\"policy\",\"summary\":\"Airgap security policy\",\"tags\":[\"security\",\"airgap\"],\"keywords\":[\"tls\"]}"}}]}`)
	}))
	defer ts.Close()

	cls, err := NewOfflineLLMClassifier(ts.URL+"/v1/chat/completions", "qwen2.5-3b-instruct")
	if err != nil {
		t.Fatalf("NewOfflineLLMClassifier: %v", err)
	}
	res, err := cls.Classify(domain.Document{Title: "Security", Body: "Airgap TLS policy"})
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	if res.Category != "policy" || len(res.Tags) != 2 {
		t.Fatalf("unexpected classify result: %+v", res)
	}
}
