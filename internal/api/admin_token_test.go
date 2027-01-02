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

type fakeAdminPorts struct {
	triggered []domain.TriggerIndexJobRequest
	deleted   []string
}

func (f *fakeAdminPorts) ListIndexJobs() domain.IndexJobListResponse {
	return domain.IndexJobListResponse{Jobs: []domain.IndexJobRecord{}, ActiveEpoch: 1}
}

func (f *fakeAdminPorts) GetIndexJob(jobID string) (domain.IndexJobRecord, error) {
	return domain.IndexJobRecord{JobID: jobID, Mode: domain.IndexJobFull, State: domain.IndexJobSucceeded, SkippedFiles: []string{}}, nil
}

func (f *fakeAdminPorts) TriggerIndexJob(req domain.TriggerIndexJobRequest) (domain.IndexJobRecord, error) {
	f.triggered = append(f.triggered, req)
	return domain.IndexJobRecord{
		JobID:            "job-1",
		Trigger:          "manual",
		Mode:             domain.IndexJobFull,
		State:            domain.IndexJobSucceeded,
		IndexedDocuments: 1,
		Rebuilt:          true,
		ActiveEpoch:      1,
		SkippedFiles:     []string{},
	}, nil
}

func (f *fakeAdminPorts) ListSources() []domain.RegisteredSource {
	return []domain.RegisteredSource{{
		SourceID:        "local-markdown",
		Label:           "Local",
		Path:            "/tmp/local",
		Kind:            domain.SourceLocalDir,
		DefaultCategory: "guide",
		DefaultTag:      "docs",
	}}
}

func (f *fakeAdminPorts) CreateSource(req domain.CreateSourceRequest) (domain.RegisteredSource, error) {
	return domain.RegisteredSource{
		SourceID:        req.SourceID,
		Label:           req.Label,
		Path:            req.Path,
		Kind:            domain.SourceLocalDir,
		DefaultCategory: "guide",
		DefaultTag:      "docs",
	}, nil
}

func (f *fakeAdminPorts) DeleteSource(id string) error {
	f.deleted = append(f.deleted, id)
	return nil
}

func (f *fakeAdminPorts) UpdateClassification(id string, req domain.UpdateClassificationRequest) (domain.DocumentClassification, error) {
	return domain.DocumentClassification{DocumentID: id, Category: "guide", Tags: []string{}, Keywords: []string{}, Source: domain.ClassificationManual}, nil
}

func (f *fakeAdminPorts) UpsertDocument(id string, req domain.UpsertDocumentRequest) (domain.Document, error) {
	return domain.Document{ID: id, Title: req.Title, Body: req.Body}, nil
}

func (f *fakeAdminPorts) DeleteDocument(id string) (bool, error) {
	return true, nil
}

func setupAdminTokenServer(t *testing.T, authCfg auth.Config, defaultPrincipal domain.Principal, adminToken string, admin AdminPorts) *httptest.Server {
	t.Helper()
	ops, _ := domain.TryInternalScope("ops")
	docs := []domain.Document{
		{
			ID: "pub-1", RevisionID: "sha256:p1", SourceID: "local-markdown", Source: "local",
			Title: "Rust 소유권", Summary: "소유권 요약", Category: "guide",
			Tag: "rust", Tags: []string{"rust"}, Language: "ko", Version: "v1",
			SourceURI: "file:///pub-1.md", AclScope: domain.PublicScope(),
			Body: "Rust ownership and verifyUser guide",
		},
		{
			ID: "priv-1", RevisionID: "sha256:s1", SourceID: "local-markdown", Source: "local",
			Title: "Internal Secret", Summary: "Secret", Category: "policy",
			Tag: "secret", Tags: []string{"secret"}, Language: "en", Version: "v1",
			SourceURI: "file:///secret.md", AclScope: ops, Body: "top secret token",
		},
	}

	st := storage.NewInMemoryStore(docs)
	idx := index.NewInMemory("gen-token", analyzer.NewBuiltinEngine())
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
		AdminToken:       adminToken,
		StaticDir:        staticDir,
		Admin:            admin,
	})
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	return ts
}

func decodeAPIErrorCode(t *testing.T, body []byte) string {
	t.Helper()
	var envelope apiErrorEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decode error envelope: %v (body=%s)", err, body)
	}
	return envelope.Error.Code
}

