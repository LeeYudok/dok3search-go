package parser

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"sync"
	"testing"
)

// fakeOCR records every image it is asked to recognize.
type fakeOCR struct {
	mu     sync.Mutex
	images []OCRImage
	text   string
	err    error
}

func (f *fakeOCR) Recognize(img OCRImage) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.images = append(f.images, img)
	if f.err != nil {
		return "", f.err
	}
	return f.text, nil
}

func (f *fakeOCR) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.images)
}

func testJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 200
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zlibBytes(b []byte) []byte {
	var zb bytes.Buffer
	zw := zlib.NewWriter(&zb)
	_, _ = zw.Write(b)
	_ = zw.Close()
	return zb.Bytes()
}

// pdfBuilder writes numbered objects in the loose form ParsePDF reads.
type pdfBuilder struct{ buf bytes.Buffer }

func newPDFBuilder() *pdfBuilder {
	b := &pdfBuilder{}
	b.buf.WriteString("%PDF-1.4\n")
	return b
}

func (b *pdfBuilder) obj(id int, dict string) {
	fmt.Fprintf(&b.buf, "%d 0 obj\n%s\nendobj\n", id, dict)
}

func (b *pdfBuilder) stream(id int, dict string, data []byte) {
	fmt.Fprintf(&b.buf, "%d 0 obj\n%s\nstream\n", id, dict)
	b.buf.Write(data)
	b.buf.WriteString("\nendstream\nendobj\n")
}

func (b *pdfBuilder) bytes() []byte {
	b.buf.WriteString("%%EOF\n")
	return b.buf.Bytes()
}

const imagePageContent = "q 612 0 0 792 0 0 cm /Im0 Do Q\n"

// buildScannedPDF has a text page (object 10) and an image-only page
// (object 20) whose image XObject is object 30, described by imgDict.
func buildScannedPDF(imgDict string, imgData []byte, inheritResources bool) []byte {
	b := newPDFBuilder()
	if inheritResources {
		b.obj(2, "<< /Type /Pages /Kids [10 0 R 20 0 R] /Count 2 /Resources << /XObject << /Im0 30 0 R >> >> >>")
		b.obj(20, "<< /Type /Page /Parent 2 0 R /Contents 21 0 R >>")
	} else {
		b.obj(2, "<< /Type /Pages /Kids [10 0 R 20 0 R] /Count 2 >>")
		b.obj(20, "<< /Type /Page /Parent 2 0 R /Resources 22 0 R /Contents 21 0 R >>")
		b.obj(22, "<< /XObject << /Im0 30 0 R >> >>")
	}
	b.obj(10, "<< /Type /Page /Parent 2 0 R /Contents 11 0 R >>")
	text := "BT /F1 12 Tf 72 720 Td (Digital text page) Tj ET\n"
	b.stream(11, fmt.Sprintf("<< /Length %d >>", len(text)), []byte(text))
	b.stream(21, fmt.Sprintf("<< /Length %d >>", len(imagePageContent)), []byte(imagePageContent))
	b.stream(30, imgDict, imgData)
	return b.bytes()
}

func TestParsePDFOCRRecognizesScannedJPEGPage(t *testing.T) {
	jpg := testJPEG(t, 300, 400)
	dict := fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width 300 /Height 400 /ColorSpace /DeviceGray /BitsPerComponent 8 /Filter /DCTDecode /Length %d >>", len(jpg))
	for _, inherit := range []bool{false, true} {
		raw := buildScannedPDF(dict, jpg, inherit)
		eng := &fakeOCR{text: "  스캔 문서 본문\nScanned body  "}
		doc, err := parsePDF("scan.pdf", raw, eng, 0)
		if err != nil {
			t.Fatalf("inherit=%v: %v", inherit, err)
		}
		if eng.calls() != 1 {
			t.Fatalf("inherit=%v: OCR calls = %d, want 1 (only the image page)", inherit, eng.calls())
		}
		got := eng.images[0]
		if got.MIME != "image/jpeg" || !bytes.Equal(got.Data, jpg) {
			t.Fatalf("inherit=%v: OCR got %s (%d bytes), want the JPEG stream unchanged", inherit, got.MIME, len(got.Data))
		}
		if len(doc.Sections) != 2 || doc.Sections[1].SectionID != "page-2" || doc.Sections[1].Body != "스캔 문서 본문\nScanned body" {
			t.Fatalf("inherit=%v: sections = %+v", inherit, doc.Sections)
		}
		if !strings.Contains(doc.NormalizedText, "Digital text page") || !strings.Contains(doc.NormalizedText, "스캔 문서 본문") {
			t.Fatalf("inherit=%v: normalized text = %q", inherit, doc.NormalizedText)
		}
		if !hasWarning(doc.ParseWarnings, "1 page(s) recognized by OCR") {
			t.Fatalf("inherit=%v: warnings = %v", inherit, doc.ParseWarnings)
		}
	}
}

