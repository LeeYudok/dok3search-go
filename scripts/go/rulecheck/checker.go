package main

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const modulePrefix = "github.com/LeeYudok/dok3search-go/"

// AllRules lists every rule implemented by rulecheck in canonical order.
var AllRules = []string{
	"zero_external_deps",
	"layer_imports",
	"no_any_type",
	"no_panic_internal",
	"no_init_internal",
}

// Violation represents a single rule violation at a file/line location.
type Violation struct {
	Rule   string
	File   string
	Line   int
	Detail string
}

func (v Violation) Key() string {
	return v.Rule + " " + v.File
}

func (v Violation) String() string {
	return fmt.Sprintf("%s:%d: [%s] %s", v.File, v.Line, v.Rule, v.Detail)
}

// Baseline holds the parsed baseline rules and allowed violation counts.
type Baseline struct {
	Rules  []string
	Counts map[string]int
}

// ParseBaseline parses baseline text with a required @rules header.
func ParseBaseline(raw string) (*Baseline, error) {
	b := &Baseline{Counts: make(map[string]int)}
	scanner := bufio.NewScanner(strings.NewReader(raw))
	lineNo := 0
	seenHeader := false
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "@rules ") {
			if seenHeader {
				return nil, fmt.Errorf("baseline:%d: duplicate @rules header", lineNo)
			}
			b.Rules = strings.Fields(strings.TrimPrefix(line, "@rules "))
			seenHeader = true
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return nil, fmt.Errorf("baseline:%d: invalid entry %q", lineNo, line)
		}
		rule, file := fields[0], fields[1]
		count := 1
		if len(fields) >= 3 && strings.HasPrefix(fields[2], "x") {
			n, err := strconv.Atoi(strings.TrimPrefix(fields[2], "x"))
			if err != nil || n < 1 {
				return nil, fmt.Errorf("baseline:%d: invalid count %q", lineNo, fields[2])
			}
			count = n
		}
		key := rule + " " + file
		b.Counts[key] += count
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan baseline: %w", err)
	}
	if !seenHeader {
		return nil, fmt.Errorf("baseline missing @rules header")
	}
	got := slices.Clone(b.Rules)
	want := slices.Clone(AllRules)
	sort.Strings(got)
	sort.Strings(want)
	if !slices.Equal(got, want) {
		return nil, fmt.Errorf("baseline @rules %v does not match implemented rules %v", b.Rules, AllRules)
	}
	return b, nil
}

// CheckRepo inspects go.mod and all Go source files under root.
func CheckRepo(root string) ([]Violation, error) {
	var violations []Violation

	goModPath := filepath.Join(root, "go.mod")
	modBytes, err := os.ReadFile(goModPath)
	if err != nil {
		return nil, fmt.Errorf("read go.mod: %w", err)
	}
	violations = append(violations, checkGoMod(string(modBytes))...)

	var files []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "bin" || name == "data" || name == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".go") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk repo: %w", err)
	}
	sort.Strings(files)

	fset := token.NewFileSet()
	for _, absPath := range files {
		rel, err := filepath.Rel(root, absPath)
		if err != nil {
			return nil, fmt.Errorf("rel path: %w", err)
		}
		rel = filepath.ToSlash(rel)
		src, err := os.ReadFile(absPath)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", rel, err)
		}
		fileViolations, err := checkFileSource(fset, rel, src)
		if err != nil {
			return nil, err
		}
		violations = append(violations, fileViolations...)
	}

	sort.Slice(violations, func(i, j int) bool {
		if violations[i].File != violations[j].File {
			return violations[i].File < violations[j].File
		}
		if violations[i].Line != violations[j].Line {
			return violations[i].Line < violations[j].Line
		}
		if violations[i].Rule != violations[j].Rule {
			return violations[i].Rule < violations[j].Rule
		}
		return violations[i].Detail < violations[j].Detail
	})
	return violations, nil
}

func checkGoMod(content string) []Violation {
	var out []Violation
	scanner := bufio.NewScanner(strings.NewReader(content))
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "//") || line == "" {
			continue
		}
		if strings.HasPrefix(line, "require") {
			out = append(out, Violation{
				Rule:   "zero_external_deps",
				File:   "go.mod",
				Line:   lineNo,
				Detail: "go.mod must not contain require directives",
			})
		}
	}
	return out
}

