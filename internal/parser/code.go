package parser

import (
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

var (
	reGoSymbol   = regexp.MustCompile(`^\s*(?:func\s+(?:\([^)]*\)\s+)?|type\s+)([A-Za-z_][A-Za-z0-9_]*)`)
	reRustSymbol = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?(?:unsafe\s+)?(?:fn|struct|enum|trait|mod|type|const)\s+([A-Za-z_][A-Za-z0-9_]*)`)
	reJavaSymbol = regexp.MustCompile(`^\s*(?:public|protected|private|static|final|abstract|\s)*(?:class|interface|enum|record)\s+([A-Za-z_][A-Za-z0-9_]*)`)
	reJSTSSymbol = regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:async\s+)?(?:function|class|interface|type|enum|const|let)\s+([A-Za-z_$][A-Za-z0-9_$]*)`)
	rePySymbol   = regexp.MustCompile(`^\s*(?:async\s+)?(?:def|class)\s+([A-Za-z_][A-Za-z0-9_]*)`)
	reSQLSymbol  = regexp.MustCompile(`(?i)^\s*create\s+(?:or\s+replace\s+)?(?:table|view|function|procedure|index)\s+(?:if\s+not\s+exists\s+)?([A-Za-z0-9_."]+)`)
)

// ParseCode extracts top-level code symbols and line-ranged sections without Tree-sitter CGO.
func ParseCode(filename string, raw []byte) (domain.ParsedDocument, error) {
	if !utf8.Valid(raw) {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, "source code input is not valid UTF-8")
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if strings.TrimSpace(text) == "" {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, "source code file is empty")
	}

	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(filename), "."))
	re := symbolRegexForExt(ext)
	lines := strings.Split(text, "\n")

	type symHit struct {
		name string
		line int
	}
	var hits []symHit
	var symbols []string
	seenSym := make(map[string]bool)

	if re != nil {
		for i, line := range lines {
			m := re.FindStringSubmatch(line)
			if len(m) >= 2 && m[1] != "" {
				name := strings.Trim(m[1], `"`)
				hits = append(hits, symHit{name: name, line: i + 1})
				if !seenSym[name] {
					seenSym[name] = true
					symbols = append(symbols, name)
				}
			}
		}
	}

	usedSlugs := make(map[string]int)
	var sections []domain.DocumentSection
	if len(hits) == 0 {
		sections = []domain.DocumentSection{
			{
				SectionID: "source",
				Heading:   filepath.Base(filename),
				Anchor:    "source",
				Order:     0,
				LineStart: 1,
				LineEnd:   len(lines),
				Body:      strings.TrimSpace(text),
			},
		}
	} else {
		for idx, h := range hits {
			startLine := h.line
			endLine := len(lines)
			if idx+1 < len(hits) {
				endLine = hits[idx+1].line - 1
			}
			if endLine < startLine {
				endLine = startLine
			}
			body := strings.TrimSpace(strings.Join(lines[startLine-1:endLine], "\n"))
			slug := uniqueSlug(h.name, usedSlugs)
			sections = append(sections, domain.DocumentSection{
				SectionID: slug,
				Heading:   h.name,
				Anchor:    slug,
				Order:     idx,
				LineStart: startLine,
				LineEnd:   endLine,
				Body:      body,
			})
		}
	}

	title := filepath.Base(filename)
	return domain.ParsedDocument{
		Title:          title,
		Summary:        extractSummary(text, title),
		Sections:       sections,
		NormalizedText: strings.TrimSpace(text),
		Symbols:        symbols,
		ParseWarnings:  []string{},
	}, nil
}

func symbolRegexForExt(ext string) *regexp.Regexp {
	switch ext {
	case "go":
		return reGoSymbol
	case "rs":
		return reRustSymbol
	case "java", "jsp":
		return reJavaSymbol
	case "ts", "tsx", "mts", "cts", "js", "jsx", "mjs", "cjs":
		return reJSTSSymbol
	case "py":
		return rePySymbol
	case "sql":
		return reSQLSymbol
	default:
		return nil
	}
}