func TestAdminTokenRequireAdminRoutes(t *testing.T) {
	token := strings.Repeat("k", 32)
	admin := &fakeAdminPorts{}
	ts := setupAdminTokenServer(t, auth.DefaultConfig(), domain.AnonymousPublic(), token, admin)

	cases := []struct {
		name       string
		method     string
		path       string
		body       string
		contentTyp string
		token      string
		origin     string
		wantStatus int
		wantCode   string
	}{
		{"list sources without token", http.MethodGet, "/api/v1/sources", "", "", "", "", http.StatusUnauthorized, "admin_token_required"},
		{"list sources with wrong token", http.MethodGet, "/api/v1/sources", "", "", "wrong-token", "", http.StatusUnauthorized, "invalid_admin_token"},
		{"list sources with right token", http.MethodGet, "/api/v1/sources", "", "", token, "", http.StatusOK, ""},
		{"post index job without token", http.MethodPost, "/api/v1/index/jobs", `{}`, "application/json", "", "", http.StatusUnauthorized, "admin_token_required"},
		{"post index job with wrong token", http.MethodPost, "/api/v1/index/jobs", `{}`, "application/json", "wrong-token", "", http.StatusUnauthorized, "invalid_admin_token"},
		{"post index job with right token", http.MethodPost, "/api/v1/index/jobs", `{}`, "application/json", token, "", http.StatusOK, ""},
		{"post index job with right token requires JSON", http.MethodPost, "/api/v1/index/jobs", `{}`, "text/plain", token, "", http.StatusBadRequest, "invalid_input"},
		{"delete source without token", http.MethodDelete, "/api/v1/sources/local-markdown", "", "", "", "", http.StatusUnauthorized, "admin_token_required"},
		{"delete source with wrong token", http.MethodDelete, "/api/v1/sources/local-markdown", "", "", "wrong-token", "", http.StatusUnauthorized, "invalid_admin_token"},
		{"delete source with right token", http.MethodDelete, "/api/v1/sources/local-markdown", "", "", token, "", http.StatusOK, ""},
		{"cross-site origin with right token", http.MethodGet, "/api/v1/sources", "", "", token, "https://evil.example", http.StatusForbidden, "forbidden"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, ts.URL+tc.path, strings.NewReader(tc.body))
			if err != nil {
				t.Fatalf("new request: %v", err)
			}
			if tc.contentTyp != "" {
				req.Header.Set("Content-Type", tc.contentTyp)
			}
			if tc.token != "" {
				req.Header.Set("X-Admin-Token", tc.token)
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("do request: %v", err)
			}
			defer resp.Body.Close()
			var buf bytes.Buffer
			_, _ = buf.ReadFrom(resp.Body)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body=%s)", resp.StatusCode, tc.wantStatus, buf.String())
			}
			if tc.wantCode != "" {
				if got := decodeAPIErrorCode(t, buf.Bytes()); got != tc.wantCode {
					t.Fatalf("error code = %q, want %q", got, tc.wantCode)
				}
			}
		})
	}
}

func TestAdminTokenNotConfiguredStaysForbidden(t *testing.T) {
	admin := &fakeAdminPorts{}
	ts := setupAdminTokenServer(t, auth.DefaultConfig(), domain.AnonymousPublic(), "", admin)
	for _, tokenHeader := range []string{"", strings.Repeat("k", 32)} {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/sources", nil)
		if tokenHeader != "" {
			req.Header.Set("X-Admin-Token", tokenHeader)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET sources: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("token header %q: status = %d, want 403", tokenHeader, resp.StatusCode)
		}
	}
}

func TestAdminTokenLocalAdminNeedsNoToken(t *testing.T) {
	admin := &fakeAdminPorts{}
	for _, configured := range []string{"", strings.Repeat("k", 32)} {
		ts := setupAdminTokenServer(t, auth.DefaultConfig(), domain.LocalAdmin(), configured, admin)
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/sources", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET sources: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("configured token %q: status = %d, want 200", configured, resp.StatusCode)
		}
	}
}

