package agent

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/auth"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/index"
	"github.com/LeeYudok/dok3search-go/internal/search"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

func testSearchService(t *testing.T) *search.Service {
	t.Helper()
	ops, _ := domain.TryInternalScope("ops")
	sp := "src/auth.go"
	docs := []domain.Document{
		{
			ID: "pub-1", RevisionID: "sha256:p1", SourceID: "local", Source: "local",
			Title: "Rust Error E0382", Summary: "Ownership move error", Category: "code",
			Tag: "rust", Tags: []string{"rust"}, Language: "rust", Version: "v1",
			SourceURI: "file:///src/auth.go", SamplePath: &sp, AclScope: domain.PublicScope(),
			Body: "ORA-00904 and E0382 verifyUser guide",
			Sections: []domain.DocumentSection{
				{SectionID: "sec-1", Heading: "verifyUser", Anchor: "sec-1", Order: 0, LineStart: 1, LineEnd: 10, Body: "func verifyUser() explanation"},
			},
		},
		{
			ID: "priv-1", RevisionID: "sha256:s1", SourceID: "local", Source: "local",
			Title: "Internal Ops", Summary: "Secret", Category: "policy",
			Tag: "ops", Tags: []string{"ops"}, Language: "ko", Version: "v1",
			SourceURI: "file:///secret.md", AclScope: ops, Body: "E0382 secret ops",
		},
	}
	st := storage.NewInMemoryStore(docs)
	idx := index.NewInMemory("gen-agent", analyzer.NewBuiltinEngine())
	for _, d := range st.ListDocuments() {
		idx.UpsertDocument(d)
	}
	idx.Commit(nil)
	return search.NewService(idx, st)
}

func TestMCPStdioAndTools(t *testing.T) {
	svc := testSearchService(t)
	srv := NewMCPServer(svc, domain.AnonymousPublic())

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2026-07-28"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"kb_search_error","arguments":{"error_code":"E0382"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"kb_get_document","arguments":{"document_id":"pub-1","toc_only":true}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"kb_get_section","arguments":{"document_id":"pub-1","section_id":"sec-1"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"kb_list_categories","arguments":{}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := srv.ServeReaderWriter(strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeReaderWriter: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 6 {
		t.Fatalf("expected 6 responses (notification ignored), got %d:\n%s", len(lines), out.String())
	}
	if !strings.Contains(lines[1], `"kb_search_code"`) || !strings.Contains(lines[2], `"pub-1"`) || strings.Contains(lines[2], `"priv-1"`) {
		t.Fatalf("unexpected MCP tool output:\n%s", out.String())
	}
}

func TestAgentHTTPRoutesAuthACPA2AAndLLMsTxt(t *testing.T) {
	svc := testSearchService(t)
	mcpAuth, err := auth.ParseConfig("bearer", "", "", "tok123:agent:public")
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	mux := http.NewServeMux()
	MountRoutes(mux, HTTPConfig{Search: svc, Mode: "test-go", MCPTokens: mcpAuth})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// 1. /mcp without token -> 401.
	r401, _ := http.Post(ts.URL+"/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	r401.Body.Close()
	if r401.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /mcp = %d, want 401", r401.StatusCode)
	}

	// 2. /mcp with valid Bearer token -> 200.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Authorization", "Bearer tok123")
	req.Header.Set("Content-Type", "application/json")
	r200, err := http.DefaultClient.Do(req)
	if err != nil || r200.StatusCode != http.StatusOK {
		t.Fatalf("authenticated /mcp = %v, err=%v", r200, err)
	}
	r200.Body.Close()

	// 3. /mcp header mismatch -> 400 with -32020.
	reqMis, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	reqMis.Header.Set("Authorization", "Bearer tok123")
	reqMis.Header.Set(HeaderMCPMethod, "tools/list")
	rMis, _ := http.DefaultClient.Do(reqMis)
	var misResp JSONRPCResponse
	_ = json.NewDecoder(rMis.Body).Decode(&misResp)
	rMis.Body.Close()
	if rMis.StatusCode != http.StatusBadRequest || misResp.Error == nil || misResp.Error.Code != JSONRPCHeaderMismatch {
		t.Fatalf("header mismatch got status=%d resp=%+v", rMis.StatusCode, misResp)
	}

	// 4. POST /acp search.
	acpResp, _ := http.Post(ts.URL+"/acp", "application/json", strings.NewReader(`{"action":"search","query":"E0382"}`))
	var acpBody ACPResponse
	_ = json.NewDecoder(acpResp.Body).Decode(&acpBody)
	acpResp.Body.Close()
	if acpResp.StatusCode != http.StatusOK || acpBody.Search == nil || acpBody.Search.TotalHits != 1 {
		t.Fatalf("ACP search = status %d body=%+v", acpResp.StatusCode, acpBody)
	}

	// 5. GET /.well-known/agent.json + POST /a2a tasks/send & tasks/get.
	cardResp, _ := http.Get(ts.URL + "/.well-known/agent.json")
	cardResp.Body.Close()
	if cardResp.StatusCode != http.StatusOK {
		t.Fatalf("agent.json status = %d", cardResp.StatusCode)
	}
	sendReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/a2a", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"t1","message":{"parts":[{"type":"text","text":"E0382"}]}}}`))
	sendReq.Header.Set("Authorization", "Bearer tok123")
	sendResp, _ := http.DefaultClient.Do(sendReq)
	sendResp.Body.Close()
	if sendResp.StatusCode != http.StatusOK {
		t.Fatalf("a2a tasks/send status = %d", sendResp.StatusCode)
	}

	// 6. GET /llms.txt.
	llmsResp, _ := http.Get(ts.URL + "/llms.txt")
	var lbuf bytes.Buffer
	_, _ = lbuf.ReadFrom(llmsResp.Body)
	llmsResp.Body.Close()
	if llmsResp.StatusCode != http.StatusOK || !strings.Contains(lbuf.String(), "kb_search") {
		t.Fatalf("/llms.txt status=%d body=%s", llmsResp.StatusCode, lbuf.String())
	}
}

