package parser

import "testing"

func FuzzParseMarkdown(f *testing.F) {
	f.Add([]byte("# Hello\n\nWorld\n"))
	f.Add([]byte("```\n# fence\n```"))
	f.Add([]byte{0xff, 0xfe, 0xfd})
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = ParseMarkdown("fuzz.md", data)
	})
}

func FuzzParseHTML(f *testing.F) {
	f.Add([]byte("<html><title>T</title><body><h1>H</h1><p>P</p></body></html>"))
	f.Add([]byte("<script>unclosed"))
	f.Add([]byte("<<<>>>"))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = ParseHTML("fuzz.html", data)
	})
}

func FuzzParsePDF(f *testing.F) {
	f.Add(buildSyntheticPDF(false))
	f.Add(buildSyntheticPDF(true))
	f.Add([]byte("%PDF-1.4\n1 0 obj\n<<>>\nstream\nBT (x) Tj ET\nendstream\nendobj\n"))
	f.Add([]byte("not a pdf"))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = ParsePDF("fuzz.pdf", data)
	})
}

func FuzzParseHWPX(f *testing.F) {
	f.Add([]byte("PK\x03\x04corrupt"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = ParseHWPX("fuzz.hwpx", data)
	})
}
