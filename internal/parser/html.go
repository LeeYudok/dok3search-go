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

	skipTag := ""
	inTitle := false
	inHeading := false
	var tagBuf strings.Builder

	n := len(src)
	i := 0
	for i < n {
		if src[i] == '<' {
			closeIdx := strings.IndexByte(src[i:], '>')
			if closeIdx < 0 {
				break
			}
			rawTag := strings.TrimSpace(src[i+1 : i+closeIdx])
			i += closeIdx + 1
			if strings.HasPrefix(rawTag, "!--") {
				continue
			}
			closing := strings.HasPrefix(rawTag, "/")
			if closing {
				rawTag = strings.TrimSpace(rawTag[1:])
			}
			tagName, _, _ := strings.Cut(rawTag, " ")
			tagName, _, _ = strings.Cut(tagName, "\t")
			tagName, _, _ = strings.Cut(tagName, "\n")
			tagName = strings.ToLower(strings.TrimRight(tagName, "/"))

			if skipTag != "" {
				if closing && tagName == skipTag {
					skipTag = ""
				}
				continue
			}
			if !closing && (tagName == "script" || tagName == "style" || tagName == "noscript") {
				skipTag = tagName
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
		if skipTag != "" {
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
