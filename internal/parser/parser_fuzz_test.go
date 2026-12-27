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

// FuzzParsePDFOCR drives the page-image extraction and decoding paths used
// for OCR with mutated image dictionaries and sample streams.
func FuzzParsePDFOCR(f *testing.F) {
	gray := make([]byte, 200*200)
	f.Add(buildScannedPDF("<< /Subtype /Image /Width 200 /Height 200 /ColorSpace /DeviceGray /BitsPerComponent 8 /Filter /FlateDecode >>", zlibBytes(gray), false))
	predicted := make([]byte, 0, 201*200)
	for y := 0; y < 200; y++ {
		predicted = append(predicted, byte(y%5))
		predicted = append(predicted, gray[:200]...)
	}
	f.Add(buildScannedPDF("<< /Subtype /Image /Width 200 /Height 200 /ColorSpace /DeviceGray /BitsPerComponent 8 /Filter /FlateDecode /DecodeParms << /Predictor 15 >> >>", zlibBytes(predicted), true))
	f.Add(buildScannedPDF("<< /Subtype /Image /Width 200 /Height 200 /ImageMask true /Filter /FlateDecode >>", zlibBytes(make([]byte, 25*200)), false))
	f.Add(buildScannedPDF("<< /Subtype /Image /Width 200 /Height 200 /ColorSpace [/ICCBased 31 0 R] /BitsPerComponent 8 /Filter /FlateDecode >>", zlibBytes(make([]byte, 200*200*3)), false))
	f.Add(buildScannedPDF("<< /Subtype /Image /Width 200 /Height 200 /ColorSpace /DeviceCMYK /BitsPerComponent 8 /Filter [/FlateDecode /DCTDecode] >>", zlibBytes([]byte{0xFF, 0xD8, 0xFF}), false))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = parsePDF("fuzz.pdf", data, staticOCR("x"), 4)
	})
}

// staticOCR answers every image with the same text and keeps nothing.
type staticOCR string

func (s staticOCR) Recognize(OCRImage) (string, error) { return string(s), nil }
