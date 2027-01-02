package api

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/auth"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/search"
)

const cspPolicy = "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-src 'self'; object-src 'none'; frame-ancestors 'none'"

// AdminPorts optionally enables durable admin mutations, jobs, and source management.
type AdminPorts interface {
	ListIndexJobs() domain.IndexJobListResponse
	GetIndexJob(jobID string) (domain.IndexJobRecord, error)
	TriggerIndexJob(req domain.TriggerIndexJobRequest) (domain.IndexJobRecord, error)
	ListSources() []domain.RegisteredSource
	CreateSource(req domain.CreateSourceRequest) (domain.RegisteredSource, error)
	DeleteSource(id string) error
	UpdateClassification(id string, req domain.UpdateClassificationRequest) (domain.DocumentClassification, error)
	UpsertDocument(id string, req domain.UpsertDocumentRequest) (domain.Document, error)
	DeleteDocument(id string) (bool, error)
}

// Config configures the HTTP router.
type Config struct {
	Search           *search.Service
	DefaultPrincipal domain.Principal
	Mode             string
	Auth             auth.Config
	AdminToken       string
	StaticDir        string
	ManualDir        string // the built documentation site
	Admin            AdminPorts
	ExtraRoutes      func(mux *http.ServeMux)
}

// NewHandler constructs the complete dok3search-compatible HTTP handler.
func NewHandler(cfg Config) http.Handler {
	if cfg.Mode == "" {
		cfg.Mode = "in-memory-go"
	}
	if len(cfg.DefaultPrincipal.AllowedScopes) == 0 {
		cfg.DefaultPrincipal = domain.AnonymousPublic()
	}
	s := &server{
		cfg:     cfg,
		metrics: &httpMetrics{},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /health/ready", s.handleHealth)
	mux.HandleFunc("GET /metrics", s.handleMetrics)
	mux.HandleFunc("GET /api/v1/auth/me", s.handleAuthMe)
	mux.HandleFunc("GET /api/v1/corpora", s.handleCorpora)
	mux.HandleFunc("POST /api/v1/search", s.handleSearch)
	mux.HandleFunc("POST /api/v1/files", s.handleLookupFiles)
	mux.HandleFunc("POST /api/v1/search/analyze", s.handleAnalyze)
	mux.HandleFunc("GET /api/v1/search/recommendations", s.handleRecommendations)

	mux.HandleFunc("GET /api/v1/documents/{id}/original", s.handleGetOriginal)
	mux.HandleFunc("GET /api/v1/documents/{id}/assets/{path...}", s.handleGetAsset)
	mux.HandleFunc("GET /api/v1/documents/{id}/sections/{sid}", s.handleGetSection)
	mux.HandleFunc("GET /api/v1/documents/{id}/classification", s.handleGetClassification)
	mux.HandleFunc("PATCH /api/v1/documents/{id}/classification", s.requireAdmin(true, s.handleUpdateClassification))
	mux.HandleFunc("GET /api/v1/documents/{id}", s.handleGetDocument)
	mux.HandleFunc("PUT /api/v1/documents/{id}", s.requireAdmin(true, s.handleUpsertDocument))
	mux.HandleFunc("DELETE /api/v1/documents/{id}", s.requireAdmin(false, s.handleDeleteDocument))

	mux.HandleFunc("GET /api/v1/index/jobs", s.requireAdmin(false, s.handleListIndexJobs))
	mux.HandleFunc("POST /api/v1/index/jobs", s.requireAdmin(true, s.handleTriggerIndexJob))
	mux.HandleFunc("GET /api/v1/index/jobs/{job_id}", s.requireAdmin(false, s.handleGetIndexJob))

	mux.HandleFunc("GET /api/v1/sources", s.requireAdmin(false, s.handleListSources))
	mux.HandleFunc("POST /api/v1/sources", s.requireAdmin(true, s.handleCreateSource))
	mux.HandleFunc("DELETE /api/v1/sources/{id}", s.requireAdmin(false, s.handleDeleteSource))

	mux.HandleFunc("/api", s.handleAPINotFound)
	mux.HandleFunc("/api/", s.handleAPINotFound)
	if cfg.ExtraRoutes != nil {
		cfg.ExtraRoutes(mux)
	}
	mux.HandleFunc("GET /docs", s.handleOldDocumentPage)
	mux.HandleFunc("GET /docs/{id...}", s.handleOldDocumentPage)
	mux.HandleFunc("GET /docs/latest/{path...}", s.handleManual)
	mux.HandleFunc("/", s.handleSPAFallback)

	return s.wrapMiddleware(mux)
}

type server struct {
	cfg      Config
	metrics  *httpMetrics
	gzipPool sync.Pool
}

func (s *server) getGzipWriter(w io.Writer) *gzip.Writer {
	if v := s.gzipPool.Get(); v != nil {
		if gz, ok := v.(*gzip.Writer); ok {
			gz.Reset(w)
			return gz
		}
	}
	gz, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
	if err != nil {
		return gzip.NewWriter(w)
	}
	return gz
}

func (s *server) putGzipWriter(gz *gzip.Writer) {
	_ = gz.Close()
	gz.Reset(io.Discard)
	s.gzipPool.Put(gz)
}

func shouldSkipGzip(path string) bool {
	if strings.HasSuffix(path, "/original") {
		return true
	}
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".woff2", ".woff", ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp", ".avif", ".gz", ".br", ".zip", ".pdf":
		return true
	default:
		return false
	}
}