func checkFileSource(fset *token.FileSet, rel string, src []byte) ([]Violation, error) {
	file, err := parser.ParseFile(fset, rel, src, parser.ParseComments)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", rel, err)
	}

	var out []Violation
	isTest := strings.HasSuffix(rel, "_test.go")
	isInternal := strings.HasPrefix(rel, "internal/")
	area := classifyArea(rel)

	for _, imp := range file.Imports {
		importPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		line := fset.Position(imp.Pos()).Line
		if !isStdlibOrLocal(importPath) {
			out = append(out, Violation{
				Rule:   "zero_external_deps",
				File:   rel,
				Line:   line,
				Detail: fmt.Sprintf("external import %q is forbidden", importPath),
			})
			continue
		}
		if !isTest && !isImportAllowed(area, importPath) {
			out = append(out, Violation{
				Rule:   "layer_imports",
				File:   rel,
				Line:   line,
				Detail: fmt.Sprintf("area %q forbids import %q", area, importPath),
			})
		}
	}

	if isInternal && !isTest {
		out = append(out, checkNoInit(fset, rel, file)...)
		out = append(out, checkNoPanic(fset, rel, file)...)
		out = append(out, checkNoAnyType(fset, rel, file)...)
	}

	return out, nil
}

func isStdlibOrLocal(importPath string) bool {
	if strings.HasPrefix(importPath, modulePrefix) {
		return true
	}
	firstSeg, _, _ := strings.Cut(importPath, "/")
	return !strings.Contains(firstSeg, ".")
}

func classifyArea(rel string) string {
	switch {
	case strings.HasPrefix(rel, "internal/domain/"):
		return "domain"
	case strings.HasPrefix(rel, "internal/parser/"):
		return "parser"
	case strings.HasPrefix(rel, "internal/analyzer/"),
		strings.HasPrefix(rel, "internal/index/"),
		strings.HasPrefix(rel, "internal/storage/"),
		strings.HasPrefix(rel, "internal/indexmgr/"),
		strings.HasPrefix(rel, "internal/search/"),
		strings.HasPrefix(rel, "internal/connectors/"):
		return "core"
	case strings.HasPrefix(rel, "internal/auth/"),
		strings.HasPrefix(rel, "internal/api/"),
		strings.HasPrefix(rel, "internal/agent/"),
		strings.HasPrefix(rel, "internal/classifier/"),
		strings.HasPrefix(rel, "internal/embedding/"),
		strings.HasPrefix(rel, "internal/ocr/"):
		return "adapter"
	case strings.HasPrefix(rel, "cmd/"),
		strings.HasPrefix(rel, "scripts/"):
		return "tool"
	default:
		// Unknown directories default to strictest area.
		return "domain"
	}
}

func isImportAllowed(area, importPath string) bool {
	switch area {
	case "tool":
		return true
	case "adapter":
		if strings.HasPrefix(importPath, "archive/") || strings.HasPrefix(importPath, "encoding/xml") {
			return false
		}
		return true
	case "parser":
		if strings.HasPrefix(importPath, "net/http") {
			return false
		}
		if strings.HasPrefix(importPath, modulePrefix) {
			return importPath == modulePrefix+"internal/domain"
		}
		return true
	case "core":
		if strings.HasPrefix(importPath, "net/http") ||
			strings.HasPrefix(importPath, "archive/") ||
			importPath == "encoding/xml" {
			return false
		}
		if strings.HasPrefix(importPath, modulePrefix) {
			return !strings.HasPrefix(importPath, modulePrefix+"internal/api") &&
				!strings.HasPrefix(importPath, modulePrefix+"internal/auth")
		}
		return true
	case "domain":
		if strings.HasPrefix(importPath, modulePrefix) {
			return false
		}
		if strings.HasPrefix(importPath, "net/") ||
			strings.HasPrefix(importPath, "os") ||
			strings.HasPrefix(importPath, "archive/") ||
			importPath == "encoding/xml" {
			return false
		}
		return true
	default:
		return false
	}
}

func checkNoInit(fset *token.FileSet, rel string, file *ast.File) []Violation {
	var out []Violation
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		if fn.Name.Name == "init" {
			out = append(out, Violation{
				Rule:   "no_init_internal",
				File:   rel,
				Line:   fset.Position(fn.Pos()).Line,
				Detail: "func init() is forbidden in internal packages",
			})
		}
	}
	return out
}

func checkNoPanic(fset *token.FileSet, rel string, file *ast.File) []Violation {
	var out []Violation
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		ident, ok := call.Fun.(*ast.Ident)
		if ok && ident.Name == "panic" {
			out = append(out, Violation{
				Rule:   "no_panic_internal",
				File:   rel,
				Line:   fset.Position(call.Pos()).Line,
				Detail: "panic() is forbidden in internal packages",
			})
		}
		return true
	})
	return out
}

