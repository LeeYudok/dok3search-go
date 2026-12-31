package doccheck

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/agent"
)

var update = flag.Bool("update-manual", false, "regenerate docs/fields.md")

const root = "../../.."

func read(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(data), "\r\n", "\n")
}

func TestManual(t *testing.T) {
	pages, err := filepath.Glob(filepath.Join(root, "docs", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	index := read(t, "docs/index.md")
	link := regexp.MustCompile("]\\(([^)]+)\\)")
	for _, path := range append(pages, filepath.Join(root, "README.md")) {
		name, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatal(err)
		}
		body := read(t, name)
		if filepath.Dir(name) == "docs" && filepath.Base(name) != "index.md" && !strings.Contains(index, "("+filepath.Base(name)+")") {
			t.Errorf("missing index link: %s", name)
		}
		for _, m := range link.FindAllStringSubmatch(body, -1) {
			dest, _, _ := strings.Cut(m[1], "#")
			if strings.Contains(dest, "://") || dest == "" {
				continue
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(path), dest)); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		if strings.Count(body, "```")%2 != 0 {
			t.Errorf("%s: unclosed fence", name)
		}
		for _, block := range regexp.MustCompile("(?s)```json(l?)\n(.*?)```").FindAllStringSubmatch(body, -1) {
			items := []string{block[2]}
			if block[1] == "l" {
				items = strings.Split(strings.TrimSpace(block[2]), "\n")
			}
			for _, item := range items {
				if !json.Valid([]byte(item)) {
					t.Errorf("%s: invalid JSON: %s", name, item)
				}
			}
		}
	}
	config := read(t, "docs/configuration.md")
	for _, m := range regexp.MustCompile(`getenv\("(DOK3_\w+)"\)`).FindAllStringSubmatch(read(t, "cmd/dok3search/config.go"), -1) {
		if !strings.Contains(config, "`"+m[1]+"`") {
			t.Errorf("missing setting %s", m[1])
		}
	}
	for _, pair := range [][2]string{{"internal/api/router.go", "docs/rest.md"}, {"internal/agent/http.go", "docs/agents.md"}} {
		body := read(t, pair[1])
		for _, m := range regexp.MustCompile(`HandleFunc\("([A-Z]+) ([^"]+)"`).FindAllStringSubmatch(read(t, pair[0]), -1) {
			want := m[1] + " " + m[2]
			if pair[1] == "docs/rest.md" {
				want = "| " + m[1] + " | `" + m[2] + "`"
			}
			if !strings.Contains(body, want) {
				t.Errorf("%s: missing %s", pair[1], want)
			}
		}
	}
	guide := read(t, "docs/agents.md")
	for _, tool := range agent.ToolDefinitions() {
		if !strings.Contains(guide, "| `"+tool.Name+"` |") {
			t.Errorf("missing tool %s", tool.Name)
		}
	}
}

// Derive the wire field inventory from tagged structures, including local A2A types.
func TestFields(t *testing.T) {
	var b strings.Builder
	b.WriteString("[홈](index.md) / [REST API](rest.md) / [에이전트 연동](agents.md)\n\n# JSON 필드 사전\n\n")
	b.WriteString("이 표는 Go 구조체에서 생성한다. 각 행은 한 객체의 필드와 Go 자료형을 선언 순서로 보여 준다. `[]`는 배열, `*`는 포인터다. `?`는 직렬화할 때 빈 값을 생략할 수 있다는 뜻이다. 요청의 필수 여부는 [API 안내](rest.md)를 참조한다. `AclScope`는 문자열이고 `json.RawMessage`는 요청이나 응답에 따라 구조가 달라지는 JSON이다.\n\n")
	b.WriteString("`searchAPIPayload`와 `searchAPIResponse`는 각각 `SearchRequest`와 `SearchResponse`의 필드를 같은 깊이에 포함한다. 문서 조회는 `DocumentDetail`, 문서 저장은 `Document`를 반환한다. [갱신 방법](development.md)을 따른다.\n")
	for _, source := range []struct{ title, path string }{
		{"HTTP 요청과 응답", "api/router.go"}, {"검색과 파일", "domain/search.go"}, {"문서와 인용", "domain/document.go"}, {"문서 가져오기", "domain/fetch.go"}, {"관리", "domain/admin.go"},
		{"JSON-RPC와 도구", "agent/protocol.go"}, {"MCP", "agent/mcp.go"}, {"MCP 설정 조회", "agent/config.go"}, {"ACP", "agent/acp.go"}, {"A2A", "agent/a2a.go"},
	} {
		path := "internal/" + source.path
		file, err := parser.ParseFile(token.NewFileSet(), path, read(t, path), 0)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "\n## [%s](../%s)\n\n| 객체 | 필드와 자료형 |\n|---|---|\n", source.title, path)
		seen := map[string]string{}
		var function string
		ast.Inspect(file, func(n ast.Node) bool {
			var name string
			var s *ast.StructType
			switch node := n.(type) {
			case *ast.FuncDecl:
				function = node.Name.Name
			case *ast.TypeSpec:
				name = node.Name.Name
				s, _ = node.Type.(*ast.StructType)
			case *ast.CompositeLit:
				// Anonymous response objects, e.g. MCP initialize and discover.
				name = function + " result"
				s, _ = node.Type.(*ast.StructType)
			}
			if s == nil {
				return true
			}
			var fields []string
			for _, field := range s.Fields.List {
				if field.Tag == nil {
					continue
				}
				tag, err := strconv.Unquote(field.Tag.Value)
				if err != nil {
					t.Fatal(err)
				}
				name, options, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
				if name == "" || name == "-" {
					continue
				}
				if strings.Contains(options, "omitempty") {
					name += "?"
				}
				typ := types.ExprString(field.Type)
				if strings.HasPrefix(typ, "struct") {
					typ = "object"
				}
				fields = append(fields, "`"+name+" "+typ+"`")
			}
			row := strings.Join(fields, ", ")
			if row != "" && seen[name] != row {
				fmt.Fprintf(&b, "| `%s` | %s |\n", name, row)
				seen[name] = row
			}
			return true
		})
	}
	path := "docs/fields.md"
	if *update {
		if err := os.WriteFile(filepath.Join(root, path), []byte(b.String()), 0644); err != nil {
			t.Fatal(err)
		}
	} else if b.String() != read(t, path) {
		t.Fatal("JSON fields changed: go test ./scripts/go/doccheck -run TestFields -update-manual")
	}
}