func (s *server) wrapMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", cspPolicy)

		rw := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") && !shouldSkipGzip(r.URL.Path) {
			gz := s.getGzipWriter(rw)
			defer s.putGzipWriter(gz)
			rw.Header().Set("Content-Encoding", "gzip")
			rw.Header().Add("Vary", "Accept-Encoding")
			next.ServeHTTP(&gzipResponseWriter{ResponseWriter: rw, w: gz}, r)
		} else {
			next.ServeHTTP(rw, r)
		}
		s.metrics.observe(rw.status >= 400, time.Since(start))
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

type gzipResponseWriter struct {
	http.ResponseWriter
	w *gzip.Writer
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	return g.w.Write(p)
}

type apiErrorEnvelope struct {
	Error apiErrorBody `json:"error"`
}

type apiErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeJSON[T any](w http.ResponseWriter, status int, payload T) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, err error) {
	if errors.Is(err, auth.ErrUnauthorized) {
		writeJSON(w, http.StatusUnauthorized, apiErrorEnvelope{
			Error: apiErrorBody{Code: "unauthorized", Message: err.Error()},
		})
		return
	}
	var domErr *domain.Error
	if errors.As(err, &domErr) {
		status := http.StatusInternalServerError
		switch domErr.Kind {
		case domain.ErrKindInvalidInput:
			status = http.StatusBadRequest
		case domain.ErrKindForbidden:
			status = http.StatusForbidden
		case domain.ErrKindNotFound:
			status = http.StatusNotFound
		}
		writeJSON(w, status, apiErrorEnvelope{
			Error: apiErrorBody{Code: domErr.Code(), Message: domErr.Error()},
		})
		return
	}
	writeJSON(w, http.StatusInternalServerError, apiErrorEnvelope{
		Error: apiErrorBody{Code: "internal_error", Message: err.Error()},
	})
}

func (s *server) resolvePrincipal(r *http.Request) (domain.Principal, error) {
	return s.cfg.Auth.ResolvePrincipal(r, s.cfg.DefaultPrincipal)
}

func (s *server) requireAdmin(requireJSON bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, authErr := s.resolvePrincipal(r)
		allowed := authErr == nil && p.IsAdmin
		if !allowed {
			if s.cfg.AdminToken == "" {
				if authErr != nil {
					writeError(w, authErr)
					return
				}
				writeError(w, domain.NewError(domain.ErrKindForbidden, "admin privileges required"))
				return
			}
			token := r.Header.Get("X-Admin-Token")
			if token == "" {
				if authErr != nil {
					writeError(w, authErr)
					return
				}
				writeAdminTokenError(w, "admin_token_required", "admin token required")
				return
			}
			if !adminTokenMatches(token, s.cfg.AdminToken) {
				if authErr != nil {
					writeError(w, authErr)
					return
				}
				writeAdminTokenError(w, "invalid_admin_token", "invalid admin token")
				return
			}
		}
		if err := validateAdminOrigin(r); err != nil {
			writeError(w, err)
			return
		}
		if requireJSON {
			ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
			if !strings.HasPrefix(ct, "application/json") {
				writeError(w, domain.NewError(domain.ErrKindInvalidInput, "Content-Type must be application/json"))
				return
			}
		}
		next(w, r)
	}
}

