package agent

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/search"
)

// tools preserves the discovery bytes on installations without the optional tools.
func (s *MCPServer) tools() []ToolDefinition {
	defs := toolDefinitions(s.search != nil && s.search.HasASTGrep())
	if s.search != nil && s.search.LiveEnabled() {
		defs[0].InputSchema = bytes.Replace(defs[0].InputSchema, []byte(`"properties":{`), []byte(`"properties":{"live":{"type":"boolean"},`), 1)
	}
	return defs
}

func (s *MCPServer) callSites(p domain.Principal, id json.RawMessage, req domain.SearchRequest, a commonSearchArgs) JSONRPCResponse {
	var call string
	if json.Unmarshal(a.Call, &call) != nil || !search.ValidCall(call) {
		return jsonRPCErr(id, JSONRPCInvalidParams, "call must be receiver.method", nil)
	}
	if strings.TrimSpace(a.Query) == "" {
		_, method, _ := strings.Cut(call, ".")
		req.Query = strings.TrimSpace(req.Query + " " + method)
	}
	resp, err := s.search.Search(p, req)
	if err != nil {
		return mcpToolError(id, err)
	}
	p.AllowedScopes = p.EffectiveScopes(req.RequestedScope)
	lang := a.Language
	if ext := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(a.Ext), ".")); ext != "" && lang == nil {
		lang = &ext
	}
	return mcpToolSuccess(id, s.search.FilterCalls(p, resp.Hits, call, lang))
}
