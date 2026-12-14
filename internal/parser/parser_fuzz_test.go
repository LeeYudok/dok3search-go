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
