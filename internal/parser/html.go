package parser

import (
	"html"
	"strings"
	"unicode/utf8"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// ParseHTML extracts title, headings, and visible text from HTML without external dependencies.
func ParseHTML(filename string, raw []byte) (domain.ParsedDocument, error) {
	if !utf8.Valid(raw) {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, "html input is not valid UTF-8")
	}
	src := string(raw)
	if strings.TrimSpace(src) == "" {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, "html document is empty")
	}
	doc, err := parseHTMLWithOptions(filename, src, true)
	if err == nil {
		return doc, nil
	}
	// Fallback when a minimal page places all visible text inside <header>/<aside>/<nav>.
	return parseHTMLWithOptions(filename, src, false)
}

func parseHTMLWithOptions(filename, src string, stripChrome bool) (domain.ParsedDocument, error) {
	var title string
	var sections []domain.DocumentSection
	usedSlugs := make(map[string]int)
	var curHeading string
	var curBody strings.Builder
	var fullText strings.Builder

	flush := func() {
		body := collapseSpaces(curBody.String())
		if curHeading == "" && body == "" {
			curBody.Reset()
			return
		}
		h := curHeading
		if h == "" {
			h = "Body"
		}
		slug := uniqueSlug(h, usedSlugs)
		sections = append(sections, domain.DocumentSection{
			SectionID: slug,
			Heading:   h,
			Anchor:    slug,
			Order:     len(sections),
			LineStart: 1,
			LineEnd:   1,
			Body:      body,
		})
		curBody.Reset()
	}

	var skipStack []string
	inTitle := false
	inHeading := false
	var tagBuf strings.Builder

	n := len(src)
	i := 0
	for i < n {
		if src[i] == '<' {
			if strings.HasPrefix(src[i:], "<!--") {
				end := strings.Index(src[i+4:], "-->")
				if end < 0 {
					break
				}
				i += 4 + end + 3
				continue
			}
			closeIdx := strings.IndexByte(src[i:], '>')
			if closeIdx < 0 {
				break
			}
			rawInner := strings.TrimSpace(src[i+1 : i+closeIdx])
			i += closeIdx + 1
			if rawInner == "" || strings.HasPrefix(rawInner, "!") || strings.HasPrefix(rawInner, "?") {
				continue
			}
			closing := strings.HasPrefix(rawInner, "/")
			if closing {
				rawInner = strings.TrimSpace(rawInner[1:])
			}
			selfClosing := strings.HasSuffix(rawInner, "/")
			if selfClosing {
				rawInner = strings.TrimSpace(rawInner[:len(rawInner)-1])
			}
			tagName, attrs := splitHTMLTagAndAttrs(rawInner)
			if tagName == "" {
				continue
			}
			isVoid := selfClosing || isHTMLVoidTag(tagName)

			if len(skipStack) > 0 {
				if isVoid {
					continue
				}
				top := skipStack[len(skipStack)-1]
				if closing {
					if idx := lastIndexString(skipStack, tagName); idx >= 0 {
						skipStack = skipStack[:idx]
					}
				} else if tagName == top {
					skipStack = append(skipStack, tagName)
				}
				continue
			}

			if !closing && !isVoid && shouldSkipHTMLTag(tagName, attrs, stripChrome) {
				skipStack = append(skipStack, tagName)
				continue
			}
			if tagName == "title" {
				if !closing {
					inTitle = true
					tagBuf.Reset()
				} else {
					inTitle = false
					if title == "" {
						title = collapseSpaces(html.UnescapeString(tagBuf.String()))
					}
					tagBuf.Reset()
				}
				continue
			}
			if isHTMLHeading(tagName) {
				if !closing {
					flush()
					inHeading = true
					tagBuf.Reset()
				} else if inHeading {
					inHeading = false
					h := collapseSpaces(html.UnescapeString(tagBuf.String()))
					if h != "" {
						if title == "" {
							title = h
						}
						curHeading = h
						fullText.WriteString(h)
						fullText.WriteByte('\n')
					}
					tagBuf.Reset()
				}
				continue
			}
			if isHTMLBlockTag(tagName) {
				curBody.WriteByte('\n')
				fullText.WriteByte('\n')
			}
			continue
		}

		nextTag := strings.IndexByte(src[i:], '<')
		var chunk string
		if nextTag < 0 {
			chunk = src[i:]
			i = n
		} else {
			chunk = src[i : i+nextTag]
			i += nextTag
		}
		if len(skipStack) > 0 {
			continue
		}
		if inTitle || inHeading {
			tagBuf.WriteString(chunk)
			continue
		}
		unesc := html.UnescapeString(chunk)
		curBody.WriteString(unesc)
		fullText.WriteString(unesc)
	}
	flush()

	norm := collapseSpaces(fullText.String())
	if norm == "" {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, "html document has no visible text")
	}
	if title == "" {
		title = fallbackTitle(filename)
	}
	if sections == nil {
		sections = []domain.DocumentSection{}
	}
	return domain.ParsedDocument{
		Title:          title,
		Summary:        extractSummary(norm, title),
		Sections:       sections,
		NormalizedText: norm,
		ParseWarnings:  []string{},
	}, nil
}

