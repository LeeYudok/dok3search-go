package parser

import (
	"path/filepath"
	"strings"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// DefaultDocumentExtensions lists file extensions supported by the local directory scanner.
var DefaultDocumentExtensions = map[string]bool{
	"md": true, "mdx": true, "markdown": true, "mdown": true, "mkd": true,
	"html": true, "htm": true,
	"pdf": true, "docx": true, "hwpx": true,
	"rs": true, "java": true, "go": true, "sql": true, "jsp": true,
	"ts": true, "tsx": true, "mts": true, "cts": true,
	"js": true, "jsx": true, "mjs": true, "cjs": true,
	"py": true, "txt": true, "log": true,
}

// PlainTextExtensions are parsed as plain text (the list matches
// dok3search-rs PlainTextParser). txt and log are also in
// DefaultDocumentExtensions and scanned by default; the others (json, yaml,
// yml, toml, xml, csv) are scanned only when a local directory source opts in
// through extra_extensions.
var PlainTextExtensions = map[string]bool{
	"txt": true, "log": true, "json": true, "yaml": true, "yml": true, "toml": true, "xml": true, "csv": true,
}

// Registry dispatches file parsing based on normalized extension.
type Registry struct {
	ocr         OCREngine
	ocrMaxPages int
}

// NewRegistry returns the default parser registry, without OCR.
func NewRegistry() *Registry {
	return &Registry{}
}

// NewRegistryWithOCR returns a registry that sends image-only PDF pages (at
// most ocrMaxPages per document; 0 means DefaultOCRMaxPages) and standalone
// PNG/JPEG files to engine for text recognition.
func NewRegistryWithOCR(engine OCREngine, ocrMaxPages int) *Registry {
	return &Registry{ocr: engine, ocrMaxPages: ocrMaxPages}
}

// OCREnabled reports whether the registry recognizes text in images.
func (r *Registry) OCREnabled() bool {
	return r.ocr != nil
}

// SupportsExtension reports whether ext (with or without leading dot) is supported.
func (r *Registry) SupportsExtension(ext string) bool {
	clean := strings.ToLower(strings.TrimPrefix(ext, "."))
	if r.ocr != nil && ocrImageExtensions[clean] {
		return true
	}
	return DefaultDocumentExtensions[clean]
}

// CanParse reports whether a parser exists for ext, including opt-in
// extensions outside DefaultDocumentExtensions.
func (r *Registry) CanParse(ext string) bool {
	clean := strings.ToLower(strings.TrimPrefix(ext, "."))
	return DefaultDocumentExtensions[clean] || PlainTextExtensions[clean]
}

// Parse parses raw bytes according to filename's extension.
func (r *Registry) Parse(filename string, raw []byte) (domain.ParsedDocument, error) {
	doc, err := r.parseByExtension(filename, raw)
	if err != nil {
		return doc, err
	}
	detachLightFields(&doc)
	return doc, nil
}

// detachLightFields copies the short fields that outlive indexing (title,
// summary, symbols) out of the parsed text. Parsers slice them from the full
// normalized text, and a retained substring would keep that whole text alive
// in the document catalog and index metadata long after the body is spilled
// to disk.
func detachLightFields(doc *domain.ParsedDocument) {
	doc.Title = strings.Clone(doc.Title)
	doc.Summary = strings.Clone(doc.Summary)
	for i, s := range doc.Symbols {
		doc.Symbols[i] = strings.Clone(s)
	}
}

func (r *Registry) parseByExtension(filename string, raw []byte) (domain.ParsedDocument, error) {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(filename), "."))
	switch ext {
	case "md", "mdx", "markdown", "mdown", "mkd":
		return ParseMarkdown(filename, raw)
	case "html", "htm":
		return ParseHTML(filename, raw)
	case "pdf":
		return parsePDF(filename, raw, r.ocr, r.ocrMaxPages)
	case "png", "jpg", "jpeg":
		return ParseImage(filename, raw, r.ocr)
	case "docx":
		return ParseDOCX(filename, raw)
	case "hwpx":
		return ParseHWPX(filename, raw)
	case "rs", "java", "go", "sql", "jsp", "ts", "tsx", "mts", "cts", "js", "jsx", "mjs", "cjs", "py":
		return ParseCode(filename, raw)
	case "txt", "log", "json", "yaml", "yml", "toml", "xml", "csv":
		return ParsePlainText(filename, raw)
	default:
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, "unsupported file extension: "+ext)
	}
}

// LanguageForExtension maps a file extension to a canonical language label.
func LanguageForExtension(ext string) string {
	switch strings.ToLower(strings.TrimPrefix(ext, ".")) {
	case "md", "mdx", "markdown", "mdown", "mkd":
		return "markdown"
	case "html", "htm":
		return "html"
	case "pdf":
		return "pdf"
	case "docx":
		return "docx"
	case "hwpx":
		return "hwpx"
	case "png", "jpg", "jpeg":
		return "image"
	case "rs":
		return "rust"
	case "go":
		return "go"
	case "java":
		return "java"
	case "jsp":
		return "jsp"
	case "ts", "tsx", "mts", "cts":
		return "typescript"
	case "js", "jsx", "mjs", "cjs":
		return "javascript"
	case "py":
		return "python"
	case "sql":
		return "sql"
	default:
		return "text"
	}
}
