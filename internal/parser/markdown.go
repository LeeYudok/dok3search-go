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

	lines := strings.Split(text, "\n")
	var sections []domain.DocumentSection
	usedSlugs := make(map[string]int)

	title := ""
	inFence := false
	fenceChar := byte(0)

	curHeading := ""
	curStart := 1
	var curLines []string

	flush := func(endLine int) {
		body := strings.TrimSpace(strings.Join(curLines, "\n"))
		if curHeading == "" && body == "" {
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
			Body:      body,
		})
	}

	for idx, line := range lines {
		lineNo := idx + 1
		trimmed := strings.TrimSpace(line)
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
	flush(len(lines))

	if title == "" {
		title = fallbackTitle(filename)
	}
	summary := extractSummary(text, title)
	if sections == nil {
		sections = []domain.DocumentSection{}
	}
	return domain.ParsedDocument{
		Title:          title,
		Summary:        summary,
		Sections:       sections,
		NormalizedText: strings.TrimSpace(text),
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

func stripFrontmatter(text string) string {
	if !strings.HasPrefix(text, "---\n") {
		return text
	}
	rest := text[len("---\n"):]
	idx := strings.Index(rest, "\n---")
	if idx < 0 {
		return text
	}
	after := rest[idx+len("\n---"):]
	if nl := strings.IndexByte(after, '\n'); nl >= 0 {
		return after[nl+1:]
	}
	return ""
}

func extractSummary(text, title string) string {
	for _, line := range strings.Split(stripFrontmatter(text), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "---") {
			continue
		}
		if trimmed == title {
			continue
		}
		runes := []rune(trimmed)
		if len(runes) > 200 {
			return string(runes[:200]) + "..."
		}
		return trimmed
	}
	return title
}