func writeAdminTokenError(w http.ResponseWriter, code, message string) {
	writeJSON(w, http.StatusUnauthorized, apiErrorEnvelope{
		Error: apiErrorBody{Code: code, Message: message},
	})
}

func adminTokenMatches(got, want string) bool {
	if got == "" || want == "" {
		return false
	}
	gotDigest := sha256.Sum256([]byte(got))
	wantDigest := sha256.Sum256([]byte(want))
	return subtle.ConstantTimeCompare(gotDigest[:], wantDigest[:]) == 1
}

func validateAdminOrigin(r *http.Request) error {
	if sfs := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); sfs != "" {
		if sfs != "same-origin" && sfs != "same-site" && sfs != "none" {
			return domain.NewError(domain.ErrKindForbidden, "cross-site admin request rejected")
		}
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		u, err := url.Parse(origin)
		if err != nil {
			return domain.NewError(domain.ErrKindForbidden, "invalid Origin header")
		}
		host := u.Hostname()
		if host != "localhost" && host != "127.0.0.1" && host != "::1" {
			return domain.NewError(domain.ErrKindForbidden, "non-loopback Origin rejected")
		}
	}
	return nil
}

func isLoopbackRemote(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.cfg.Search.HealthReady(s.cfg.Mode))
}

func (s *server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackRemote(r.RemoteAddr) {
		writeError(w, domain.NewError(domain.ErrKindForbidden, "metrics are restricted to loopback clients"))
		return
	}
	if err := validateAdminOrigin(r); err != nil {
		writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, s.metrics.render())
}

type authMeResponse struct {
	Subject       string   `json:"subject"`
	AllowedScopes []string `json:"allowed_scopes"`
	IsAdmin       bool     `json:"is_admin"`
}

func (s *server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	p, err := s.resolvePrincipal(r)
	if err != nil {
		writeError(w, err)
		return
	}
	scopes := make([]string, len(p.AllowedScopes))
	for i, sc := range p.AllowedScopes {
		scopes[i] = sc.String()
	}
	writeJSON(w, http.StatusOK, authMeResponse{
		Subject:       p.Subject,
		AllowedScopes: scopes,
		IsAdmin:       p.IsAdmin,
	})
}

func (s *server) handleCorpora(w http.ResponseWriter, r *http.Request) {
	p, err := s.resolvePrincipal(r)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.cfg.Search.ListCorpora(p, s.cfg.Mode))
}

type searchAPIPayload struct {
	domain.SearchRequest
	Cursor *string `json:"cursor,omitempty"`
}

type searchAPIResponse struct {
	domain.SearchResponse
	NextCursor *string `json:"next_cursor,omitempty"`
}

func (s *server) handleSearch(w http.ResponseWriter, r *http.Request) {
	p, err := s.resolvePrincipal(r)
	if err != nil {
		writeError(w, err)
		return
	}
	var payload searchAPIPayload
	if err := decodeJSONBody(r, &payload); err != nil {
		writeError(w, err)
		return
	}
	req := payload.SearchRequest.Normalized()
	if payload.Cursor != nil && *payload.Cursor != "" {
		page, err := decodeSearchCursor(*payload.Cursor, req)
		if err != nil {
			writeError(w, err)
			return
		}
		req.Page = page
	}
	resp, err := s.cfg.Search.Search(p, req)
	if err != nil {
		writeError(w, err)
		return
	}
	var nextCursor *string
	if resp.Page < resp.TotalPages {
		c := encodeSearchCursor(resp.Page+1, req)
		nextCursor = &c
	}
	writeJSON(w, http.StatusOK, searchAPIResponse{
		SearchResponse: resp,
		NextCursor:     nextCursor,
	})
}

func searchFingerprint(req domain.SearchRequest) uint64 {
	stable := req
	stable.Page = 1
	raw, _ := json.Marshal(stable)
	var hash uint64 = 0xcbf29ce484222325
	for _, b := range raw {
		hash ^= uint64(b)
		hash *= 0x00000100000001b3
	}
	return hash
}

func encodeSearchCursor(page int, req domain.SearchRequest) string {
	fp := searchFingerprint(req)
	return fmt.Sprintf("v1:%016x:%016x", uint64(page)^fp, fp)
}

