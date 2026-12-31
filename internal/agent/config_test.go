package agent

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/index"
	"github.com/LeeYudok/dok3search-go/internal/search"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

type configFixture struct {
	File, Body, Status string
	Value              json.RawMessage
}

func fixtures(t *testing.T) []configFixture {
	b, err := os.ReadFile("../../eval/config/fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var f []configFixture
	if err = json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f
}
func configService(f []configFixture) *search.Service {
	idx := index.NewInMemory("test", analyzer.NewBuiltinEngine())
	var docs []domain.Document
	for _, row := range f {
		d := domain.Document{ID: "id-" + row.File, Title: row.File, SamplePath: &row.File, Body: row.Body, AclScope: domain.PublicScope()}
		docs = append(docs, d)
		idx.UpsertDocument(d)
	}
	idx.Commit(nil)
	return search.NewService(idx, storage.NewInMemoryStore(docs))
}

func configCall(s *MCPServer, args string) JSONRPCResponse {
	r, _ := s.HandleMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"kb_get_config","arguments":` + args + `}}`)
	return r
}

func configPayload(t *testing.T, r JSONRPCResponse) configResult {
	t.Helper()
	var data toolCallResult
	var result configResult
	if bytes.Contains(rawJSON(r), []byte("CANARY")) {
		t.Fatal("sensitive output")
	}
	if r.Error != nil || json.Unmarshal(r.Result, &data) != nil || json.Unmarshal(data.StructuredContent, &result) != nil {
		t.Fatal("missing config response")
	}
	return result
}

// allowSlowParsers keeps a slow first start of jq or yq on a busy machine from
// failing tests that check values. The limit itself is tested with runParser.
func allowSlowParsers(t *testing.T) {
	old := configTimeout
	configTimeout = 30 * time.Second
	t.Cleanup(func() { configTimeout = old })
}

const portSegments = `["app","nodes",0,"port"]`

func TestConfigFixtures(t *testing.T) {
	allowSlowParsers(t)
	f := fixtures(t)
	s := NewMCPServer(configService(f), domain.AnonymousPublic())
	for _, row := range f {
		t.Run(row.File, func(t *testing.T) {
			name, env := "yq", "DOK3_YQ_PATH"
			if strings.HasSuffix(row.File, ".json") {
				name, env = "jq", "DOK3_JQ_PATH"
			}
			file, err := exec.LookPath(name)
			if err != nil {
				t.Skip(name + " unavailable")
			}
			t.Setenv(env, file)
			for _, selector := range []string{`"path":"` + row.File + `"`, `"document_id":"id-` + row.File + `"`} {
				result := configPayload(t, configCall(s, `{`+selector+`,"segments":`+portSegments+`}`))
				var want, got any
				if row.Value != nil {
					_ = json.Unmarshal(row.Value, &want)
					_ = json.Unmarshal(result.Value, &got)
				}
				if result.Status != row.Status || !bytes.Equal(rawJSON(want), rawJSON(got)) || result.Path != row.File || result.DocumentID != "id-"+row.File || string(rawJSON(result.Segments)) != portSegments || row.Value != nil && (result.Type != configType(row.Value) || result.Value == nil) {
					t.Errorf("wrong result for %s: %s", selector, rawJSON(result))
				}
			}
		})
	}
}

func TestConfigACL(t *testing.T) {
	t.Setenv("DOK3_JQ_PATH", filepath.Join(t.TempDir(), "missing"))
	t.Setenv("DOK3_YQ_PATH", "")
	scope, _ := domain.TryInternalScope("ops")
	hidden := "hidden.json"
	common := "shared.json"
	docs := []domain.Document{
		{ID: "private", SamplePath: &hidden, AclScope: scope, Body: "CANARY"},
		{ID: "private2", SamplePath: &common, AclScope: scope, Body: "CANARY"},
		{ID: "visible", SamplePath: &common, AclScope: domain.PublicScope(), Body: "{}"},
	}
	idx := index.NewInMemory("test", analyzer.NewBuiltinEngine())
	for _, d := range docs {
		idx.UpsertDocument(d)
	}
	idx.Commit(nil)
	s := NewMCPServer(search.NewService(idx, storage.NewInMemoryStore(docs)), domain.AnonymousPublic())
	absent := configCall(s, `{"document_id":"absent","segments":["x"]}`)
	if configPayload(t, absent).Status != "not_found" {
		t.Fatal("absence")
	}
	for _, arg := range []string{`"document_id":"private"`, `"path":"hidden.json"`, `"path":"absent.json"`} {
		if !bytes.Equal(rawJSON(absent), rawJSON(configCall(s, `{`+arg+`,"segments":["x"]}`))) {
			t.Fatal("hidden response differs")
		}
	}
	got := configPayload(t, configCall(s, `{"path":"shared.json","segments":["x"]}`))
	if got.DocumentID != "visible" || got.Status != "tool_missing" {
		t.Fatal(got)
	}
}

func TestConfigGuard(t *testing.T) {
	t.Setenv("DOK3_JQ_PATH", "")
	t.Setenv("DOK3_YQ_PATH", "")
	s := NewMCPServer(testSearchService(t), domain.AnonymousPublic())
	if len(ToolDefinitions()) != 8 || configCall(s, "{}").Error == nil {
		t.Fatal("enabled by default")
	}
	t.Setenv("DOK3_JQ_PATH", filepath.Join(t.TempDir(), "missing"))
	if len(ToolDefinitions()) != 8 {
		t.Fatal("listed missing tool")
	}
	file, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOK3_JQ_PATH", file)
	for _, method := range []string{"tools/list", "server/discover"} {
		r, _ := s.HandleMessage(`{"jsonrpc":"2.0","id":1,"method":"` + method + `"}`)
		if !bytes.Contains(r.Result, []byte("kb_get_config")) {
			t.Fatal(method)
		}
	}
	for _, bad := range []string{`[]`, `[null]`, `[true]`, `[-1]`, `[1.5]`, `[{}]`, `".x"`, `[""]`, `[2147483648]`, `["x"],"expression":"env"`, `["x"],"path":"a.json"`} {
		if configCall(s, `{"document_id":"pub-1","segments":`+bad+`}`).Error == nil {
			t.Fatal(bad)
		}
	}
	if configCall(s, `{"path":"../a.json","segments":[0]}`).Error == nil {
		t.Fatal("traversal")
	}
	if configPayload(t, configCall(s, `{"document_id":"pub-1","segments":[0]}`)).Status != "unsupported_format" {
		t.Fatal("format")
	}
	if _, status := runParser(file, nil, "", time.Nanosecond); status != "timeout" {
		t.Fatal(status)
	}
	if configuredParsers().extract(".json", strings.Repeat(" ", configLimit+1), nil).Status != "input_limit" {
		t.Fatal("input")
	}
	var out configOutput
	if _, err := out.Write(make([]byte, configLimit+1)); err == nil || !out.overflow {
		t.Fatal("output")
	}
}

func TestConfigLiteralAndMask(t *testing.T) {
	root := json.RawMessage(`{"dbPassword":[{"nested":"CANARY"}],"url":"https://example.invalid/?access_token=CANARY","x | env":false,"a.b":[]}`)
	for segments, want := range map[string]string{`["dbPassword",0,"nested"]`: `"***"`, `["url"]`: `"***"`, `["x | env"]`: "false", `["a.b"]`: "[]"} {
		var path []json.RawMessage
		_ = json.Unmarshal([]byte(segments), &path)
		if string(configLookup(root, path).Value) != want {
			t.Fatal(segments)
		}
	}
}

func TestConfigYAMLBoundaries(t *testing.T) {
	allowSlowParsers(t)
	file, err := exec.LookPath("yq")
	if err != nil {
		t.Skip("yq unavailable")
	}
	p := configParsers{yq: file}
	for body, want := range map[string]string{
		"---\n---\na: 1":     "multiple_documents",
		"a: [INVALID_CANARY": "parse_error",
		"a: false":           "value",
	} {
		result := p.extract(".yaml", body, []json.RawMessage{rawJSON("a")})
		if result.Status != want || bytes.Contains(rawJSON(result), []byte("CANARY")) {
			t.Fatal(result.Status)
		}
	}
}
