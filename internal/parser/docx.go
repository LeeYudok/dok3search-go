package parser

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"strings"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

const maxDocxXMLBytes = 32 << 20 // 32 MiB uncompressed guard against zip bombs.

// ParseDOCX extracts paragraphs and heading sections from word/document.xml inside a .docx archive.
func ParseDOCX(filename string, raw []byte) (domain.ParsedDocument, error) {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return domain.ParsedDocument{}, domain.WrapError(domain.ErrKindParse, "invalid docx zip archive", err)
	}
	var docFile *zip.File
	for _, f := range zr.File {
		if f.Name == "word/document.xml" {
			docFile = f
			break
		}
	}
	if docFile == nil {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, "docx missing word/document.xml")
	}

	rc, err := docFile.Open()
	if err != nil {
		return domain.ParsedDocument{}, domain.WrapError(domain.ErrKindParse, "open word/document.xml", err)
	}
	defer rc.Close()

	limited := io.LimitReader(rc, maxDocxXMLBytes+1)
	xmlBytes, err := io.ReadAll(limited)
	if err != nil {
		return domain.ParsedDocument{}, domain.WrapError(domain.ErrKindParse, "read word/document.xml", err)
	}
	if int64(len(xmlBytes)) > maxDocxXMLBytes {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, "docx word/document.xml exceeds size limit")
	}

	dec := xml.NewDecoder(bytes.NewReader(xmlBytes))
	var paragraphs []string
	var sections []domain.DocumentSection
	usedSlugs := make(map[string]int)

	title := ""
	curHeading := ""
	var curBody []string
	var curPara strings.Builder
	isHeadingPara := false
	inText := false

	flushSection := func() {
		body := strings.TrimSpace(strings.Join(curBody, "\n"))
		if curHeading == "" && body == "" {
			curBody = nil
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
		curBody = nil
	}

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return domain.ParsedDocument{}, domain.WrapError(domain.ErrKindParse, "parse docx xml", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "p":
				curPara.Reset()
				isHeadingPara = false
			case "pStyle":
				for _, attr := range t.Attr {
					if attr.Name.Local == "val" && strings.HasPrefix(strings.ToLower(attr.Value), "heading") {
						isHeadingPara = true
					}
				}
			case "t":
				inText = true
			case "tab":
				curPara.WriteByte('\t')
			case "br":
				curPara.WriteByte('\n')
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "p":
				text := strings.TrimSpace(curPara.String())
				if text != "" {
					paragraphs = append(paragraphs, text)
					if isHeadingPara {
						flushSection()
						if title == "" {
							title = text
						}
						curHeading = text
					} else {
						curBody = append(curBody, text)
					}
				}
			}
		case xml.CharData:
			if inText {
				curPara.Write(t)
			}
		}
	}
	flushSection()

	norm := strings.TrimSpace(strings.Join(paragraphs, "\n"))
	if norm == "" {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, "docx document has no text content")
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
