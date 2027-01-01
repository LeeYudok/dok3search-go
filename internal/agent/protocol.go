package agent

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

const (
	// DefaultProtocolVersion is the latest MCP specification revision.
	DefaultProtocolVersion = "2026-07-28"
	// MaxJSONRPCLineBytes bounds single newline-delimited JSON-RPC messages (1 MiB).
	MaxJSONRPCLineBytes = 1024 * 1024
	// DefaultMCPDocMaxChars caps kb_get_document body length by default.
	DefaultMCPDocMaxChars = 16_000

	JSONRPCParseError      = -32700
	JSONRPCInvalidRequest  = -32600
	JSONRPCMethodNotFound  = -32601
	JSONRPCInvalidParams   = -32602
	JSONRPCInternalError   = -32603
	JSONRPCHeaderMismatch  = -32020
	JSONRPCVersionMismatch = -32022

	HeaderMCPProtocolVersion = "Mcp-Protocol-Version"
	HeaderMCPMethod          = "Mcp-Method"
	HeaderMCPName            = "Mcp-Name"

	// resultTypeComplete marks a final result. Revision 2026-07-28 requires
	// resultType in every result; earlier revisions ignore it.
	resultTypeComplete = "complete"
	// listTTLMs and listCacheScope are the caching hints revision 2026-07-28
	// requires in tools/list and server/discover. The tools depend on the
	// server's settings, so clients ask again instead of keeping a copy.
	listTTLMs      = 0
	listCacheScope = "private"
)

var supportedProtocolVersions = []string{"2026-07-28", "2025-11-25", "2024-11-05"}

// IsSupportedProtocolVersion checks whether v is a supported MCP protocol version.
func IsSupportedProtocolVersion(v string) bool {
	return slices.Contains(supportedProtocolVersions, v)
}

// JSONRPCError represents a JSON-RPC 2.0 error object.
type JSONRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// JSONRPCResponse is a standard JSON-RPC 2.0 response envelope.
type JSONRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *JSONRPCError   `json:"error,omitempty"`
}

func rawJSON[T any](v T) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage("null")
	}
	return b
}

func jsonRPCOk[T any](id json.RawMessage, result T) JSONRPCResponse {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	return JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  rawJSON(result),
	}
}

func jsonRPCErr(id json.RawMessage, code int, message string, data json.RawMessage) JSONRPCResponse {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	return JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error: &JSONRPCError{
			Code:    code,
			Message: message,
			Data:    data,
		},
	}
}

type versionMismatchData struct {
	Supported []string `json:"supported"`
	Requested string   `json:"requested"`
}

func versionMismatchError(id json.RawMessage, requested string) JSONRPCResponse {
	return jsonRPCErr(
		id,
		JSONRPCVersionMismatch,
		fmt.Sprintf("unsupported MCP protocol version %q", requested),
		rawJSON(versionMismatchData{
			Supported: supportedProtocolVersions,
			Requested: requested,
		}),
	)
}

// ToolDefinition describes an MCP tool exposed via tools/list and server/discover.
type ToolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// ListCategoriesResult is the structured output returned by kb_list_categories.
type ListCategoriesResult struct {
	TotalDocuments int                         `json:"total_documents"`
	Categories     []domain.CategoryCount      `json:"categories"`
	Corpora        []domain.CorpusCatalogEntry `json:"corpora,omitempty"`
	Snapshot       domain.SearchSnapshotMeta   `json:"snapshot"`
}

// ToolDefinitions returns the 7 tools matching dok3search, kb_fetch and any
// configured parser tool.
func ToolDefinitions() []ToolDefinition {
	return toolDefinitions(false)
}

