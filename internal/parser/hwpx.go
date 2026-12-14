package parser

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

const maxHWPXSectionBytes = 32 << 20

// ParseHWPX extracts paragraphs and sections from Korean HWPX (KS X 6101) ZIP/XML archives.
func ParseHWPX(filename string, raw []byte) (domain.ParsedDocument, error) {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return domain.ParsedDocument{}, domain.WrapError(domain.ErrKindParse, "invalid hwpx zip archive", err)
	}
	var sectionFiles []*zip.File
	for _, f := range zr.File {
		lower := strings.ToLower(f.Name)
		if strings.HasPrefix(lower, "contents/section") && strings.HasSuffix(lower, ".xml") {
			sectionFiles = append(sectionFiles, f)
		}
	}
	if len(sectionFiles) == 0 {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, "hwpx missing Contents/section*.xml")
	}
	sort.Slice(sectionFiles, func(i, j int) bool {
		return sectionFiles[i].Name < sectionFiles[j].Name
	})

	var sections []domain.DocumentSection
	var allParas []string
	title := ""

	for idx, sf := range sectionFiles {
		paras, err := extractHWPXSectionParagraphs(sf)
		if err != nil {
			return domain.ParsedDocument{}, err
		}
		if len(paras) == 0 {
			continue
		}
		if title == "" {
			title = paras[0]
		}
		allParas = append(allParas, paras...)
		secID := fmt.Sprintf("section-%d", idx+1)
		heading := fmt.Sprintf("Section %d", idx+1)
		if len(paras[0]) <= 80 {
			heading = paras[0]
		}
		sections = append(sections, domain.DocumentSection{
			SectionID: secID,
			Heading:   heading,
			Anchor:    secID,
			Order:     len(sections),
			LineStart: 1,
			LineEnd:   len(paras),
			Body:      strings.Join(paras, "\n"),
		})
	}

	norm := strings.TrimSpace(strings.Join(allParas, "\n"))
	if norm == "" {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, "hwpx document has no text content")
	}
	if title == "" {
		title = fallbackTitle(filename)
	}
	return domain.ParsedDocument{
		Title:          title,
		Summary:        extractSummary(norm, title),
		Sections:       sections,
		NormalizedText: norm,
		ParseWarnings:  []string{},
	}, nil
}

func extractHWPXSectionParagraphs(f *zip.File) ([]string, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindParse, "open hwpx section", err)
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxHWPXSectionBytes+1))
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindParse, "read hwpx section", err)
	}
	if int64(len(data)) > maxHWPXSectionBytes {
		return nil, domain.NewError(domain.ErrKindParse, "hwpx section xml exceeds size limit")
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	var paras []string
	var cur strings.Builder
	inText := false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, domain.WrapError(domain.ErrKindParse, "parse hwpx xml", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "p":
				cur.Reset()
			case "t":
				inText = true
			case "tab":
				cur.WriteByte('\t')
			case "lineBreak":
				cur.WriteByte('\n')
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "p":
				if s := strings.TrimSpace(cur.String()); s != "" {
					paras = append(paras, s)
				}
			}
		case xml.CharData:
			if inText {
				cur.Write(t)
			}
		}
	}
	return paras, nil
}
