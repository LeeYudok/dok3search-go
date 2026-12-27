package parser

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// ParseMarkdown extracts title, summary, ATX sections with line ranges, and normalized text.
func ParseMarkdown(filename string, raw []byte) (domain.ParsedDocument, error) {
	if !utf8.Valid(raw) {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, "markdown input is not valid UTF-8")
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if strings.TrimSpace(text) == "" {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, "markdown document is empty")
	}

	fmTitle, fmDesc, body, bodyStartLine := parseFrontmatter(text)
	lines := strings.Split(body, "\n")
	var sections []domain.DocumentSection
	usedSlugs := make(map[string]int)

	title := ""
	mdxTitle := ""
	mdxDesc := ""
	inFence := false
	fenceChar := byte(0)
	inComment := false

	curHeading := ""
	curStart := bodyStartLine
	var curLines []string

	flush := func(endLine int) {
		secBody := strings.TrimSpace(strings.Join(curLines, "\n"))
		if curHeading == "" && secBody == "" {
			return
		}
		heading := curHeading
		if heading == "" {
			heading = "Preamble"
		}
		slug := uniqueSlug(heading, usedSlugs)
		sections = append(sections, domain.DocumentSection{
			SectionID: slug,
			Heading:   heading,
			Anchor:    slug,
			Order:     len(sections),
			LineStart: curStart,
			LineEnd:   max(endLine, curStart),
			Body:      secBody,
		})
	}

	for idx, line := range lines {
		lineNo := bodyStartLine + idx
		trimmed := strings.TrimSpace(line)

		if !inFence {
			if inComment {
				curLines = append(curLines, line)
				if strings.Contains(trimmed, "-->") {
					inComment = false
				}
				continue
			}
			if strings.HasPrefix(trimmed, "<!--") {
				curLines = append(curLines, line)
				if !strings.Contains(trimmed, "-->") {
					inComment = true
				}
				continue
			}
		}

		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			ch := trimmed[0]
			if !inFence {
				inFence = true
				fenceChar = ch
			} else if ch == fenceChar {
				inFence = false
				fenceChar = 0
			}
			curLines = append(curLines, line)
			continue
		}
		if !inFence {
			if mdxTitle == "" {
				if v, ok := extractMDXExportString(trimmed, "title"); ok {
					mdxTitle = v
				}
			}
			if mdxDesc == "" {
				if v, ok := extractMDXExportString(trimmed, "description"); ok {
					mdxDesc = v
				}
			}
			if level, heading, ok := parseATXHeading(line); ok {
				if curHeading != "" || len(curLines) > 0 {
					flush(lineNo - 1)
				}
				if level == 1 && title == "" {
					title = heading
				}
				curHeading = heading
				curStart = lineNo
				curLines = nil
				continue
			}
		}
		curLines = append(curLines, line)
	}
	flush(bodyStartLine + len(lines) - 1)

	if title == "" {
		title = fmTitle
	}
	if title == "" {
		title = mdxTitle
	}
	if title == "" {
		title = fallbackTitle(filename)
	}

	norm := strings.TrimSpace(body)
	if norm == "" {
		norm = strings.TrimSpace(text)
	}
	fallbackDesc := fmDesc
	if fallbackDesc == "" {
		fallbackDesc = mdxDesc
	}
	summary := extractSummaryWithFallback(body, title, fallbackDesc)
	if sections == nil {
		sections = []domain.DocumentSection{}
	}
	return domain.ParsedDocument{
		Title:          title,
		Summary:        summary,
		Sections:       sections,
		NormalizedText: norm,
		ParseWarnings:  []string{},
	}, nil
}

func parseATXHeading(line string) (int, string, bool) {
	trimmed := strings.TrimLeft(line, " \t")
	if !strings.HasPrefix(trimmed, "#") {
		return 0, "", false
	}
	level := 0
	for level < len(trimmed) && trimmed[level] == '#' {
		level++
	}
	if level < 1 || level > 6 {
		return 0, "", false
	}
	if level < len(trimmed) && trimmed[level] != ' ' && trimmed[level] != '\t' {
		return 0, "", false
	}
	heading := strings.TrimSpace(trimmed[level:])
	heading = strings.TrimRight(heading, "# \t")
	if heading == "" {
		return 0, "", false
	}
	return level, heading, true
}

