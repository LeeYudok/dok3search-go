package agent

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/search"
)

// MCPServer handles JSON-RPC 2.0 MCP messages delegating to search.Service.
type MCPServer struct {
	search        *search.Service
	principal     domain.Principal
	serverName    string
	serverVersion string
}

// NewMCPServer creates an MCPServer bound to a default stdio principal.
func NewMCPServer(svc *search.Service, principal domain.Principal) *MCPServer {
	return &MCPServer{
		search:        svc,
		principal:     principal,
		serverName:    "dok3search-mcp",
		serverVersion: "0.1.0",
	}
}

// SearchService returns the underlying search service.
func (s *MCPServer) SearchService() *search.Service {
	return s.search
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// HandleMessage processes one JSON-RPC 2.0 line under the default stdio principal.
func (s *MCPServer) HandleMessage(rawLine string) (JSONRPCResponse, bool) {
	return s.HandleMessageFor(s.principal, rawLine)
}

// HandleMessageFor processes one JSON-RPC 2.0 line for an explicit principal.
// Returns (resp, false) for notifications that require no response.
func (s *MCPServer) HandleMessageFor(principal domain.Principal, rawLine string) (JSONRPCResponse, bool) {
	if len(rawLine) > MaxJSONRPCLineBytes {
		return jsonRPCErr(nil, JSONRPCInvalidRequest, fmt.Sprintf("request exceeds max size of %d bytes", MaxJSONRPCLineBytes), nil), true
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(rawLine), &top); err != nil {
		return jsonRPCErr(nil, JSONRPCParseError, fmt.Sprintf("invalid JSON payload: %v", err), nil), true
	}
	if top == nil {
		return jsonRPCErr(nil, JSONRPCInvalidRequest, "JSON-RPC request must be an object", nil), true
	}

	rawID, hasID := top["id"]
	if hasID && !isValidRPCID(rawID) {
		return jsonRPCErr(nil, JSONRPCInvalidRequest, "JSON-RPC id must be string, number, or null", nil), true
	}

	var env rpcEnvelope
	if err := json.Unmarshal([]byte(rawLine), &env); err != nil {
		return jsonRPCErr(rawID, JSONRPCInvalidRequest, "invalid JSON-RPC envelope", nil), hasID
	}
	if env.JSONRPC != "2.0" {
		if !hasID {
			return JSONRPCResponse{}, false
		}
		return jsonRPCErr(rawID, JSONRPCInvalidRequest, "jsonrpc version must be '2.0'", nil), true
	}
	if env.Method == "" {
		if !hasID {
			return JSONRPCResponse{}, false
		}
		return jsonRPCErr(rawID, JSONRPCInvalidRequest, "missing or non-string JSON-RPC method", nil), true
	}
	if !hasID || strings.HasPrefix(env.Method, "notifications/") {
		return JSONRPCResponse{}, false
	}

	params := env.Params
	if len(params) == 0 || bytes.Equal(bytes.TrimSpace(params), []byte("null")) {
		params = json.RawMessage("{}")
	} else if !bytes.HasPrefix(bytes.TrimSpace(params), []byte("{")) {
		return jsonRPCErr(rawID, JSONRPCInvalidParams, "params must be a JSON object", nil), true
	}

	if errResp, bad := checkMetaProtocolVersion(rawID, params); bad {
		return errResp, true
	}

	switch env.Method {
	case "initialize":
		return s.handleInitialize(rawID, params), true
	case "server/discover":
		return s.handleDiscover(rawID, params), true
	case "ping":
		// Stays empty: revision 2026-07-28 removed ping, and clients of earlier
		// revisions may reject any field in an empty result.
		return jsonRPCOk(rawID, struct{}{}), true
	case "tools/list":
		return jsonRPCOk(rawID, struct {
			ResultType string           `json:"resultType"`
			TTLMs      int              `json:"ttlMs"`
			CacheScope string           `json:"cacheScope"`
			Tools      []ToolDefinition `json:"tools"`
		}{
			ResultType: resultTypeComplete,
			TTLMs:      listTTLMs,
			CacheScope: listCacheScope,
			Tools:      s.tools(),
		}), true
	case "tools/call":
		return s.handleToolsCall(principal, rawID, params), true
	default:
		return jsonRPCErr(rawID, JSONRPCMethodNotFound, "method not found: "+env.Method, nil), true
	}
}

// ServeReaderWriter runs a bounded newline-delimited MCP stdio loop.
func (s *MCPServer) ServeReaderWriter(r io.Reader, w io.Writer) error {
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		line, tooLarge, err := readBoundedLine(br, MaxJSONRPCLineBytes)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if tooLarge {
			resp := jsonRPCErr(nil, JSONRPCInvalidRequest, fmt.Sprintf("request exceeds max size of %d bytes", MaxJSONRPCLineBytes), nil)
			if err := writeJSONLine(w, resp); err != nil {
				return err
			}
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if resp, ok := s.HandleMessage(trimmed); ok {
			if err := writeJSONLine(w, resp); err != nil {
				return err
			}
		}
	}
}

func isValidRPCID(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return true
	}
	if trimmed[0] == '"' {
		return true
	}
	if trimmed[0] == '-' || (trimmed[0] >= '0' && trimmed[0] <= '9') {
		return true
	}
	return false
}

