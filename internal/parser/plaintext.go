package parser

import (
	"strings"
	"unicode/utf8"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// ParsePlainText parses UTF-8 .txt and .log documents into a single section.
func ParsePlainText(filename string, raw []byte) (domain.ParsedDocument, error) {
	if !utf8.Valid(raw) {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, "plain text input is not valid UTF-8")
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, "plain text document is empty")
	}
	lineCount := strings.Count(text, "\n") + 1
	title := fallbackTitle(filename)
	return domain.ParsedDocument{
		Title:   title,
		Summary: extractSummary(trimmed, title),
		Sections: []domain.DocumentSection{
			{
				SectionID: "body",
				Heading:   title,
				Anchor:    "body",
				Order:     0,
				LineStart: 1,
				LineEnd:   lineCount,
				Body:      trimmed,
			},
		},
		NormalizedText: trimmed,
		ParseWarnings:  []string{},
	}, nil
}