func TestKBFetchToolAndACPAction(t *testing.T) {
	svc := testSearchService(t)
	srv := NewMCPServer(svc, domain.AnonymousPublic())

	list, _ := srv.HandleMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if !strings.Contains(string(list.Result), `"kb_fetch"`) || len(ToolDefinitions()) != 8 {
		t.Fatalf("tools/list = %s", list.Result)
	}

	type fetchCall struct {
		StructuredContent domain.FetchResponse `json:"structuredContent"`
		IsError           bool                 `json:"isError"`
		Content           []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	call := func(args string) fetchCall {
		t.Helper()
		resp, _ := srv.HandleMessage(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"kb_fetch","arguments":` + args + `}}`)
		if resp.Error != nil {
			t.Fatalf("kb_fetch %s: rpc error %+v", args, resp.Error)
		}
		var out fetchCall
		if err := json.Unmarshal(resp.Result, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	first := call(`{"url":"file:///src/auth.go","max_chars":10}`)
	fr := first.StructuredContent
	if first.IsError || fr.DocumentID != "pub-1" || fr.Content != "ORA-00904 " || fr.NextStartIndex == nil || *fr.NextStartIndex != 10 || len(fr.Sections) != 1 {
		t.Fatalf("first page = %+v", first)
	}
	rest := call(`{"url":"src/auth.go","start_index":10}`).StructuredContent
	if fr.Content+rest.Content != "ORA-00904 and E0382 verifyUser guide" || rest.NextStartIndex != nil {
		t.Fatalf("second page = %+v", rest)
	}
	if hidden := call(`{"url":"file:///secret.md"}`); !hidden.IsError || !strings.Contains(hidden.Content[0].Text, "no document found") {
		t.Fatalf("private doc by uri = %+v", hidden)
	}
	if bad, _ := srv.HandleMessage(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"kb_fetch","arguments":{}}}`); bad.Error == nil || bad.Error.Code != JSONRPCInvalidParams {
		t.Fatalf("missing url = %+v", bad)
	}

	maxChars := 5
	acp, err := NewACPAdapter(svc).Handle(domain.AnonymousPublic(), ACPRequest{Action: "fetch", URL: "pub-1", StartIndex: 4, MaxChars: &maxChars})
	if err != nil || acp.Kind != "fetch" || acp.Fetch == nil || acp.Fetch.Content != "00904" {
		t.Fatalf("ACP fetch = %+v, %v", acp, err)
	}
	if !strings.Contains(RenderLLMsTxt(1, "test"), "kb_fetch") {
		t.Fatal("llms.txt does not mention kb_fetch")
	}
}

// Revision 2026-07-28 requires resultType in every result and caching hints in
// tools/list and server/discover. Strict clients drop the connection otherwise.
func TestMCPResultsCarryRequiredFields(t *testing.T) {
	srv := NewMCPServer(testSearchService(t), domain.AnonymousPublic())
	for _, c := range []struct {
		name, method, params string
		cacheable, isError   bool
	}{
		{"list", "tools/list", `{}`, true, false},
		{"discover", "server/discover", `{}`, true, false},
		{"call", "tools/call", `{"name":"kb_search","arguments":{"query":"E0382"}}`, false, false},
		{"failed call", "tools/call", `{"name":"kb_get_document","arguments":{"document_id":"missing"}}`, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			resp, ok := srv.HandleMessage(`{"jsonrpc":"2.0","id":1,"method":"` + c.method + `","params":` + c.params + `}`)
			if !ok || resp.Error != nil {
				t.Fatalf("response = %+v, ok = %v", resp, ok)
			}
			var got struct {
				ResultType string  `json:"resultType"`
				TTLMs      *int    `json:"ttlMs"`
				CacheScope *string `json:"cacheScope"`
				IsError    bool    `json:"isError"`
			}
			if err := json.Unmarshal(resp.Result, &got); err != nil {
				t.Fatal(err)
			}
			if got.ResultType != "complete" || got.IsError != c.isError {
				t.Errorf("resultType = %q, isError = %v", got.ResultType, got.IsError)
			}
			if c.cacheable && (got.TTLMs == nil || *got.TTLMs < 0 || got.CacheScope == nil || *got.CacheScope != "private") {
				t.Errorf("caching hints missing: %s", resp.Result)
			}
		})
	}
	// Clients of earlier revisions may reject fields in an empty result.
	if resp, _ := srv.HandleMessage(`{"jsonrpc":"2.0","id":1,"method":"ping"}`); string(resp.Result) != "{}" {
		t.Errorf("ping result = %s, want {}", resp.Result)
	}
}