func checkNoAnyType(fset *token.FileSet, rel string, file *ast.File) []Violation {
	var out []Violation
	record := func(pos token.Pos, detail string) {
		out = append(out, Violation{
			Rule:   "no_any_type",
			File:   rel,
			Line:   fset.Position(pos).Line,
			Detail: detail,
		})
	}

	var checkTypeExpr func(expr ast.Expr, inTypeParamConstraint bool)
	checkTypeExpr = func(expr ast.Expr, inTypeParamConstraint bool) {
		if expr == nil {
			return
		}
		switch t := expr.(type) {
		case *ast.Ident:
			if t.Name == "any" && !inTypeParamConstraint {
				record(t.Pos(), "type 'any' is forbidden in internal packages")
			}
		case *ast.InterfaceType:
			if t.Methods == nil || len(t.Methods.List) == 0 {
				record(t.Pos(), "empty interface{} is forbidden in internal packages")
			} else {
				for _, m := range t.Methods.List {
					checkTypeExpr(m.Type, false)
				}
			}
		case *ast.StarExpr:
			checkTypeExpr(t.X, false)
		case *ast.ArrayType:
			checkTypeExpr(t.Elt, false)
		case *ast.MapType:
			checkTypeExpr(t.Key, false)
			checkTypeExpr(t.Value, false)
		case *ast.ChanType:
			checkTypeExpr(t.Value, false)
		case *ast.Ellipsis:
			checkTypeExpr(t.Elt, false)
		case *ast.ParenExpr:
			checkTypeExpr(t.X, inTypeParamConstraint)
		case *ast.StructType:
			if t.Fields != nil {
				for _, f := range t.Fields.List {
					checkTypeExpr(f.Type, false)
				}
			}
		case *ast.FuncType:
			if t.TypeParams != nil {
				for _, tp := range t.TypeParams.List {
					checkTypeExpr(tp.Type, true)
				}
			}
			if t.Params != nil {
				for _, p := range t.Params.List {
					checkTypeExpr(p.Type, false)
				}
			}
			if t.Results != nil {
				for _, r := range t.Results.List {
					checkTypeExpr(r.Type, false)
				}
			}
		case *ast.IndexExpr:
			checkTypeExpr(t.X, false)
			checkTypeExpr(t.Index, false)
		case *ast.IndexListExpr:
			checkTypeExpr(t.X, false)
			for _, idx := range t.Indices {
				checkTypeExpr(idx, false)
			}
		}
	}

	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.TypeSpec:
			if node.TypeParams != nil {
				for _, tp := range node.TypeParams.List {
					checkTypeExpr(tp.Type, true)
				}
			}
			checkTypeExpr(node.Type, false)
			return false
		case *ast.ValueSpec:
			checkTypeExpr(node.Type, false)
		case *ast.FuncDecl:
			if node.Recv != nil {
				for _, r := range node.Recv.List {
					checkTypeExpr(r.Type, false)
				}
			}
			checkTypeExpr(node.Type, false)
		case *ast.FuncLit:
			checkTypeExpr(node.Type, false)
		case *ast.CompositeLit:
			checkTypeExpr(node.Type, false)
		case *ast.TypeAssertExpr:
			checkTypeExpr(node.Type, false)
		case *ast.CallExpr:
			if id, ok := node.Fun.(*ast.Ident); ok {
				switch id.Name {
				case "any":
					record(id.Pos(), "any() conversion is forbidden in internal packages")
				case "make", "new":
					if len(node.Args) > 0 {
						checkTypeExpr(node.Args[0], false)
					}
				}
			}
		}
		return true
	})
	return out
}

// CompareBaseline checks actual violations against a parsed baseline.
// Returns new/grown violations and stale baseline entries.
func CompareBaseline(violations []Violation, baseline *Baseline) (extra []Violation, stale []string) {
	actual := make(map[string][]Violation)
	for _, v := range violations {
		actual[v.Key()] = append(actual[v.Key()], v)
	}
	for key, list := range actual {
		allowed := baseline.Counts[key]
		if len(list) > allowed {
			extra = append(extra, list[allowed:]...)
		}
	}
	for key, allowed := range baseline.Counts {
		if len(actual[key]) < allowed {
			stale = append(stale, fmt.Sprintf("%s (baseline=%d actual=%d)", key, allowed, len(actual[key])))
		}
	}
	sort.Strings(stale)
	return extra, stale
}