func TestParsePDFOCRFlateImageWithPredictorBecomesPNG(t *testing.T) {
	const w, h = 256, 210
	// Gray samples: a dark band on rows 100-109, white elsewhere.
	samples := make([]byte, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := byte(255)
			if y >= 100 && y < 110 {
				v = byte(x % 7)
			}
			samples[y*w+x] = v
		}
	}
	// PNG "Up" and "Paeth" filtered rows, as /Predictor 15 streams carry.
	var predicted []byte
	prev := make([]byte, w)
	for y := 0; y < h; y++ {
		row := samples[y*w : (y+1)*w]
		if y%2 == 0 {
			predicted = append(predicted, 2)
			for x := 0; x < w; x++ {
				predicted = append(predicted, row[x]-prev[x])
			}
		} else {
			predicted = append(predicted, 4)
			for x := 0; x < w; x++ {
				var a, c byte
				if x > 0 {
					a, c = row[x-1], prev[x-1]
				}
				predicted = append(predicted, row[x]-paeth(a, prev[x], c))
			}
		}
		prev = row
	}
	data := zlibBytes(predicted)
	dict := fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceGray /BitsPerComponent 8 /Filter /FlateDecode /DecodeParms << /Predictor 15 /Colors 1 /Columns %d >> /Length %d >>", w, h, w, len(data))
	eng := &fakeOCR{text: "band"}
	if _, err := parsePDF("flate.pdf", buildScannedPDF(dict, data, false), eng, 0); err != nil {
		t.Fatal(err)
	}
	if eng.calls() != 1 || eng.images[0].MIME != "image/png" {
		t.Fatalf("OCR images = %d, want one PNG", eng.calls())
	}
	img, err := png.Decode(bytes.NewReader(eng.images[0].Data))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != w || img.Bounds().Dy() != h {
		t.Fatalf("PNG size %v", img.Bounds())
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			g := color.GrayModel.Convert(img.At(x, y)).(color.Gray).Y
			if g != samples[y*w+x] {
				t.Fatalf("pixel (%d,%d) = %d, want %d", x, y, g, samples[y*w+x])
			}
		}
	}
}

func TestParsePDFOCRBilevelAndRGBImages(t *testing.T) {
	const w, h = 208, 200
	rowBytes := (w + 7) / 8
	bits := make([]byte, rowBytes*h)
	for i := range bits {
		bits[i] = 0xF0 // per byte: 4 white (bit 1) then 4 black (bit 0) pixels
	}
	data := zlibBytes(bits)
	dict := fmt.Sprintf("<< /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceGray /BitsPerComponent 1 /Filter /FlateDecode /Length %d >>", w, h, len(data))
	eng := &fakeOCR{text: "bilevel"}
	if _, err := parsePDF("bw.pdf", buildScannedPDF(dict, data, false), eng, 0); err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(eng.images[0].Data))
	if err != nil {
		t.Fatal(err)
	}
	if g := color.GrayModel.Convert(img.At(0, 0)).(color.Gray).Y; g != 255 {
		t.Fatalf("bit 1 should be white, got %d", g)
	}
	if g := color.GrayModel.Convert(img.At(4, 0)).(color.Gray).Y; g != 0 {
		t.Fatalf("bit 0 should be black, got %d", g)
	}

	rgb := make([]byte, w*h*3)
	for i := 0; i < len(rgb); i += 3 {
		rgb[i], rgb[i+1], rgb[i+2] = 10, 20, 30
	}
	data = zlibBytes(rgb)
	dict = fmt.Sprintf("<< /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /FlateDecode /Length %d >>", w, h, len(data))
	eng = &fakeOCR{text: "rgb"}
	if _, err := parsePDF("rgb.pdf", buildScannedPDF(dict, data, false), eng, 0); err != nil {
		t.Fatal(err)
	}
	img, err = png.Decode(bytes.NewReader(eng.images[0].Data))
	if err != nil {
		t.Fatal(err)
	}
	if r, g, b, _ := img.At(5, 5).RGBA(); r>>8 != 10 || g>>8 != 20 || b>>8 != 30 {
		t.Fatalf("rgb pixel = %d,%d,%d", r>>8, g>>8, b>>8)
	}
}

func TestParsePDFOCRUnsupportedFilterIsReported(t *testing.T) {
	data := []byte{0, 1, 2, 3}
	dict := "<< /Subtype /Image /Width 300 /Height 300 /ColorSpace /DeviceGray /BitsPerComponent 1 /Filter /CCITTFaxDecode /Length 4 >>"
	eng := &fakeOCR{text: "never"}
	doc, err := parsePDF("fax.pdf", buildScannedPDF(dict, data, false), eng, 0)
	if err != nil {
		t.Fatal(err)
	}
	if eng.calls() != 0 {
		t.Fatalf("unsupported image was sent to OCR")
	}
	if !hasWarning(doc.ParseWarnings, "OCR skipped 1 page(s): unsupported image filter CCITTFaxDecode") {
		t.Fatalf("warnings = %v", doc.ParseWarnings)
	}
}

