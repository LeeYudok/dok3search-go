package agent

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/LeeYudok/dok3search-go/internal/auth"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/search"
)

// HTTPConfig configures the HTTP agent protocol routes.
type HTTPConfig struct {
	Search    *search.Service
	Mode      string
	MCPTokens auth.Config
}

// MountRoutes mounts /mcp, /acp, /.well-known/agent.json, /a2a, and /llms.txt onto mux.
func MountRoutes(mux *http.ServeMux, cfg HTTPConfig) {
	mcpSrv := NewMCPServer(cfg.Search, domain.AnonymousPublic())
	acpAdp := NewACPAdapter(cfg.Search)
	a2aSrv := NewA2AServer(cfg.Search)

	mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
		if !authorizeMCPBearer(w, r, cfg.MCPTokens) {
			return
		}
		if !checkLoopbackOrigin(w, r) {
			return
		}
		ver := strings.TrimSpace(r.Header.Get(HeaderMCPProtocolVersion))
		if ver != "" && !IsSupportedProtocolVersion(ver) {
			writeAgentJSON(w, http.StatusBadRequest, DefaultProtocolVersion, versionMismatchError(nil, ver))
			return
		}
		if ver == "" {
			ver = DefaultProtocolVersion
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, MaxJSONRPCLineBytes+1))
		if err != nil || len(body) > MaxJSONRPCLineBytes {
			writeAgentJSON(w, http.StatusRequestEntityTooLarge, ver, jsonRPCErr(nil, JSONRPCInvalidRequest, "request exceeds max body size", nil))
			return
		}
		// Header/body consistency check (MCP 2026-07-28).
		if hdrMethod := strings.TrimSpace(r.Header.Get(HeaderMCPMethod)); hdrMethod != "" {
			var env struct {
				Method string `json:"method"`
			}
			if json.Unmarshal(body, &env) == nil && env.Method != "" && env.Method != hdrMethod {
				writeAgentJSON(w, http.StatusBadRequest, ver, jsonRPCErr(nil, JSONRPCHeaderMismatch, "Mcp-Method header does not match JSON-RPC method", nil))
				return
			}
		}
		resp, hasResp := mcpSrv.HandleMessageFor(domain.AnonymousPublic(), string(body))
		if !hasResp {
			w.Header().Set(HeaderMCPProtocolVersion, ver)
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeAgentJSON(w, http.StatusOK, ver, resp)
	})

	mux.HandleFunc("GET /mcp", func(w http.ResponseWriter, r *http.Request) {
		if !authorizeMCPBearer(w, r, cfg.MCPTokens) {
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	})

	mux.HandleFunc("POST /acp", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, MaxJSONRPCLineBytes+1))
		if err != nil || len(body) > MaxJSONRPCLineBytes {
			writeAgentJSON(w, http.StatusRequestEntityTooLarge, DefaultProtocolVersion, acpStdioEnvelope{
				OK:    false,
				Error: &acpErrorBody{Code: "invalid_input", Message: "ACP request exceeds max body size"},
			})
			return
		}
		var req ACPRequest
		if err := json.Unmarshal(body, &req); err != nil {
			writeAgentJSON(w, http.StatusBadRequest, DefaultProtocolVersion, acpStdioEnvelope{
				OK:    false,
				Error: &acpErrorBody{Code: "invalid_input", Message: "invalid ACP JSON"},
			})
			return
		}
		resp, err := acpAdp.Handle(domain.AnonymousPublic(), req)
		if err != nil {
			writeAgentJSON(w, http.StatusBadRequest, DefaultProtocolVersion, acpStdioEnvelope{
				OK:    false,
				Error: &acpErrorBody{Code: "invalid_input", Message: err.Error()},
			})
			return
		}
		writeAgentJSON(w, http.StatusOK, DefaultProtocolVersion, resp)
	})

	mux.HandleFunc("GET /.well-known/agent.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(DefaultAgentCard())
	})

	mux.HandleFunc("POST /a2a", func(w http.ResponseWriter, r *http.Request) {
		if !authorizeMCPBearer(w, r, cfg.MCPTokens) {
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, MaxJSONRPCLineBytes+1))
		if err != nil || len(body) > MaxJSONRPCLineBytes {
			writeAgentJSON(w, http.StatusRequestEntityTooLarge, DefaultProtocolVersion, jsonRPCErr(nil, JSONRPCInvalidRequest, "A2A request exceeds max body size", nil))
			return
		}
		resp := a2aSrv.HandleJSON(string(body), domain.AnonymousPublic())
		writeAgentJSON(w, http.StatusOK, DefaultProtocolVersion, resp)
	})

	mux.HandleFunc("GET /llms.txt", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, RenderLLMsTxt(cfg.Search.Index().DocCount(), cfg.Mode))
	})
}

func authorizeMCPBearer(w http.ResponseWriter, r *http.Request, cfg auth.Config) bool {
	if len(cfg.Tokens) == 0 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeAgentJSON(w, http.StatusUnauthorized, DefaultProtocolVersion, jsonRPCErr(nil, JSONRPCInvalidRequest, "valid MCP Bearer token required", nil))
		return false
	}
	if _, err := cfg.ResolvePrincipal(r, domain.AnonymousPublic()); err != nil {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeAgentJSON(w, http.StatusUnauthorized, DefaultProtocolVersion, jsonRPCErr(nil, JSONRPCInvalidRequest, "valid MCP Bearer token required", nil))
		return false
	}
	return true
}

func checkLoopbackOrigin(w http.ResponseWriter, r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		writeAgentJSON(w, http.StatusForbidden, DefaultProtocolVersion, jsonRPCErr(nil, JSONRPCInvalidRequest, "invalid Origin header", nil))
		return false
	}
	host := u.Hostname()
	if host != "localhost" && host != "127.0.0.1" && host != "::1" {
		writeAgentJSON(w, http.StatusForbidden, DefaultProtocolVersion, jsonRPCErr(nil, JSONRPCInvalidRequest, "non-loopback Origin rejected", nil))
		return false
	}
	return true
}

func writeAgentJSON[T any](w http.ResponseWriter, status int, protoVer string, payload T) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if protoVer != "" {
		w.Header().Set(HeaderMCPProtocolVersion, protoVer)
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
