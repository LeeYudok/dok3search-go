package agent

import "fmt"

// RenderLLMsTxt renders the machine-readable /llms.txt agent discovery summary.
func RenderLLMsTxt(docCount int, mode string) string {
	return fmt.Sprintf(`# dok3search

Air-gapped document and code search platform (offline web_search / read_url replacement).

## Runtime
- mode: %s
- indexed_documents: %d

## Recommended Agent Retrieval Loop
1. Search with `+"`kb_search`"+` or `+"`kb_search_code`"+` (supports `+"`path:<dir>`"+`, `+"`ext:<ext>`"+`, `+"`sym:<name>`"+` operators).
2. Inspect `+"`hits[].matched_section_id`"+` and `+"`hits[].matched_line_start`"+`.
3. Read only the relevant section via `+"`kb_get_section(document_id, section_id)`"+` (returns `+"`citation.line_start..line_end`"+`), or use `+"`kb_get_document(..., toc_only=true)`"+` before fetching sections.
4. Read a whole document like a web page via `+"`kb_fetch(url)`"+` (document_id, source_uri or path); pass `+"`next_start_index`"+` back as `+"`start_index`"+` until it is null.

## Agent Protocols
- MCP (Streamable HTTP): POST /mcp (tools: kb_search, kb_search_code, kb_search_api, kb_search_error, kb_get_document, kb_get_section, kb_fetch, kb_list_categories)
- MCP (stdio): dok3search --mcp-stdio
- ACP: POST /acp (or dok3search --acp-stdio)
- A2A Agent Card: GET /.well-known/agent.json
- A2A JSON-RPC: POST /a2a (methods: tasks/send, tasks/get)

## REST API
- POST /api/v1/search (query, filters, page, limit, include_snippets)
- GET /api/v1/search/recommendations (q, category, limit)
- GET /api/v1/documents/{id}
- GET /api/v1/documents/{id}/sections/{section_id}
- GET /api/v1/corpora
- GET /health/ready
`, mode, docCount)
}
