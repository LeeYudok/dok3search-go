package main

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/auth"
	"github.com/LeeYudok/dok3search-go/internal/embedding"
)

// ServerConfig holds runtime configuration loaded from DOK3_* environment variables.
type ServerConfig struct {
	LiveFD               string
	LiveRG               string
	Bind                 string
	Port                 int
	SourceDir            string
	DataDir              string
	StaticDir            string
	ManualDir            string
	DesignDir            string
	RefreshIntervalSecs  uint64
	EnableAdmin          bool
	AdminToken           string
	AllowNonLoopbackBind bool
	AnalyzerProfile      analyzer.Profile
	DictPath             string
	UserDictPath         string
	SynonymsPath         string
	ASTGrepPath          string
	Embedding            embedding.Config
	Log                  LogConfig
	ClassifierEndpoint   string
	ClassifierModel      string
	OCR                  OCRConfig
	FastStartup          bool
	Auth                 auth.Config
	MCPAuth              auth.Config
}

// OCRConfig configures the on-prem vision model used to recognize text in
// image-only PDF pages and PNG/JPEG files. OCR is off when Endpoint is empty.
type OCRConfig struct {
	Endpoint    string
	Model       string
	APIKey      string
	Prompt      string
	TimeoutSecs int
	Concurrency int
	MaxPages    int
}

func loadEmbeddingConfig(getenv func(string) string) (embedding.Config, error) {
	c := embedding.Config{
		Endpoint: strings.TrimSpace(getenv("DOK3_EMBEDDING_ENDPOINT")),
		Model:    strings.TrimSpace(getenv("DOK3_EMBEDDING_MODEL")),
		APIKey:   strings.TrimSpace(getenv("DOK3_EMBEDDING_API_KEY")),
	}
	secs := 0
	for _, f := range []struct {
		name string
		dst  *int
	}{{"DOK3_EMBEDDING_DIMENSIONS", &c.Dimensions}, {"DOK3_EMBEDDING_TIMEOUT_SECS", &secs}} {
		raw := strings.TrimSpace(getenv(f.name))
		if raw == "" {
			continue
		}
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			return embedding.Config{}, fmt.Errorf("invalid %s %q (want a positive integer)", f.name, raw)
		}
		*f.dst = v
	}
	c.Timeout = time.Duration(secs) * time.Second
	if c.Endpoint == "" && c != (embedding.Config{}) {
		return embedding.Config{}, fmt.Errorf("DOK3_EMBEDDING_* settings require DOK3_EMBEDDING_ENDPOINT")
	}
	return c, nil
}

func loadOCRConfig(getenv func(string) string) (OCRConfig, error) {
	c := OCRConfig{
		Endpoint: strings.TrimSpace(getenv("DOK3_OCR_ENDPOINT")),
		Model:    strings.TrimSpace(getenv("DOK3_OCR_MODEL")),
		APIKey:   strings.TrimSpace(getenv("DOK3_OCR_API_KEY")),
		Prompt:   strings.TrimSpace(getenv("DOK3_OCR_PROMPT")),
	}
	for _, f := range []struct {
		name string
		dst  *int
	}{
		{"DOK3_OCR_TIMEOUT_SECS", &c.TimeoutSecs},
		{"DOK3_OCR_CONCURRENCY", &c.Concurrency},
		{"DOK3_OCR_MAX_PAGES", &c.MaxPages},
	} {
		raw := strings.TrimSpace(getenv(f.name))
		if raw == "" {
			continue
		}
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			return OCRConfig{}, fmt.Errorf("invalid %s %q (want a positive integer)", f.name, raw)
		}
		*f.dst = v
	}
	if c.Endpoint == "" && (c.Model != "" || c.APIKey != "" || c.Prompt != "") {
		return OCRConfig{}, fmt.Errorf("DOK3_OCR_MODEL, DOK3_OCR_API_KEY and DOK3_OCR_PROMPT require DOK3_OCR_ENDPOINT")
	}
	return c, nil
}