type metaEnvelope struct {
	Meta struct {
		NSVersion string `json:"io.modelcontextprotocol/protocolVersion"`
		Version   string `json:"protocolVersion"`
	} `json:"_meta"`
}

func checkMetaProtocolVersion(id, params json.RawMessage) (JSONRPCResponse, bool) {
	var m metaEnvelope
	if err := json.Unmarshal(params, &m); err != nil {
		return JSONRPCResponse{}, false
	}
	v := m.Meta.NSVersion
	if v == "" {
		v = m.Meta.Version
	}
	if v != "" && !IsSupportedProtocolVersion(v) {
		return versionMismatchError(id, v), true
	}
	return JSONRPCResponse{}, false
}

func (s *MCPServer) handleInitialize(id, params json.RawMessage) JSONRPCResponse {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &p)
	ver := DefaultProtocolVersion
	if IsSupportedProtocolVersion(p.ProtocolVersion) {
		ver = p.ProtocolVersion
	}
	type toolsCap struct {
		ListChanged bool `json:"listChanged"`
	}
	type caps struct {
		Tools toolsCap `json:"tools"`
	}
	type serverInfo struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	return jsonRPCOk(id, struct {
		ProtocolVersion string     `json:"protocolVersion"`
		Capabilities    caps       `json:"capabilities"`
		ServerInfo      serverInfo `json:"serverInfo"`
	}{
		ProtocolVersion: ver,
		Capabilities:    caps{Tools: toolsCap{ListChanged: false}},
		ServerInfo:      serverInfo{Name: s.serverName, Version: s.serverVersion},
	})
}