func decodeSearchCursor(cursor string, req domain.SearchRequest) (int, error) {
	invalid := domain.NewError(domain.ErrKindInvalidInput, "invalid search cursor")
	rest, ok := strings.CutPrefix(cursor, "v1:")
	if !ok {
		return 0, invalid
	}
	encStr, fpStr, ok := strings.Cut(rest, ":")
	if !ok {
		return 0, invalid
	}
	enc, err1 := strconv.ParseUint(encStr, 16, 64)
	fp, err2 := strconv.ParseUint(fpStr, 16, 64)
	if err1 != nil || err2 != nil {
		return 0, invalid
	}
	page := int(enc ^ fp)
	if page <= 0 || fp != searchFingerprint(req) {
		return 0, invalid
	}
	return page, nil
}

func (s *server) handleLookupFiles(w http.ResponseWriter, r *http.Request) {
	p, err := s.resolvePrincipal(r)
	if err != nil {
		writeError(w, err)
		return
	}
	var req domain.FileBatchRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, err)
		return
	}
	req = req.Normalized()
	if err := req.Validate(); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.cfg.Search.LookupFiles(p, req))
}

type analyzeSearchRequest struct {
	Text             string `json:"text"`
	SplitIdentifiers *bool  `json:"split_identifiers,omitempty"`
	CharNgrams       *bool  `json:"char_ngrams,omitempty"`
}

type analyzeSearchResponse struct {
	Profile              string   `json:"profile"`
	AnalyzerVersion      uint64   `json:"analyzer_version"`
	NormalizedQueryTerms []string `json:"normalized_query_terms"`
	Terms                []string `json:"terms"`
	CharNgrams           []string `json:"char_ngrams"`
}

func (s *server) handleAnalyze(w http.ResponseWriter, r *http.Request) {
	var req analyzeSearchRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, err)
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		writeError(w, domain.NewError(domain.ErrKindInvalidInput, "text must not be empty"))
		return
	}
	if len(req.Text) > 65536 {
		writeError(w, domain.NewError(domain.ErrKindInvalidInput, "text exceeds maximum of 65536 bytes"))
		return
	}
	splitIDs := req.SplitIdentifiers == nil || *req.SplitIdentifiers
	charGrams := req.CharNgrams == nil || *req.CharNgrams
	eng := s.cfg.Search.Engine()
	analyzed := eng.AnalyzeText(req.Text, analyzer.AnalyzeOptions{
		SplitIdentifiers: splitIDs,
		CharNgrams:       charGrams,
	})
	writeJSON(w, http.StatusOK, analyzeSearchResponse{
		Profile:              string(eng.Profile()),
		AnalyzerVersion:      eng.Version(),
		NormalizedQueryTerms: eng.NormalizeQueryTerms(req.Text),
		Terms:                analyzed.Terms,
		CharNgrams:           analyzed.CharNgrams,
	})
}

func (s *server) handleRecommendations(w http.ResponseWriter, r *http.Request) {
	p, err := s.resolvePrincipal(r)
	if err != nil {
		writeError(w, err)
		return
	}
	q := r.URL.Query().Get("q")
	var catPtr *string
	if c := strings.TrimSpace(r.URL.Query().Get("category")); c != "" {
		catPtr = &c
	}
	limit := 8
	if rawLimit := r.URL.Query().Get("limit"); rawLimit != "" {
		v, err := strconv.Atoi(rawLimit)
		if err != nil {
			writeError(w, domain.NewError(domain.ErrKindInvalidInput, "invalid limit parameter"))
			return
		}
		limit = v
	}
	writeJSON(w, http.StatusOK, s.cfg.Search.RecommendTerms(p, q, catPtr, limit))
}

