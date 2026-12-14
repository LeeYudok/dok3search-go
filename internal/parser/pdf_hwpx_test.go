package parser

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"fmt"
	"strings"
	"testing"
)

func buildSyntheticPDF(flate bool) []byte {
	cmap := "beginbfchar\n<0001> <D3D0>\n<0002> <C1C4>\n<0003> <B9DD>\nendbfchar\n" // 폐쇄망
	content := "BT /F1 12 Tf 72 720 Td (Hello Airgap PDF) Tj 0 -16 Td <000100020003> Tj ET\n"

	encodeStream := func(s string) (string, []byte) {
		if !flate {
			return fmt.Sprintf("<< /Length %d >>", len(s)), []byte(s)
		}
		var zb bytes.Buffer
		zw := zlib.NewWriter(&zb)
		_, _ = zw.Write([]byte(s))
		_ = zw.Close()
		return fmt.Sprintf("<< /Filter /FlateDecode /Length %d >>", zb.Len()), zb.Bytes()
	}

	d1, s1 := encodeStream(content)
	d2, s2 := encodeStream(cmap)

	var out bytes.Buffer
	out.WriteString("%PDF-1.4\n")
	out.WriteString("1 0 obj\n<< /Type /Page /Contents 2 0 R >>\nendobj\n")
	fmt.Fprintf(&out, "2 0 obj\n%s\nstream\n", d1)
	out.Write(s1)
	out.WriteString("\nendstream\nendobj\n")
	fmt.Fprintf(&out, "3 0 obj\n%s\nstream\n", d2)
	out.Write(s2)
	out.WriteString("\nendstream\nendobj\n")
	out.WriteString("%%EOF\n")
	return out.Bytes()
}

func TestParsePDFUncompressedAndFlateToUnicode(t *testing.T) {
	for _, flate := range []bool{false, true} {
		raw := buildSyntheticPDF(flate)
		doc, err := ParsePDF("report.pdf", raw)
		if err != nil {
			t.Fatalf("ParsePDF(flate=%v): %v", flate, err)
		}
		if len(doc.Sections) != 1 || doc.Sections[0].SectionID != "page-1" {
			t.Fatalf("unexpected sections: %+v", doc.Sections)
		}
		if !strings.Contains(doc.NormalizedText, "Hello Airgap PDF") {
			t.Errorf("missing ASCII text in flate=%v: %q", flate, doc.NormalizedText)
		}
		if !strings.Contains(doc.NormalizedText, "폐쇄망") {
			t.Errorf("missing ToUnicode Korean text in flate=%v: %q", flate, doc.NormalizedText)
		}
	}
}

func TestParseHWPX(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("Contents/section0.xml")
	if err != nil {
		t.Fatalf("zip create: %v", err)
	}
	xmlData := `<?xml version="1.0" encoding="UTF-8"?>
<hs:sec xmlns:hs="http://www.hancom.co.kr/hwpml/2011/section" xmlns:hp="http://www.hancom.co.kr/hwpml/2011/paragraph">
  <hp:p><hp:run><hp:t>보안 운영 지침</hp:t></hp:run></hp:p>
  <hp:p><hp:run><hp:t>순수 Go 파서 테스트 본문입니다.</hp:t></hp:run></hp:p>
</hs:sec>`
	_, _ = w.Write([]byte(xmlData))
	_ = zw.Close()

	reg := NewRegistry()
	doc, err := reg.Parse("guide.hwpx", buf.Bytes())
	if err != nil {
		t.Fatalf("ParseHWPX: %v", err)
	}
	if doc.Title != "보안 운영 지침" || !strings.Contains(doc.NormalizedText, "순수 Go 파서") {
		t.Fatalf("unexpected HWPX output: %+v", doc)
	}
}
