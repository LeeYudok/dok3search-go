package agent

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"path"
	"strings"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

var configTool = ToolDefinition{
	Name:        "kb_get_config",
	Description: "Read a stored JSON or YAML setting by document_id or exact relative path. Supply keys and zero-based indexes in segments. Sensitive values are masked.",
	InputSchema: json.RawMessage(`{"type":"object","properties":{"document_id":{"type":"string","minLength":1},"path":{"type":"string","minLength":1},"segments":{"type":"array","minItems":1,"maxItems":32,"items":{"oneOf":[{"type":"string","minLength":1,"maxLength":256},{"type":"integer","minimum":0,"maximum":2147483647}]}}},"required":["segments"],"oneOf":[{"required":["document_id"]},{"required":["path"]}],"additionalProperties":false}`),
}

type configArgs struct {
	DocumentID string            `json:"document_id"`
	Path       string            `json:"path"`
	Segments   []json.RawMessage `json:"segments"`
}

type configResult struct {
	Status     string            `json:"status"`
	DocumentID string            `json:"document_id,omitempty"`
	Path       string            `json:"path,omitempty"`
	Segments   []json.RawMessage `json:"segments,omitempty"`
	Type       string            `json:"type,omitempty"`
	Value      json.RawMessage   `json:"value,omitempty"`
}

func validRelative(p string) bool {
	return fs.ValidPath(p) && p != "." && strings.TrimSpace(p) == p && !strings.ContainsAny(p, "\\:\x00")
}

func (a configArgs) valid() bool {
	if (a.DocumentID == "") == (a.Path == "") || (a.Path != "" && !validRelative(a.Path)) || len(a.Segments) == 0 || len(a.Segments) > 32 {
		return false
	}
	for _, s := range a.Segments {
		if s[0] == '"' {
			var k string
			if json.Unmarshal(s, &k) != nil || k == "" || len([]rune(k)) > 256 || strings.ContainsRune(k, 0) {
				return false
			}
		} else {
			var i int32
			if s[0] < '0' || s[0] > '9' || json.Unmarshal(s, &i) != nil {
				return false
			}
		}
	}
	return true
}

func (s *MCPServer) callConfig(p domain.Principal, id, raw json.RawMessage, parsers configParsers) JSONRPCResponse {
	var a configArgs
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&a) != nil || !a.valid() {
		return jsonRPCErr(id, JSONRPCInvalidParams, "expected document_id or exact relative path and nonempty key/index segments", nil)
	}
	absent := configResult{Status: "not_found"}
	if a.Path != "" {
		limit := 2
		files := s.search.LookupFiles(p, domain.FileBatchRequest{Paths: []string{a.Path}, Limit: &limit}).Files
		if len(files) == 0 {
			return mcpToolSuccess(id, absent)
		}
		if len(files) > 1 {
			return mcpToolSuccess(id, configResult{Status: "ambiguous_path"})
		}
		a.DocumentID = files[0].DocumentID
	}
	doc, err := s.search.GetDocument(p, a.DocumentID)
	if err != nil {
		return mcpToolSuccess(id, absent)
	}
	file := strings.TrimPrefix(doc.SourceURI, "file:///")
	if doc.SamplePath != nil && *doc.SamplePath != "" {
		file = *doc.SamplePath
	}
	file = strings.TrimPrefix(strings.ReplaceAll(file, "\\", "/"), "./")
	if a.Path != "" && file != a.Path {
		return mcpToolSuccess(id, absent)
	}
	result := parsers.extract(path.Ext(file), doc.Body, a.Segments)
	result.DocumentID = doc.ID
	if validRelative(file) {
		result.Path = file
	}
	result.Segments = a.Segments
	return mcpToolSuccess(id, result)
}
