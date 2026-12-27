package parser

import (
	"archive/zip"
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func TestParseMarkdown(t *testing.T) {
	src := "# Title\n\nIntro line.\n\n## Section A\nBody A.\n\n```go\n# not a heading\n```\n\n## Section A\nSecond body.\n"
	doc, err := ParseMarkdown("guide.md", []byte(src))
	if err != nil {
		t.Fatalf("ParseMarkdown: %v", err)
	}
	if doc.Title != "Title" {
		t.Errorf("Title = %q, want Title", doc.Title)
	}
	if len(doc.Sections) != 3 {
		t.Fatalf("got %d sections, want 3: %+v", len(doc.Sections), doc.Sections)
	}
	if doc.Sections[1].SectionID != "section-a" || doc.Sections[2].SectionID != "section-a-2" {
		t.Errorf("unexpected duplicate slugs: %s, %s", doc.Sections[1].SectionID, doc.Sections[2].SectionID)
	}
}

func TestParseMarkdownSkipsFrontmatterSummary(t *testing.T) {
	src := "---\ntitle: key_tables\ntags:\n  - keys\n---\n# `key_tables = {}`\n\nSee the main Key Tables docs!\n"
	doc, err := ParseMarkdown("key_tables.md", []byte(src))
	if err != nil {
		t.Fatalf("ParseMarkdown: %v", err)
	}
	if doc.Summary != "See the main Key Tables docs!" {
		t.Errorf("Summary = %q, want %q", doc.Summary, "See the main Key Tables docs!")
	}
}

func TestParseHTML(t *testing.T) {
	src := "<html><head><title>Doc Title</title><style>body{color:red}</style></head><body><h1>Intro</h1><p>Hello &amp; world</p><script>alert(1)</script></body></html>"
	doc, err := ParseHTML("page.html", []byte(src))
	if err != nil {
		t.Fatalf("ParseHTML: %v", err)
	}
	if doc.Title != "Doc Title" {
		t.Errorf("Title = %q, want Doc Title", doc.Title)
	}
	if strings.Contains(doc.NormalizedText, "alert(1)") || strings.Contains(doc.NormalizedText, "color:red") {
		t.Fatalf("script/style leaked into text: %q", doc.NormalizedText)
	}
	if !strings.Contains(doc.NormalizedText, "Hello & world") {
		t.Fatalf("HTML entity not unescaped: %q", doc.NormalizedText)
	}
}

func TestParseDOCX(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("word/document.xml")
	if err != nil {
		t.Fatalf("zip create: %v", err)
	}
	xmlDoc := `<?xml version="1.0" encoding="UTF-8"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>보안 정책</w:t></w:r></w:p>
    <w:p><w:r><w:t>폐쇄망 문서 검색 테스트</w:t></w:r></w:p>
  </w:body>
</w:document>`
	if _, err := w.Write([]byte(xmlDoc)); err != nil {
		t.Fatalf("zip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}

	doc, err := ParseDOCX("policy.docx", buf.Bytes())
	if err != nil {
		t.Fatalf("ParseDOCX: %v", err)
	}
	if doc.Title != "보안 정책" {
		t.Errorf("Title = %q, want 보안 정책", doc.Title)
	}
	if !strings.Contains(doc.NormalizedText, "폐쇄망 문서 검색 테스트") {
		t.Errorf("missing body text: %q", doc.NormalizedText)
	}
}

func TestParseCodeAndRegistry(t *testing.T) {
	reg := NewRegistry()
	goSrc := "package main\n\ntype SearchEngine struct{}\n\nfunc (s *SearchEngine) RunQuery() {}\n"
	doc, err := reg.Parse("engine.go", []byte(goSrc))
	if err != nil {
		t.Fatalf("Parse go: %v", err)
	}
	if !slices.Contains(doc.Symbols, "SearchEngine") || !slices.Contains(doc.Symbols, "RunQuery") {
		t.Errorf("missing Go symbols: %v", doc.Symbols)
	}

	if _, err := reg.Parse("bad.bin", []byte("abc")); !errors.Is(err, domain.ErrParse) {
		t.Errorf("expected ErrParse for unsupported ext, got %v", err)
	}
	if _, err := reg.Parse("empty.md", []byte("   \n")); !errors.Is(err, domain.ErrParse) {
		t.Errorf("expected ErrParse for empty md, got %v", err)
	}

	mdxDoc, err := reg.Parse("guide.mdx", []byte("import { Box } from './box'\n\nexport const title = \"Custom MDX\"\n\nActual MDX guide prose.\n"))
	if err != nil {
		t.Fatalf("Parse mdx: %v", err)
	}
	if mdxDoc.Title != "Custom MDX" {
		t.Errorf("mdx Title = %q, want Custom MDX", mdxDoc.Title)
	}
	if mdxDoc.Summary != "Actual MDX guide prose." {
		t.Errorf("mdx Summary = %q, want Actual MDX guide prose.", mdxDoc.Summary)
	}
	if LanguageForExtension("mdx") != "markdown" {
		t.Errorf("LanguageForExtension(mdx) = %q, want markdown", LanguageForExtension("mdx"))
	}
}

func TestParseMarkdownFrontmatterCommentAndLineNumbers(t *testing.T) {
	src := strings.Join([]string{
		"---",
		"title: Advanced Types",
		"layout: docs",
		"# prettier-ignore",
		"description: Advanced type manipulation.",
		"---",
		"",
		"Intro paragraph explaining mapped types.",
		"",
		"## Mapped types",
		"Details here.",
	}, "\n")
	doc, err := ParseMarkdown("advanced.md", []byte(src))
	if err != nil {
		t.Fatalf("ParseMarkdown: %v", err)
	}
	if doc.Title != "Advanced Types" {
		t.Fatalf("Title = %q, want Advanced Types", doc.Title)
	}
	if doc.Summary != "Intro paragraph explaining mapped types." {
		t.Fatalf("Summary = %q", doc.Summary)
	}
	if len(doc.Sections) != 2 {
		t.Fatalf("Sections = %+v, want 2", doc.Sections)
	}
	if doc.Sections[1].LineStart != 10 {
		t.Fatalf("Mapped types LineStart = %d, want 10", doc.Sections[1].LineStart)
	}
	if strings.Contains(doc.NormalizedText, "prettier-ignore") {
		t.Fatalf("frontmatter leaked into NormalizedText: %q", doc.NormalizedText)
	}
}

func TestParseHTMLStripsChromeAndFallsBack(t *testing.T) {
	src := `<html><head><title>14.1. Using EXPLAIN</title></head><body>
<div class="navheader"><div>Prev</div><div>Next</div></div>
<div id="banner">Join us on December 16th for a Live AMA session!</div>
<nav id="sidebar-wrapper"><div class="inner">FFmpeg Menu Link</div></nav>
<main><h1>14.1. Using EXPLAIN</h1><p>PostgreSQL devises a query plan for each query.</p></main>
<footer>Copyright footer</footer>
</body></html>`
	doc, err := ParseHTML("using-explain.html", []byte(src))
	if err != nil {
		t.Fatalf("ParseHTML: %v", err)
	}
	for _, noise := range []string{"Prev", "Live AMA", "Menu Link", "Copyright footer"} {
		if strings.Contains(doc.NormalizedText, noise) {
			t.Fatalf("chrome noise %q leaked into NormalizedText: %q", noise, doc.NormalizedText)
		}
	}
	if doc.Summary != "PostgreSQL devises a query plan for each query." {
		t.Fatalf("Summary = %q", doc.Summary)
	}

	minimal := `<html><body><header>Only Header Text</header></body></html>`
	fallbackDoc, err := ParseHTML("minimal.html", []byte(minimal))
	if err != nil {
		t.Fatalf("minimal ParseHTML fallback failed: %v", err)
	}
	if !strings.Contains(fallbackDoc.NormalizedText, "Only Header Text") {
		t.Fatalf("fallback text = %q", fallbackDoc.NormalizedText)
	}
}
