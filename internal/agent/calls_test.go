package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/index"
	"github.com/LeeYudok/dok3search-go/internal/search"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

// Re-exec the test binary to check the real subprocess boundary without ast-grep.
func TestMain(m *testing.M) {
	if len(os.Args) < 2 || os.Args[1] != "run" {
		os.Exit(m.Run())
	}
	body, _ := io.ReadAll(os.Stdin)
	if !slices.Equal(os.Args[1:], []string{"run", "--stdin", "--lang", "java", "--json=compact", "--pattern", "client.send($$$)"}) || os.Getenv("CALL_TEST_PRIVATE") != "" {
		os.Exit(2)
	}
	switch string(body) {
	case "client.send()":
		fmt.Print(`[{"text":"client.send()","range":{"byteOffset":{"start":0,"end":13}}}]`)
	case "send timeout":
		time.Sleep(10 * time.Second)
	case "send overflow":
		fmt.Print(strings.Repeat("x", 3<<20))
	default:
		fmt.Fprint(os.Stderr, "hidden diagnostic ", string(body))
		os.Exit(2)
	}
	os.Exit(0)
}

func callServer(path, body string, hidden bool) *MCPServer {
	docs := []domain.Document{{ID: "visible.java", Language: "java", Body: body, AclScope: domain.PublicScope()}}
	if hidden {
		scope, _ := domain.TryInternalScope("restricted")
		docs = append(docs, domain.Document{ID: "hidden.java", Language: "java", Body: "client.send(hidden)", AclScope: scope})
	}
	idx := index.NewInMemory("test", analyzer.NewBuiltinEngine())
	for _, d := range docs {
		idx.UpsertDocument(d)
	}
	idx.Commit(nil)
	svc := search.NewService(idx, storage.NewInMemoryStore(docs))
	svc.ASTGrepPath = path
	return NewMCPServer(svc, domain.AnonymousPublic())
}

func codeRPC(s *MCPServer, args string) JSONRPCResponse {
	r, _ := s.HandleMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"kb_search_code","arguments":` + args + `}}`)
	return r
}

func callResponse(t *testing.T, r JSONRPCResponse) search.CallResult {
	t.Helper()
	var result toolCallResult
	var calls search.CallResult
	if r.Error != nil || json.Unmarshal(r.Result, &result) != nil || json.Unmarshal(result.StructuredContent, &calls) != nil || calls.Sites == nil {
		t.Fatalf("unexpected result %+v %s", r.Error, r.Result)
	}
	return calls
}

const callArgs = `{"call":"client.send"}`

func TestCallRechecksStoreScope(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s := callServer(path, "client.send()", true)
	// Simulate stale hits after an ACL change, revision change, or deletion.
	hits := []domain.SearchHit{
		{DocumentID: "hidden.java"},
		{DocumentID: "visible.java", RevisionID: "old"},
		{DocumentID: "deleted.java"},
	}
	got := s.search.FilterCalls(domain.AnonymousPublic(), hits, "client.send", nil)
	if got.Status != "ok" || got.Candidates != 0 || got.Unsupported != 0 || len(got.Sites) != 0 {
		t.Fatal(got)
	}
}

func TestCallACLAndBounds(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CALL_TEST_PRIVATE", "must stay in parent")
	for _, tc := range []struct{ body, status string }{
		{"client.send()", "ok"},
		{"send error", "tool_error"},
		{"send timeout", "timeout"},
		{"send overflow", "limit_exceeded"},
		{"send " + strings.Repeat("x", 1<<20), "limit_exceeded"},
	} {
		s := callServer(path, tc.body, true)
		r := codeRPC(s, callArgs)
		got := callResponse(t, r)
		if got.Candidates != 1 || got.Status != tc.status || bytes.Contains(r.Result, []byte("hidden")) {
			t.Fatalf("%s: %s", tc.status, r.Result)
		}
		if tc.status == "ok" || tc.status == "tool_error" {
			other := codeRPC(callServer(path, tc.body, false), callArgs)
			if !bytes.Equal(other.Result, r.Result) {
				t.Fatal("invisible document changed response")
			}
		}
		if tc.status == "ok" && !slices.Equal(got.Sites, []search.CallSite{{File: "visible.java", Line: 1, Column: 1, Text: "client.send()"}}) {
			t.Fatal(got)
		}
	}
}

func TestCallValidationAndFallback(t *testing.T) {
	s := callServer("", "client.send()", false)
	baseline := codeRPC(s, `{"query":"send"}`)
	if baseline.Error != nil || !bytes.Contains(baseline.Result, []byte("visible.java")) {
		t.Fatal("ordinary search failed")
	}
	for _, status := range []string{"disabled", "missing_tool"} {
		if status == "missing_tool" {
			s.search.ASTGrepPath = filepath.Join(t.TempDir(), "absent")
		}
		if !bytes.Equal(rawJSON(s.tools()), rawJSON(ToolDefinitions())) || !bytes.Equal(baseline.Result, codeRPC(s, `{"query":"send"}`).Result) {
			t.Fatal("changed legacy response")
		}
		if got := callResponse(t, codeRPC(s, callArgs)); got.Status != status {
			t.Fatal(got)
		}
	}
	for _, args := range []string{`{"call":"client.send()"}`, `{"call":"$A.send"}`, `{"call":"a.b.c"}`, `{"call":"x.y --rewrite"}`, `{"call":null}`, `{"call":"x.y","rewrite":"z"}`, `{"call":"x.y","rule":"z"}`} {
		if r := codeRPC(s, args); r.Error == nil || r.Error.Code != JSONRPCInvalidParams {
			t.Fatal(args)
		}
	}
	if got := callResponse(t, codeRPC(s, `{"call":"a.b","language":"rust"}`)); got.Status != "unsupported_language" {
		t.Fatal(got)
	}
}

func TestRealASTGrep(t *testing.T) {
	path := os.Getenv("DOK3_AST_GREP_PATH")
	if path == "" {
		path = "/sw/bin/ast-grep"
	}
	if _, err := exec.LookPath(path); err != nil {
		t.Skip("ast-grep unavailable")
	}
	s := callServer(path, "class A { void f(){\nclient /*gap*/.send(client.send()); // client.send()\n} }", true)
	if !bytes.Contains(rawJSON(s.tools()), []byte(`"call"`)) {
		t.Fatal("missing schema")
	}
	got := callResponse(t, codeRPC(s, callArgs))
	if got.Status != "ok" || got.Candidates != 1 || len(got.Sites) != 2 || got.Sites[0].Line != 2 || got.Sites[1].Text != "client.send()" {
		t.Fatal(got)
	}
	if got := callResponse(t, codeRPC(s, `{"call":"other.send"}`)); got.Status != "ok" || len(got.Sites) != 0 {
		t.Fatal(got)
	}
	doc := domain.Document{ID: "a.go", Language: "go", Body: "package a\nfunc f(){ os.ReadFile(name) }"}
	svc := search.NewService(nil, storage.NewInMemoryStore([]domain.Document{doc}))
	svc.ASTGrepPath = path
	got = svc.FilterCalls(domain.AnonymousPublic(), []domain.SearchHit{{DocumentID: doc.ID}}, "os.ReadFile", nil)
	if got.Status != "ok" || len(got.Sites) != 1 || got.Sites[0].Text != "os.ReadFile(name)" {
		t.Fatal(got)
	}
}