func uniqueSlug(heading string, used map[string]int) string {
	base := slugify(heading)
	if base == "" {
		base = "section"
	}
	count := used[base]
	used[base] = count + 1
	if count == 0 {
		return base
	}
	return fmt.Sprintf("%s-%d", base, count+1)
}

func slugify(s string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(r)
			prevDash = false
		} else if (r == '-' || r == '_' || unicode.IsSpace(r)) && !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}

func fallbackTitle(filename string) string {
	base := filepath.Base(filename)
	ext := filepath.Ext(base)
	name := strings.TrimSuffix(base, ext)
	if strings.TrimSpace(name) == "" {
		return "Untitled"
	}
	return name
}

func parseFrontmatter(text string) (title, description, body string, bodyStartLine int) {
	if !strings.HasPrefix(text, "---\n") {
		return "", "", text, 1
	}
	rest := text[len("---\n"):]
	lines := strings.Split(rest, "\n")
	endIdx := -1
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "---" || trimmed == "..." {
			endIdx = i
			break
		}
	}
	if endIdx < 0 {
		return "", "", text, 1
	}
	for _, line := range lines[:endIdx] {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		key, val, ok := strings.Cut(trimmed, ":")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		val = unquoteScalar(strings.TrimSpace(val))
		if val == "" || val == "|" || val == ">" {
			continue
		}
		switch key {
		case "title":
			if title == "" {
				title = val
			}
		case "description", "oneline", "subtitle":
			if description == "" {
				description = val
			}
		}
	}
	bodyLines := lines[endIdx+1:]
	// Opening "---" is line 1, closing "---" is line 2+endIdx, body starts next line.
	return title, description, strings.Join(bodyLines, "\n"), endIdx + 3
}

func unquoteScalar(s string) string {
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

func extractMDXExportString(trimmed, key string) (string, bool) {
	prefix := "export const " + key
	if !strings.HasPrefix(trimmed, prefix) {
		return "", false
	}
	rest := strings.TrimSpace(trimmed[len(prefix):])
	if !strings.HasPrefix(rest, "=") {
		return "", false
	}
	val := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest[1:]), ";"))
	val = unquoteScalar(val)
	if val == "" {
		return "", false
	}
	return val, true
}

func isMDXStatement(trimmed string) bool {
	return strings.HasPrefix(trimmed, "import ") ||
		strings.HasPrefix(trimmed, "export const ") ||
		strings.HasPrefix(trimmed, "export default ") ||
		strings.HasPrefix(trimmed, "export function ") ||
		strings.HasPrefix(trimmed, "export {")
}

func isNavNoiseLine(trimmed string) bool {
	switch strings.ToLower(trimmed) {
	case "prev", "next", "up", "home", "table of contents", "contents":
		return true
	default:
		return false
	}
}

func stripFrontmatter(text string) string {
	_, _, body, _ := parseFrontmatter(text)
	return body
}

func extractSummary(text, title string) string {
	_, fmDesc, body, _ := parseFrontmatter(text)
	return extractSummaryWithFallback(body, title, fmDesc)
}

func extractSummaryWithFallback(body, title, fallbackDesc string) string {
	inComment := false
	inFence := false
	fenceChar := byte(0)

	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if !inFence {
			if inComment {
				if strings.Contains(trimmed, "-->") {
					inComment = false
				}
				continue
			}
			if strings.HasPrefix(trimmed, "<!--") {
				if !strings.Contains(trimmed, "-->") {
					inComment = true
				}
				continue
			}
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			ch := trimmed[0]
			if !inFence {
				inFence = true
				fenceChar = ch
			} else if ch == fenceChar {
				inFence = false
				fenceChar = 0
			}
			continue
		}
		if inFence || trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "---") {
			continue
		}
		if isMDXStatement(trimmed) || isNavNoiseLine(trimmed) || trimmed == title {
			continue
		}
		runes := []rune(trimmed)
		if len(runes) > 200 {
			return string(runes[:200]) + "..."
		}
		return trimmed
	}
	if fallbackDesc != "" {
		return fallbackDesc
	}
	return title
}