func (s *server) handleGetDocument(w http.ResponseWriter, r *http.Request) {
	p, err := s.resolvePrincipal(r)
	if err != nil {
		writeError(w, err)
		return
	}
	detail, err := s.cfg.Search.GetDocument(p, r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *server) handleGetOriginal(w http.ResponseWriter, r *http.Request) {
	p, err := s.resolvePrincipal(r)
	if err != nil {
		writeError(w, err)
		return
	}
	payload, err := s.cfg.Search.GetOriginal(p, r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	fname := safeAttachmentFilename(payload.Filename)
	if r.URL.Query().Get("inline") == "1" &&
		strings.EqualFold(filepath.Ext(payload.Filename), ".pdf") &&
		bytes.HasPrefix(payload.Bytes, []byte("%PDF-")) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s"`, fname))
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'self'; frame-ancestors 'self'")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload.Bytes)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, fname))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload.Bytes)
}

func assetContentType(filename string) (string, bool) {
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".png":
		return "image/png", true
	case ".jpg", ".jpeg":
		return "image/jpeg", true
	case ".gif":
		return "image/gif", true
	case ".webp":
		return "image/webp", true
	case ".svg":
		return "image/svg+xml", true
	case ".bmp":
		return "image/bmp", true
	case ".avif":
		return "image/avif", true
	default:
		return "", false
	}
}

func (s *server) handleGetAsset(w http.ResponseWriter, r *http.Request) {
	p, err := s.resolvePrincipal(r)
	if err != nil {
		writeError(w, err)
		return
	}
	assetPath := r.PathValue("path")
	payload, err := s.cfg.Search.GetAsset(p, r.PathValue("id"), assetPath)
	if err != nil {
		writeError(w, err)
		return
	}
	ct, ok := assetContentType(payload.Filename)
	if !ok {
		writeError(w, domain.NewError(domain.ErrKindNotFound, "unsupported asset type"))
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if ct == "image/svg+xml" {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload.Bytes)
}

func (s *server) handleGetSection(w http.ResponseWriter, r *http.Request) {
	p, err := s.resolvePrincipal(r)
	if err != nil {
		writeError(w, err)
		return
	}
	req := domain.SectionReadRequest{
		DocumentID: r.PathValue("id"),
		SectionID:  r.PathValue("sid"),
		MaxChars:   domain.DefaultSectionMaxChars,
	}
	if rawCursor := r.URL.Query().Get("cursor"); rawCursor != "" {
		v, err := strconv.Atoi(rawCursor)
		if err != nil {
			writeError(w, domain.NewError(domain.ErrKindInvalidInput, "invalid cursor parameter"))
			return
		}
		req.Cursor = &v
	}
	if rawMax := r.URL.Query().Get("max_chars"); rawMax != "" {
		v, err := strconv.Atoi(rawMax)
		if err != nil {
			writeError(w, domain.NewError(domain.ErrKindInvalidInput, "invalid max_chars parameter"))
			return
		}
		req.MaxChars = v
	}
	resp, err := s.cfg.Search.GetSection(p, req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) handleGetClassification(w http.ResponseWriter, r *http.Request) {
	p, err := s.resolvePrincipal(r)
	if err != nil {
		writeError(w, err)
		return
	}
	cls, err := s.cfg.Search.GetClassification(p, r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cls)
}

func (s *server) handleUpdateClassification(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Admin == nil {
		writeError(w, domain.NewError(domain.ErrKindInvalidInput, "classification updates require persistent admin mode"))
		return
	}
	var req domain.UpdateClassificationRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, err)
		return
	}
	cls, err := s.cfg.Admin.UpdateClassification(r.PathValue("id"), req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cls)
}

func (s *server) handleUpsertDocument(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Admin == nil {
		writeError(w, domain.NewError(domain.ErrKindInvalidInput, "document mutations require persistent mode (DOK3_SOURCE_DIR + DOK3_DATA_DIR)"))
		return
	}
	var req domain.UpsertDocumentRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, err)
		return
	}
	doc, err := s.cfg.Admin.UpsertDocument(r.PathValue("id"), req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, doc)
}

type deleteDocResponse struct {
	DocumentID string `json:"document_id"`
	Deleted    bool   `json:"deleted"`
}

func (s *server) handleDeleteDocument(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Admin == nil {
		writeError(w, domain.NewError(domain.ErrKindInvalidInput, "document mutations require persistent mode (DOK3_SOURCE_DIR + DOK3_DATA_DIR)"))
		return
	}
	id := r.PathValue("id")
	deleted, err := s.cfg.Admin.DeleteDocument(id)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, deleteDocResponse{DocumentID: id, Deleted: deleted})
}

func (s *server) handleListIndexJobs(w http.ResponseWriter, _ *http.Request) {
	if s.cfg.Admin == nil {
		writeError(w, domain.NewError(domain.ErrKindInvalidInput, "index jobs require persistent mode"))
		return
	}
	writeJSON(w, http.StatusOK, s.cfg.Admin.ListIndexJobs())
}