func TestParsePDFOCRFailureKeepsDigitalText(t *testing.T) {
	jpg := testJPEG(t, 300, 300)
	dict := fmt.Sprintf("<< /Subtype /Image /Width 300 /Height 300 /Filter /DCTDecode /Length %d >>", len(jpg))
	eng := &fakeOCR{err: errors.New("model offline")}
	doc, err := parsePDF("scan.pdf", buildScannedPDF(dict, jpg, false), eng, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Sections) != 1 || !hasWarning(doc.ParseWarnings, "OCR failed on 1 page(s): model offline") {
		t.Fatalf("sections=%d warnings=%v", len(doc.Sections), doc.ParseWarnings)
	}
}

func TestParsePDFOCRPageLimitAndSmallImages(t *testing.T) {
	jpg := testJPEG(t, 300, 300)
	b := newPDFBuilder()
	b.stream(40, fmt.Sprintf("<< /Subtype /Image /Width 300 /Height 300 /Filter /DCTDecode /Length %d >>", len(jpg)), jpg)
	b.stream(41, fmt.Sprintf("<< /Subtype /Image /Width 40 /Height 40 /Filter /DCTDecode /Length %d >>", len(jpg)), jpg)
	b.stream(5, fmt.Sprintf("<< /Length %d >>", len(imagePageContent)), []byte(imagePageContent))
	for i := 0; i < 4; i++ {
		b.obj(10+i, "<< /Type /Page /Contents 5 0 R /Resources << /XObject << /Im0 40 0 R >> >> >>")
	}
	// A page whose only image is a small logo is not sent to OCR.
	b.obj(20, "<< /Type /Page /Contents 5 0 R /Resources << /XObject << /Im0 41 0 R >> >> >>")
	eng := &fakeOCR{text: "page"}
	doc, err := parsePDF("many.pdf", b.bytes(), eng, 3)
	if err != nil {
		t.Fatal(err)
	}
	if eng.calls() != 3 {
		t.Fatalf("OCR calls = %d, want 3", eng.calls())
	}
	for _, want := range []string{"3 page(s) recognized by OCR", "OCR skipped 1 page(s) beyond the 3-page limit", "OCR found no page image on 1 page(s)"} {
		if !hasWarning(doc.ParseWarnings, want) {
			t.Fatalf("missing warning %q in %v", want, doc.ParseWarnings)
		}
	}
}

func TestParsePDFWithoutOCRStillRejectsScannedOnly(t *testing.T) {
	jpg := testJPEG(t, 300, 300)
	b := newPDFBuilder()
	b.stream(5, fmt.Sprintf("<< /Length %d >>", len(imagePageContent)), []byte(imagePageContent))
	b.stream(6, fmt.Sprintf("<< /Subtype /Image /Width 300 /Height 300 /Filter /DCTDecode /Length %d >>", len(jpg)), jpg)
	b.obj(10, "<< /Type /Page /Contents 5 0 R /Resources << /XObject << /Im0 6 0 R >> >> >>")
	raw := b.bytes()
	if _, err := NewRegistry().Parse("scan.pdf", raw); err == nil {
		t.Fatal("scanned-only PDF parsed without OCR")
	}
	doc, err := NewRegistryWithOCR(&fakeOCR{text: "recognized"}, 0).Parse("scan.pdf", raw)
	if err != nil || doc.NormalizedText != "## Page 1\nrecognized" {
		t.Fatalf("with OCR: %q, %v", doc.NormalizedText, err)
	}
}

func TestRegistryImageFilesRequireOCR(t *testing.T) {
	plain := NewRegistry()
	if plain.SupportsExtension(".png") || plain.SupportsExtension("jpg") {
		t.Fatal("images supported without OCR")
	}
	eng := &fakeOCR{text: "영수증 합계 12,000원\r\nTotal"}
	reg := NewRegistryWithOCR(eng, 0)
	for _, ext := range []string{".png", "JPG", "jpeg"} {
		if !reg.SupportsExtension(ext) {
			t.Fatalf("%s not supported with OCR", ext)
		}
	}
	jpg := testJPEG(t, 50, 50)
	doc, err := reg.Parse("scans/receipt.jpg", jpg)
	if err != nil {
		t.Fatal(err)
	}
	if doc.NormalizedText != "영수증 합계 12,000원\nTotal" || doc.Title == "" || len(doc.Sections) != 1 {
		t.Fatalf("doc = %+v", doc)
	}
	if LanguageForExtension("jpg") != "image" {
		t.Fatal("image language label")
	}
	if _, err := reg.Parse("fake.png", []byte("not an image")); err == nil {
		t.Fatal("non-image accepted")
	}
	if _, err := NewRegistryWithOCR(&fakeOCR{text: " \n "}, 0).Parse("blank.png", jpg); err == nil {
		t.Fatal("image without text accepted")
	}
}

func hasWarning(ws []string, want string) bool {
	for _, w := range ws {
		if w == want {
			return true
		}
	}
	return false
}