func (s *MCPServer) handleDiscover(id, params json.RawMessage) JSONRPCResponse {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
		Meta            struct {
			NSVersion string `json:"io.modelcontextprotocol/protocolVersion"`
			Version   string `json:"protocolVersion"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return jsonRPCErr(id, JSONRPCInvalidParams, "invalid discover params", nil)
	}
	metaVer := p.Meta.NSVersion
	if metaVer == "" {
		metaVer = p.Meta.Version
	}
	if p.ProtocolVersion != "" && metaVer != "" && p.ProtocolVersion != metaVer {
		return jsonRPCErr(id, JSONRPCInvalidParams, fmt.Sprintf("conflicting protocolVersion: params=%q vs _meta=%q", p.ProtocolVersion, metaVer), nil)
	}
	reqVer := metaVer
	if reqVer == "" {
		reqVer = p.ProtocolVersion
	}
	if reqVer != "" && !IsSupportedProtocolVersion(reqVer) {
		return versionMismatchError(id, reqVer)
	}
	if reqVer == "" {
		reqVer = DefaultProtocolVersion
	}
	type toolsCap struct {
		ListChanged bool `json:"listChanged"`
	}
	type caps struct {
		Tools toolsCap `json:"tools"`
	}
	type transportInfo struct {
		Kind      string `json:"kind"`
		Stateless bool   `json:"stateless"`
	}
	type serverInfo struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	return jsonRPCOk(id, struct {
		ResultType        string           `json:"resultType"`
		TTLMs             int              `json:"ttlMs"`
		CacheScope        string           `json:"cacheScope"`
		SupportedVersions []string         `json:"supportedVersions"`
		ProtocolVersion   string           `json:"protocolVersion"`
		Capabilities      caps             `json:"capabilities"`
		Transport         transportInfo    `json:"transport"`
		ServerInfo        serverInfo       `json:"serverInfo"`
		Tools             []ToolDefinition `json:"tools"`
	}{
		ResultType:        resultTypeComplete,
		TTLMs:             listTTLMs,
		CacheScope:        listCacheScope,
		SupportedVersions: supportedProtocolVersions,
		ProtocolVersion:   reqVer,
		Capabilities:      caps{Tools: toolsCap{ListChanged: false}},
		Transport:         transportInfo{Kind: "stdio", Stateless: true},
		ServerInfo:        serverInfo{Name: s.serverName, Version: s.serverVersion},
		Tools:             s.tools(),
	})
}

type toolCallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type toolTextContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolCallResult struct {
	ResultType        string            `json:"resultType"`
	Content           []toolTextContent `json:"content"`
	StructuredContent json.RawMessage   `json:"structuredContent,omitempty"`
	IsError           bool              `json:"isError,omitempty"`
}

func mcpToolSuccess[T any](id json.RawMessage, payload T) JSONRPCResponse {
	raw := rawJSON(payload)
	return jsonRPCOk(id, toolCallResult{
		ResultType:        resultTypeComplete,
		Content:           []toolTextContent{{Type: "text", Text: string(raw)}},
		StructuredContent: raw,
	})
}

func mcpToolError(id json.RawMessage, err error) JSONRPCResponse {
	return jsonRPCOk(id, toolCallResult{
		ResultType: resultTypeComplete,
		Content:    []toolTextContent{{Type: "text", Text: err.Error()}},
		IsError:    true,
	})
}

type commonSearchArgs struct {
	Live bool            `json:"live"`
	Call json.RawMessage `json:"call"`

	Query           string   `json:"query"`
	Endpoint        string   `json:"endpoint"`
	ErrorCode       string   `json:"error_code"`
	Symbol          string   `json:"symbol"`
	Path            string   `json:"path"`
	Ext             string   `json:"ext"`
	Category        *string  `json:"category"`
	Language        *string  `json:"language"`
	SourceID        *string  `json:"source_id"`
	Tags            []string `json:"tags"`
	Page            int      `json:"page"`
	Limit           int      `json:"limit"`
	IncludeSnippets *bool    `json:"include_snippets"`
	RequestedScope  *string  `json:"requested_scope"`
	AutoScope       *bool    `json:"auto_scope"`
	QueryRewrite    *bool    `json:"query_rewrite"`
	MaxTokens       *int     `json:"max_tokens"`
}

func (s *MCPServer) handleToolsCall(principal domain.Principal, id, params json.RawMessage) JSONRPCResponse {
	var p toolCallParams
	if err := json.Unmarshal(params, &p); err != nil {
		return jsonRPCErr(id, JSONRPCInvalidParams, "invalid tools/call params", nil)
	}
	if strings.TrimSpace(p.Name) == "" {
		return jsonRPCErr(id, JSONRPCInvalidParams, "tools/call requires non-empty string 'name'", nil)
	}
	args := p.Arguments
	if len(args) == 0 || bytes.Equal(bytes.TrimSpace(args), []byte("null")) {
		args = json.RawMessage("{}")
	}

	switch p.Name {
	case "kb_get_config":
		if parsers := configuredParsers(); parsers.configured() {
			return s.callConfig(principal, id, args, parsers)
		}
		return jsonRPCErr(id, JSONRPCInvalidParams, "unknown tool: "+p.Name, nil)
	case "kb_search":
		return s.callSearch(principal, id, args, "")
	case "kb_search_api":
		return s.callSearch(principal, id, args, "api")
	case "kb_search_error":
		return s.callSearch(principal, id, args, "error")
	case "kb_search_code":
		return s.callSearch(principal, id, args, "code")
	case "kb_get_document":
		return s.callGetDocument(principal, id, args)
	case "kb_get_section":
		return s.callGetSection(principal, id, args)
	case "kb_fetch":
		return s.callFetch(principal, id, args)
	case "kb_list_categories":
		return s.callListCategories(principal, id, args)
	default:
		return jsonRPCErr(id, JSONRPCInvalidParams, "unknown tool: "+p.Name, nil)
	}
}

func (s *MCPServer) callSearch(principal domain.Principal, id, rawArgs json.RawMessage, preset string) JSONRPCResponse {
	var a commonSearchArgs
	if err := json.Unmarshal(rawArgs, &a); err != nil {
		return jsonRPCErr(id, JSONRPCInvalidParams, "invalid search arguments", nil)
	}
	var parts []string
	switch preset {
	case "":
		if strings.TrimSpace(a.Path) != "" {
			parts = append(parts, "path:"+strings.TrimSpace(a.Path))
		}
	case "api":
		if strings.TrimSpace(a.Endpoint) != "" {
			parts = append(parts, strings.TrimSpace(a.Endpoint))
		}
	case "error":
		if strings.TrimSpace(a.ErrorCode) != "" {
			parts = append(parts, strings.TrimSpace(a.ErrorCode))
		}
	case "code":
		if strings.TrimSpace(a.Path) != "" {
			parts = append(parts, "path:"+strings.TrimSpace(a.Path))
		}
		if strings.TrimSpace(a.Ext) != "" {
			parts = append(parts, "ext:"+strings.TrimSpace(a.Ext))
		}
		if strings.TrimSpace(a.Symbol) != "" {
			parts = append(parts, "sym:"+strings.TrimSpace(a.Symbol))
		}
	}
	if strings.TrimSpace(a.Query) != "" {
		parts = append(parts, strings.TrimSpace(a.Query))
	}

	req := domain.SearchRequest{
		Live:  preset == "" && a.Live,
		Query: strings.Join(parts, " "),
		Filters: domain.SearchFilters{
			Category: a.Category,
			Language: a.Language,
			SourceID: a.SourceID,
			Tags:     a.Tags,
		},
		Page:            a.Page,
		Limit:           a.Limit,
		IncludeSnippets: a.IncludeSnippets,
		AutoScope:       a.AutoScope,
		QueryRewrite:    a.QueryRewrite,
	}
	if a.RequestedScope != nil && strings.TrimSpace(*a.RequestedScope) != "" {
		sc, err := domain.ParseAclScope(*a.RequestedScope)
		if err != nil {
			return jsonRPCErr(id, JSONRPCInvalidParams, err.Error(), nil)
		}
		req.RequestedScope = &sc
	}
	if a.MaxTokens != nil {
		pack, err := s.search.SearchEvidence(principal, req, *a.MaxTokens)
		if err != nil {
			return mcpToolError(id, err)
		}
		return mcpToolSuccess(id, pack)
	}
	if preset == "code" && a.Call != nil {
		dec := json.NewDecoder(bytes.NewReader(rawArgs))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&a); err != nil {
			return jsonRPCErr(id, JSONRPCInvalidParams, "unknown call search argument", nil)
		}
		return s.callSites(principal, id, req, a)
	}
	resp, err := s.search.Search(principal, req)
	if err != nil {
		return mcpToolError(id, err)
	}
	return mcpToolSuccess(id, resp)
}

func (s *MCPServer) callGetDocument(principal domain.Principal, id, rawArgs json.RawMessage) JSONRPCResponse {
	var a struct {
		DocumentID string `json:"document_id"`
		TocOnly    bool   `json:"toc_only"`
		MaxChars   *int   `json:"max_chars"`
	}
	if err := json.Unmarshal(rawArgs, &a); err != nil || strings.TrimSpace(a.DocumentID) == "" {
		return jsonRPCErr(id, JSONRPCInvalidParams, "document_id is required", nil)
	}
	doc, err := s.search.GetDocument(principal, a.DocumentID)
	if err != nil {
		return mcpToolError(id, err)
	}
	if strings.TrimSpace(doc.Body) == "" && doc.Markdown != nil {
		doc.Body = *doc.Markdown
	}
	doc.Markdown = nil
	capChars := DefaultMCPDocMaxChars
	if a.MaxChars != nil {
		capChars = *a.MaxChars
		if capChars < 1 {
			capChars = 1
		}
		if capChars > domain.MaxSectionMaxChars {
			capChars = domain.MaxSectionMaxChars
		}
	}
	if a.TocOnly {
		doc.Body = ""
	} else {
		runes := []rune(doc.Body)
		if len(runes) > capChars {
			doc.Body = string(runes[:capChars])
		}
	}
	return mcpToolSuccess(id, doc)
}

func (s *MCPServer) callGetSection(principal domain.Principal, id, rawArgs json.RawMessage) JSONRPCResponse {
	var a struct {
		DocumentID string `json:"document_id"`
		SectionID  string `json:"section_id"`
		Cursor     *int   `json:"cursor"`
		MaxChars   int    `json:"max_chars"`
	}
	if err := json.Unmarshal(rawArgs, &a); err != nil || strings.TrimSpace(a.DocumentID) == "" || strings.TrimSpace(a.SectionID) == "" {
		return jsonRPCErr(id, JSONRPCInvalidParams, "document_id and section_id are required", nil)
	}
	resp, err := s.search.GetSection(principal, domain.SectionReadRequest{
		DocumentID: a.DocumentID,
		SectionID:  a.SectionID,
		Cursor:     a.Cursor,
		MaxChars:   a.MaxChars,
	})
	if err != nil {
		return mcpToolError(id, err)
	}
	return mcpToolSuccess(id, resp)
}

func (s *MCPServer) callFetch(principal domain.Principal, id, rawArgs json.RawMessage) JSONRPCResponse {
	var a domain.FetchRequest
	if err := json.Unmarshal(rawArgs, &a); err != nil || strings.TrimSpace(a.URL) == "" {
		return jsonRPCErr(id, JSONRPCInvalidParams, "url is required", nil)
	}
	resp, err := s.search.Fetch(principal, a)
	if err != nil {
		return mcpToolError(id, err)
	}
	return mcpToolSuccess(id, resp)
}

func (s *MCPServer) callListCategories(principal domain.Principal, id, rawArgs json.RawMessage) JSONRPCResponse {
	var a commonSearchArgs
	if err := json.Unmarshal(rawArgs, &a); err != nil {
		return jsonRPCErr(id, JSONRPCInvalidParams, "invalid arguments", nil)
	}
	req := domain.SearchRequest{
		Query: "",
		Filters: domain.SearchFilters{
			Language: a.Language,
			SourceID: a.SourceID,
			Tags:     a.Tags,
		},
		Limit: 1,
	}
	if a.RequestedScope != nil && strings.TrimSpace(*a.RequestedScope) != "" {
		sc, err := domain.ParseAclScope(*a.RequestedScope)
		if err != nil {
			return jsonRPCErr(id, JSONRPCInvalidParams, err.Error(), nil)
		}
		req.RequestedScope = &sc
	}
	sr, err := s.search.Search(principal, req)
	if err != nil {
		return mcpToolError(id, err)
	}
	catResp := s.search.ListCorpora(principal, "mcp")
	return mcpToolSuccess(id, ListCategoriesResult{
		TotalDocuments: sr.TotalUnfilteredHits,
		Categories:     sr.CategoryCounts,
		Corpora:        catResp.Corpora,
		Snapshot:       sr.Snapshot,
	})
}

func readBoundedLine(br *bufio.Reader, maxBytes int) (string, bool, error) {
	var buf bytes.Buffer
	tooLarge := false
	for {
		chunk, isPrefix, err := br.ReadLine()
		if err != nil {
			if errors.Is(err, io.EOF) && buf.Len() > 0 {
				return buf.String(), tooLarge, nil
			}
			return "", false, err
		}
		if !tooLarge {
			if buf.Len()+len(chunk) > maxBytes {
				tooLarge = true
			} else {
				_, _ = buf.Write(chunk)
			}
		}
		if !isPrefix {
			return buf.String(), tooLarge, nil
		}
	}
}

func writeJSONLine[T any](w io.Writer, v T) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = w.Write(b)
	return err
}