func TestAdminTokenDoesNotWidenVisibility(t *testing.T) {
	token := strings.Repeat("k", 32)
	ts := setupAdminTokenServer(t, auth.DefaultConfig(), domain.AnonymousPublic(), token, &fakeAdminPorts{})

	type searchResult struct {
		TotalHits int `json:"total_hits"`
	}
	searchWith := func(header bool, query string) searchResult {
		body := `{"query":"` + query + `","limit":10}`
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/search", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if header {
			req.Header.Set("X-Admin-Token", token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("search %q: %v", query, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("search %q status = %d", query, resp.StatusCode)
		}
		var out searchResult
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode search: %v", err)
		}
		return out
	}

	for _, query := range []string{"ownership", "secret"} {
		anon := searchWith(false, query)
		withToken := searchWith(true, query)
		if anon != withToken {
			t.Fatalf("search %q differs: anonymous=%+v token=%+v", query, anon, withToken)
		}
	}
	if got := searchWith(true, "secret").TotalHits; got != 0 {
		t.Fatalf("non-public document leaked through token search: total_hits=%d", got)
	}

	authMe := func(header bool) authMeResponse {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/auth/me", nil)
		if header {
			req.Header.Set("X-Admin-Token", token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("auth/me: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("auth/me status = %d", resp.StatusCode)
		}
		var out authMeResponse
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode auth/me: %v", err)
		}
		return out
	}
	anonMe := authMe(false)
	tokenMe := authMe(true)
	if anonMe.Subject != tokenMe.Subject || anonMe.IsAdmin != tokenMe.IsAdmin || strings.Join(anonMe.AllowedScopes, ",") != strings.Join(tokenMe.AllowedScopes, ",") {
		t.Fatalf("auth/me differs: anonymous=%+v token=%+v", anonMe, tokenMe)
	}
	if tokenMe.IsAdmin {
		t.Fatal("admin token must not make auth/me claim admin")
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/documents/priv-1", nil)
	req.Header.Set("X-Admin-Token", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET priv-1: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("GET priv-1 with admin token status = %d, want 403", resp.StatusCode)
	}
}

func TestAdminTokenWithFailedPrincipalResolution(t *testing.T) {
	token := strings.Repeat("k", 32)
	bearerCfg, err := auth.ParseConfig("bearer", "", "", "user-token:reader:public")
	if err != nil {
		t.Fatalf("ParseConfig bearer: %v", err)
	}
	trustedCfg, err := auth.ParseConfig("trusted_header", "", "", "")
	if err != nil {
		t.Fatalf("ParseConfig trusted_header: %v", err)
	}

	cases := []struct {
		name       string
		authCfg    auth.Config
		headers    map[string]string
		wantStatus int
		wantCode   string
	}{
		{
			name:       "bearer missing credentials accepts valid admin token",
			authCfg:    bearerCfg,
			headers:    map[string]string{"X-Admin-Token": token},
			wantStatus: http.StatusOK,
		},
		{
			name:       "bearer missing credentials without admin token keeps 401",
			authCfg:    bearerCfg,
			headers:    nil,
			wantStatus: http.StatusUnauthorized,
			wantCode:   "unauthorized",
		},
		{
			name:       "bearer missing credentials with wrong admin token keeps 401",
			authCfg:    bearerCfg,
			headers:    map[string]string{"X-Admin-Token": "wrong-token"},
			wantStatus: http.StatusUnauthorized,
			wantCode:   "unauthorized",
		},
		{
			name:       "bearer non-admin user accepts valid admin token",
			authCfg:    bearerCfg,
			headers:    map[string]string{"Authorization": "Bearer user-token", "X-Admin-Token": token},
			wantStatus: http.StatusOK,
		},
		{
			name:       "trusted header missing user accepts valid admin token",
			authCfg:    trustedCfg,
			headers:    map[string]string{"X-Admin-Token": token},
			wantStatus: http.StatusOK,
		},
		{
			name:       "trusted header missing user without admin token keeps 401",
			authCfg:    trustedCfg,
			headers:    nil,
			wantStatus: http.StatusUnauthorized,
			wantCode:   "unauthorized",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := setupAdminTokenServer(t, tc.authCfg, domain.AnonymousPublic(), token, &fakeAdminPorts{})
			req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/sources", nil)
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("GET sources: %v", err)
			}
			defer resp.Body.Close()
			var buf bytes.Buffer
			_, _ = buf.ReadFrom(resp.Body)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body=%s)", resp.StatusCode, tc.wantStatus, buf.String())
			}
			if tc.wantCode != "" {
				if got := decodeAPIErrorCode(t, buf.Bytes()); got != tc.wantCode {
					t.Fatalf("error code = %q, want %q", got, tc.wantCode)
				}
			}
		})
	}
}