func splitHTMLTagAndAttrs(raw string) (string, string) {
	cut := strings.IndexAny(raw, " \t\r\n")
	if cut < 0 {
		return strings.ToLower(raw), ""
	}
	return strings.ToLower(raw[:cut]), raw[cut+1:]
}

func lastIndexString(items []string, target string) int {
	for i := len(items) - 1; i >= 0; i-- {
		if items[i] == target {
			return i
		}
	}
	return -1
}

func shouldSkipHTMLTag(tagName, attrs string, stripChrome bool) bool {
	switch tagName {
	case "script", "style", "noscript", "svg", "template":
		return true
	}
	if !stripChrome {
		return false
	}
	switch tagName {
	case "nav", "header", "footer", "aside":
		return true
	case "div", "section", "ul", "p", "table":
		return hasChromeAttr(attrs)
	default:
		return false
	}
}

func hasChromeAttr(attrs string) bool {
	if attrs == "" {
		return false
	}
	for _, attr := range []string{"id", "class"} {
		val := extractHTMLAttr(attrs, attr)
		if val == "" {
			continue
		}
		for _, tok := range strings.Fields(strings.ToLower(val)) {
			if isHTMLChromeToken(tok) {
				return true
			}
		}
	}
	return false
}

func isHTMLChromeToken(tok string) bool {
	switch tok {
	case "navheader", "navfooter", "navbar", "banner", "sidebar", "sidebar-wrapper",
		"menu", "toc", "table-of-contents", "breadcrumbs", "breadcrumb",
		"site-header", "site-footer", "page-nav", "doc-nav":
		return true
	default:
		return false
	}
}

func extractHTMLAttr(attrs, target string) string {
	lower := strings.ToLower(attrs)
	n := len(attrs)
	i := 0
	for i < n {
		for i < n && (attrs[i] == ' ' || attrs[i] == '\t' || attrs[i] == '\r' || attrs[i] == '\n') {
			i++
		}
		nameStart := i
		for i < n && attrs[i] != '=' && attrs[i] != ' ' && attrs[i] != '\t' && attrs[i] != '\r' && attrs[i] != '\n' {
			i++
		}
		name := lower[nameStart:i]
		for i < n && (attrs[i] == ' ' || attrs[i] == '\t' || attrs[i] == '\r' || attrs[i] == '\n') {
			i++
		}
		if i >= n || attrs[i] != '=' {
			continue
		}
		i++
		for i < n && (attrs[i] == ' ' || attrs[i] == '\t' || attrs[i] == '\r' || attrs[i] == '\n') {
			i++
		}
		if i >= n {
			break
		}
		var val string
		if attrs[i] == '"' || attrs[i] == '\'' {
			quote := attrs[i]
			i++
			valStart := i
			for i < n && attrs[i] != quote {
				i++
			}
			val = attrs[valStart:i]
			if i < n {
				i++
			}
		} else {
			valStart := i
			for i < n && attrs[i] != ' ' && attrs[i] != '\t' && attrs[i] != '\r' && attrs[i] != '\n' {
				i++
			}
			val = attrs[valStart:i]
		}
		if name == target {
			return val
		}
	}
	return ""
}

func isHTMLVoidTag(tag string) bool {
	switch tag {
	case "area", "base", "br", "col", "embed", "hr", "img", "input",
		"link", "meta", "param", "source", "track", "wbr":
		return true
	default:
		return false
	}
}

func isHTMLHeading(tag string) bool {
	return len(tag) == 2 && tag[0] == 'h' && tag[1] >= '1' && tag[1] <= '6'
}

func isHTMLBlockTag(tag string) bool {
	switch tag {
	case "p", "div", "br", "li", "tr", "td", "th", "section", "article", "pre", "blockquote":
		return true
	default:
		return false
	}
}

func collapseSpaces(s string) string {
	lines := strings.Split(s, "\n")
	var out []string
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) > 0 {
			out = append(out, strings.Join(fields, " "))
		}
	}
	return strings.Join(out, "\n")
}