// LoadConfigFromEnv loads and validates ServerConfig from environment variables.
func LoadConfigFromEnv(getenv func(string) string) (ServerConfig, error) {
	cfg := ServerConfig{
		LiveFD:             strings.TrimSpace(getenv("DOK3_LIVE_FD")),
		LiveRG:             strings.TrimSpace(getenv("DOK3_LIVE_RG")),
		Bind:               strings.TrimSpace(getenv("DOK3_BIND")),
		Port:               8080,
		SourceDir:          strings.TrimSpace(getenv("DOK3_SOURCE_DIR")),
		DataDir:            strings.TrimSpace(getenv("DOK3_DATA_DIR")),
		StaticDir:          strings.TrimSpace(getenv("DOK3_STATIC_DIR")),
		ManualDir:          strings.TrimSpace(getenv("DOK3_MANUAL_DIR")),
		DesignDir:          strings.TrimSpace(getenv("DOK3_DESIGN_DIR")),
		DictPath:           strings.TrimSpace(getenv("DOK3_DICT_PATH")),
		UserDictPath:       strings.TrimSpace(getenv("DOK3_USER_DICT_PATH")),
		SynonymsPath:       strings.TrimSpace(getenv("DOK3_SYNONYMS_PATH")),
		ASTGrepPath:        strings.TrimSpace(getenv("DOK3_AST_GREP_PATH")),
		ClassifierEndpoint: strings.TrimSpace(getenv("DOK3_CLASSIFIER_ENDPOINT")),
		ClassifierModel:    strings.TrimSpace(getenv("DOK3_CLASSIFIER_MODEL")),
		AdminToken:         strings.TrimSpace(getenv("DOK3_ADMIN_TOKEN")),
		FastStartup:        true,
		AnalyzerProfile:    analyzer.ProfileBuiltin,
	}
	if cfg.Bind == "" {
		cfg.Bind = "127.0.0.1"
	}
	if rawPort := strings.TrimSpace(getenv("DOK3_PORT")); rawPort != "" {
		p, err := strconv.Atoi(rawPort)
		if err != nil || p <= 0 || p > 65535 {
			return ServerConfig{}, fmt.Errorf("invalid DOK3_PORT %q", rawPort)
		}
		cfg.Port = p
	}
	if rawRef := strings.TrimSpace(getenv("DOK3_REFRESH_INTERVAL_SECS")); rawRef != "" {
		v, err := strconv.ParseUint(rawRef, 10, 64)
		if err != nil || v == 0 {
			return ServerConfig{}, fmt.Errorf("invalid DOK3_REFRESH_INTERVAL_SECS %q", rawRef)
		}
		cfg.RefreshIntervalSecs = v
	}

	var err error
	if cfg.OCR, err = loadOCRConfig(getenv); err != nil {
		return ServerConfig{}, err
	}
	if cfg.Embedding, err = loadEmbeddingConfig(getenv); err != nil {
		return ServerConfig{}, err
	}
	if cfg.Log, err = loadLogConfig(getenv); err != nil {
		return ServerConfig{}, err
	}
	if err = checkLogLocation(cfg.Log.File, cfg.SourceDir); err != nil {
		return ServerConfig{}, err
	}
	if cfg.EnableAdmin, err = parseStrictBool(getenv("DOK3_ENABLE_ADMIN"), false); err != nil {
		return ServerConfig{}, fmt.Errorf("DOK3_ENABLE_ADMIN: %w", err)
	}
	if cfg.AllowNonLoopbackBind, err = parseStrictBool(getenv("DOK3_ALLOW_NON_LOOPBACK_BIND"), false); err != nil {
		return ServerConfig{}, fmt.Errorf("DOK3_ALLOW_NON_LOOPBACK_BIND: %w", err)
	}
	if cfg.FastStartup, err = parseStrictBool(getenv("DOK3_FAST_STARTUP"), true); err != nil {
		return ServerConfig{}, fmt.Errorf("DOK3_FAST_STARTUP: %w", err)
	}

	rawProfile := strings.TrimSpace(getenv("DOK3_ANALYZER_PROFILE"))
	if rawProfile == "" && cfg.DictPath != "" {
		rawProfile = string(analyzer.ProfileNoriMixed)
	}
	if cfg.AnalyzerProfile, err = analyzer.ParseProfile(rawProfile); err != nil {
		return ServerConfig{}, fmt.Errorf("DOK3_ANALYZER_PROFILE: %w", err)
	}

	cfg.Auth, err = auth.ParseConfig(
		getenv("DOK3_AUTH_MODE"),
		getenv("DOK3_AUTH_USER_HEADER"),
		getenv("DOK3_AUTH_GROUPS_HEADER"),
		getenv("DOK3_AUTH_TOKENS"),
	)
	if err != nil {
		return ServerConfig{}, err
	}
	cfg.MCPAuth, err = auth.ParseConfig("bearer", "", "", getenv("DOK3_MCP_AUTH_TOKENS"))
	if err != nil {
		return ServerConfig{}, fmt.Errorf("DOK3_MCP_AUTH_TOKENS: %w", err)
	}

	if err := cfg.Validate(); err != nil {
		return ServerConfig{}, err
	}
	return cfg, nil
}

// Validate enforces bind and mode invariants matching dok3search.
func (c ServerConfig) Validate() error {
	if c.AdminToken != "" && len(c.AdminToken) < 32 {
		return fmt.Errorf("DOK3_ADMIN_TOKEN must be at least 32 bytes")
	}
	if c.EnableAdmin {
		if err := validateIPv4Loopback(c.Bind, "DOK3_ENABLE_ADMIN"); err != nil {
			return err
		}
	}
	if c.RefreshIntervalSecs > 0 && (c.SourceDir == "" || c.DataDir == "") {
		return fmt.Errorf("DOK3_REFRESH_INTERVAL_SECS requires both DOK3_SOURCE_DIR and DOK3_DATA_DIR")
	}
	if c.DataDir != "" && c.SourceDir == "" {
		return fmt.Errorf("DOK3_DATA_DIR requires DOK3_SOURCE_DIR")
	}
	if c.SourceDir != "" && !c.AllowNonLoopbackBind {
		if err := validateIPv4Loopback(c.Bind, "DOK3_SOURCE_DIR"); err != nil {
			return err
		}
	}
	return nil
}

func validateIPv4Loopback(bind, feature string) error {
	ip := net.ParseIP(bind)
	if ip == nil || ip.To4() == nil || !ip.IsLoopback() {
		return fmt.Errorf("%s requires an IPv4 loopback DOK3_BIND (got %q)", feature, bind)
	}
	return nil
}

func parseStrictBool(raw string, defaultVal bool) (bool, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		return defaultVal, nil
	}
	switch trimmed {
	case "true", "1":
		return true, nil
	case "false", "0":
		return false, nil
	default:
		return false, fmt.Errorf("expected true/false/1/0, got %q", raw)
	}
}

func resolveManualDir(configured string) string {
	if configured != "" {
		return configured
	}
	return "website/dist"
}

func resolveStaticDir(configured string) string {
	if configured != "" {
		return configured
	}
	for _, cand := range []string{"frontend/dist", "../dok3search-rs/frontend/dist", "../dok3search/frontend/dist"} {
		if st, err := os.Stat(cand + "/index.html"); err == nil && !st.IsDir() {
			return cand
		}
	}
	return ""
}