func (s *server) handleTriggerIndexJob(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Admin == nil {
		writeError(w, domain.NewError(domain.ErrKindInvalidInput, "index jobs require persistent mode"))
		return
	}
	var req domain.TriggerIndexJobRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, err)
		return
	}
	rec, err := s.cfg.Admin.TriggerIndexJob(req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *server) handleGetIndexJob(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Admin == nil {
		writeError(w, domain.NewError(domain.ErrKindInvalidInput, "index jobs require persistent mode"))
		return
	}
	rec, err := s.cfg.Admin.GetIndexJob(r.PathValue("job_id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

type sourceListResponse struct {
	Sources []domain.RegisteredSource `json:"sources"`
}

func (s *server) handleListSources(w http.ResponseWriter, _ *http.Request) {
	if s.cfg.Admin == nil {
		writeError(w, domain.NewError(domain.ErrKindInvalidInput, "sources require persistent mode"))
		return
	}
	srcs := s.cfg.Admin.ListSources()
	if srcs == nil {
		srcs = []domain.RegisteredSource{}
	}
	writeJSON(w, http.StatusOK, sourceListResponse{Sources: srcs})
}

func (s *server) handleCreateSource(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Admin == nil {
		writeError(w, domain.NewError(domain.ErrKindInvalidInput, "sources require persistent mode"))
		return
	}
	var req domain.CreateSourceRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeError(w, err)
		return
	}
	src, err := s.cfg.Admin.CreateSource(req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, src)
}

type deleteSourceResponse struct {
	SourceID         string  `json:"source_id"`
	Deleted          bool    `json:"deleted"`
	DeletedDocuments int     `json:"deleted_documents"`
	ActiveGeneration *string `json:"active_generation"`
	ActiveEpoch      uint64  `json:"active_epoch"`
}

func (s *server) handleDeleteSource(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Admin == nil {
		writeError(w, domain.NewError(domain.ErrKindInvalidInput, "sources require persistent mode"))
		return
	}
	id := r.PathValue("id")
	documents := 0
	for _, src := range s.cfg.Admin.ListSources() {
		if src.SourceID == id {
			documents = src.DocumentCount
		}
	}
	if err := s.cfg.Admin.DeleteSource(id); err != nil {
		writeError(w, err)
		return
	}
	active := s.cfg.Admin.ListIndexJobs()
	writeJSON(w, http.StatusOK, deleteSourceResponse{
		SourceID:         id,
		Deleted:          true,
		DeletedDocuments: documents,
		ActiveGeneration: active.ActiveGeneration,
		ActiveEpoch:      active.ActiveEpoch,
	})
}

func (s *server) handleAPINotFound(w http.ResponseWriter, _ *http.Request) {
	writeError(w, domain.NewError(domain.ErrKindNotFound, "api route not found"))
}

func (s *server) handleSPAFallback(w http.ResponseWriter, r *http.Request) {
	if s.cfg.StaticDir == "" {
		http.NotFound(w, r)
		return
	}
	indexPath := filepath.Join(s.cfg.StaticDir, "index.html")
	if _, err := os.Stat(indexPath); err != nil {
		http.NotFound(w, r)
		return
	}
	cleanPath := strings.TrimLeft(filepath.ToSlash(filepath.Clean("/"+r.URL.Path)), "/")
	if cleanPath != "" {
		root, err := os.OpenRoot(s.cfg.StaticDir)
		if err == nil {
			defer root.Close()
			if st, statErr := root.Stat(cleanPath); statErr == nil && !st.IsDir() {
				if strings.HasPrefix(cleanPath, "assets/") || strings.HasPrefix(cleanPath, "fonts/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				} else {
					w.Header().Set("Cache-Control", "no-cache")
				}
				http.ServeFileFS(w, r, root.FS(), cleanPath)
				return
			}
		}
		if !strings.HasPrefix(r.URL.Path, "/documents/") {
			base := filepath.Base(cleanPath)
			if strings.Contains(base, ".") {
				http.NotFound(w, r)
				return
			}
		}
	}
	// The page names the scripts of its version. Without this, browsers keep an
	// old page after an upgrade.
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFile(w, r, indexPath)
}

func decodeJSONBody[T any](r *http.Request, dst *T) error {
	limited := io.LimitReader(r.Body, 4<<20)
	dec := json.NewDecoder(limited)
	if err := dec.Decode(dst); err != nil {
		return domain.WrapError(domain.ErrKindInvalidInput, "invalid JSON payload", err)
	}
	return nil
}

func safeAttachmentFilename(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	trimmed := strings.Trim(b.String(), "_")
	if trimmed == "" {
		return "document.txt"
	}
	return trimmed
}