func toolDefinitions(calls bool) []ToolDefinition {
	callProperty := ""
	if calls {
		callProperty = `"call":{"type":"string","description":"Filter the candidate page for Java or Go receiver.method calls","pattern":"^[A-Za-z_][A-Za-z_0-9]{0,127}\\.[A-Za-z_][A-Za-z_0-9]{0,127}$"},`
	}
	tools := []ToolDefinition{
		{
			Name:        "kb_search",
			Description: "Air-gapped web_search replacement. Search authorized docs and source code with filters and inline operators (path:<dir>, ext:<ext>, sym:<name>).",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"path":{"type":"string"},"category":{"type":"string"},"language":{"type":"string"},"source_id":{"type":"string"},"tags":{"type":"array","items":{"type":"string"}},"page":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1,"maximum":100},"include_snippets":{"type":"boolean"},"auto_scope":{"type":"boolean","description":"Limit the search to the product version named in query, e.g. JDK 8 -> tag java8. Default true. Ignored when tags, source_id or path is set."},"query_rewrite":{"type":"boolean","description":"When a Korean question finds too little, retry with extracted terms. Identifiers, codes and quoted phrases are kept. Default false."},"max_tokens":{"type":"integer","minimum":200,"maximum":32000,"description":"Return section text packed into about this many tokens instead of the hit list; 2000 is recommended. Continue a cut section with kb_get_section and next_cursor."},"requested_scope":{"type":"string"}},"required":[],"additionalProperties":false}`),
		},
		{
			Name:        "kb_get_document",
			Description: "Retrieve document metadata, section/symbol TOC with line ranges, and bounded single-copy body (default max_chars=16000).",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"document_id":{"type":"string"},"toc_only":{"type":"boolean"},"max_chars":{"type":"integer","minimum":1,"maximum":100000}},"required":["document_id"],"additionalProperties":false}`),
		},
		{
			Name:        "kb_fetch",
			Description: "Air-gapped read_url/web_fetch replacement. Read an authorized document by document_id, source_uri (file:///..., api://...) or source-relative path, page by page: pass next_start_index back as start_index until it is null. Returns Markdown when available.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"url":{"type":"string"},"start_index":{"type":"integer","minimum":0},"max_chars":{"type":"integer","minimum":1,"maximum":100000}},"required":["url"],"additionalProperties":false}`),
		},
		{
			Name:        "kb_get_section",
			Description: "Read a bounded, cursor-paginated slice of a specific section/symbol with source_uri and line_start..line_end citations.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"document_id":{"type":"string"},"section_id":{"type":"string"},"cursor":{"type":"integer","minimum":0},"max_chars":{"type":"integer","minimum":1,"maximum":100000}},"required":["document_id","section_id"],"additionalProperties":false}`),
		},
		{
			Name:        "kb_search_api",
			Description: "Search REST/API contracts, endpoints, and schema specifications.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"endpoint":{"type":"string"},"category":{"type":"string"},"language":{"type":"string"},"source_id":{"type":"string"},"tags":{"type":"array","items":{"type":"string"}},"page":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1,"maximum":100},"include_snippets":{"type":"boolean"},"auto_scope":{"type":"boolean","description":"Limit the search to the product version named in query, e.g. JDK 8 -> tag java8. Default true. Ignored when tags, source_id or path is set."},"query_rewrite":{"type":"boolean","description":"When a Korean question finds too little, retry with extracted terms. Identifiers, codes and quoted phrases are kept. Default false."},"max_tokens":{"type":"integer","minimum":200,"maximum":32000,"description":"Return section text packed into about this many tokens instead of the hit list; 2000 is recommended. Continue a cut section with kb_get_section and next_cursor."},"requested_scope":{"type":"string"}},"required":[],"additionalProperties":false}`),
		},
		{
			Name:        "kb_search_error",
			Description: "Search error codes, diagnostics, recovery guides, and troubleshooting runbooks.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"error_code":{"type":"string"},"query":{"type":"string"},"category":{"type":"string"},"language":{"type":"string"},"source_id":{"type":"string"},"tags":{"type":"array","items":{"type":"string"}},"page":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1,"maximum":100},"include_snippets":{"type":"boolean"},"auto_scope":{"type":"boolean","description":"Limit the search to the product version named in query, e.g. JDK 8 -> tag java8. Default true. Ignored when tags, source_id or path is set."},"query_rewrite":{"type":"boolean","description":"When a Korean question finds too little, retry with extracted terms. Identifiers, codes and quoted phrases are kept. Default false."},"max_tokens":{"type":"integer","minimum":200,"maximum":32000,"description":"Return section text packed into about this many tokens instead of the hit list; 2000 is recommended. Continue a cut section with kb_get_section and next_cursor."},"requested_scope":{"type":"string"}},"required":[],"additionalProperties":false}`),
		},
		{
			Name:        "kb_search_code",
			Description: "Search source code symbols, definitions, file paths, and programming examples.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{` + callProperty + `"symbol":{"type":"string"},"query":{"type":"string"},"path":{"type":"string"},"ext":{"type":"string"},"category":{"type":"string"},"language":{"type":"string"},"source_id":{"type":"string"},"tags":{"type":"array","items":{"type":"string"}},"page":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1,"maximum":100},"include_snippets":{"type":"boolean"},"auto_scope":{"type":"boolean","description":"Limit the search to the product version named in query, e.g. JDK 8 -> tag java8. Default true. Ignored when tags, source_id or path is set."},"query_rewrite":{"type":"boolean","description":"When a Korean question finds too little, retry with extracted terms. Identifiers, codes and quoted phrases are kept. Default false."},"max_tokens":{"type":"integer","minimum":200,"maximum":32000,"description":"Return section text packed into about this many tokens instead of the hit list; 2000 is recommended. Continue a cut section with kb_get_section and next_cursor."},"requested_scope":{"type":"string"}},"required":[],"additionalProperties":false}`),
		},
		{
			Name:        "kb_list_categories",
			Description: "List category document counts visible under the caller's effective ACL.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"language":{"type":"string"},"source_id":{"type":"string"},"tags":{"type":"array","items":{"type":"string"}},"requested_scope":{"type":"string"}},"required":[],"additionalProperties":false}`),
		},
	}
	if configuredParsers().available() {
		tools = append(tools, configTool)
	}
	return tools
}
