package main

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/indexmgr"
	"github.com/LeeYudok/dok3search-go/internal/parser"
	"github.com/LeeYudok/dok3search-go/internal/search"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

func TestOCRConfigFromEnv(t *testing.T) {
	env := func(kv map[string]string) func(string) string {
		return func(k string) string { return kv[k] }
	}
	cfg, err := LoadConfigFromEnv(env(map[string]string{
		"DOK3_OCR_ENDPOINT":     "http://10.0.0.7:8000",
		"DOK3_OCR_MODEL":        "qwen2.5-vl-32b",
		"DOK3_OCR_CONCURRENCY":  "4",
		"DOK3_OCR_TIMEOUT_SECS": "300",
		"DOK3_OCR_MAX_PAGES":    "200",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := OCRConfig{Endpoint: "http://10.0.0.7:8000", Model: "qwen2.5-vl-32b", Concurrency: 4, TimeoutSecs: 300, MaxPages: 200}
	if cfg.OCR != want {
		t.Fatalf("OCR config = %+v, want %+v", cfg.OCR, want)
	}
	reg, err := buildParserRegistry(cfg)
	if err != nil || !reg.OCREnabled() || !reg.SupportsExtension("png") {
		t.Fatalf("registry: %v", err)
	}

	for name, kv := range map[string]map[string]string{
		"bad concurrency":      {"DOK3_OCR_ENDPOINT": "http://127.0.0.1:8000", "DOK3_OCR_CONCURRENCY": "0"},
		"bad max pages":        {"DOK3_OCR_ENDPOINT": "http://127.0.0.1:8000", "DOK3_OCR_MAX_PAGES": "many"},
		"model needs endpoint": {"DOK3_OCR_MODEL": "qwen2.5-vl-7b-instruct"},
	} {
		if _, err := LoadConfigFromEnv(env(kv)); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}

	cfg, err = LoadConfigFromEnv(env(map[string]string{"DOK3_OCR_ENDPOINT": "http://8.8.8.8:8000"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := buildParserRegistry(cfg); err == nil || !strings.Contains(err.Error(), "air-gap guard") {
		t.Fatalf("public OCR endpoint accepted: %v", err)
	}
	cfg, _ = LoadConfigFromEnv(env(nil))
	if reg, err := buildParserRegistry(cfg); err != nil || reg.OCREnabled() {
		t.Fatalf("OCR on without endpoint: %v", err)
	}
}

type countingOCR struct {
	calls atomic.Int32
	text  string
}

func (c *countingOCR) Recognize(parser.OCRImage) (string, error) {
	c.calls.Add(1)
	return c.text, nil
}

// mixedPDF has one digital text page and one scanned (JPEG-only) page.
func mixedPDF(t *testing.T) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 300, 300))
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, img, nil); err != nil {
		t.Fatal(err)
	}
	text := "BT /F1 12 Tf 72 720 Td (Digital cover page) Tj ET\n"
	paint := "q 300 0 0 300 0 0 cm /Im0 Do Q\n"
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	b.WriteString("1 0 obj\n<< /Type /Page /Contents 2 0 R >>\nendobj\n")
	fmt.Fprintf(&b, "2 0 obj\n<< /Length %d >>\nstream\n%s\nendstream\nendobj\n", len(text), text)
	b.WriteString("3 0 obj\n<< /Type /Page /Contents 4 0 R /Resources << /XObject << /Im0 5 0 R >> >> >>\nendobj\n")
	fmt.Fprintf(&b, "4 0 obj\n<< /Length %d >>\nstream\n%s\nendstream\nendobj\n", len(paint), paint)
	fmt.Fprintf(&b, "5 0 obj\n<< /Subtype /Image /Width 300 /Height 300 /ColorSpace /DeviceGray /BitsPerComponent 8 /Filter /DCTDecode /Length %d >>\nstream\n", jpg.Len())
	b.Write(jpg.Bytes())
	b.WriteString("\nendstream\nendobj\n%%EOF\n")
	return b.Bytes()
}

// TestIncrementalSyncOCRsAfterEnabling checks that turning OCR on picks up
// already-indexed PDFs (scan-cache hits) and new image files on the next
// incremental sync, and that a later sync does not repeat the OCR requests.
func TestIncrementalSyncOCRsAfterEnabling(t *testing.T) {
	t.Setenv("DOK3_NARAK_BIN", "off")
	src := t.TempDir()
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "contract.pdf"), mixedPDF(t), 0o644); err != nil {
		t.Fatal(err)
	}
	img := image.NewGray(image.Rect(0, 0, 40, 40))
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, img, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "receipt.jpg"), jpg.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := storage.OpenFileStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	mgr, _, err := indexmgr.OpenManager(dataDir, analyzer.NewBuiltinEngine(), st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	svc := search.NewService(mgr.Index(), st)

	rt := newAdminRuntime(svc, mgr, parser.NewRegistry(), dataDir, src, 0, nil)
	if _, err := rt.SyncAll("test", domain.IndexJobFull); err != nil {
		t.Fatal(err)
	}
	doc, ok := st.GetDocument("local-markdown:contract.pdf")
	if !ok || strings.Contains(doc.Body, "스캔된 계약 조항") {
		t.Fatalf("without OCR: ok=%v body=%q", ok, doc.Body)
	}
	if _, ok := st.GetDocument("local-markdown:receipt.jpg"); ok {
		t.Fatal("image indexed without OCR")
	}

	eng := &countingOCR{text: "스캔된 계약 조항"}
	rt = newAdminRuntime(svc, mgr, parser.NewRegistryWithOCR(eng, 0), dataDir, src, 0, nil)
	if _, err := rt.SyncAll("test", domain.IndexJobIncremental); err != nil {
		t.Fatal(err)
	}
	doc, ok = st.GetDocument("local-markdown:contract.pdf")
	if !ok || !strings.Contains(doc.Body, "Digital cover page") || !strings.Contains(doc.Body, "스캔된 계약 조항") {
		t.Fatalf("with OCR: ok=%v body=%q", ok, doc.Body)
	}
	if doc, ok := st.GetDocument("local-markdown:receipt.jpg"); !ok || doc.Language != "image" || doc.Body != "스캔된 계약 조항" {
		t.Fatalf("image doc: ok=%v %+v", ok, doc)
	}
	if n := eng.calls.Load(); n != 2 {
		t.Fatalf("OCR calls = %d, want 2 (scanned page + image file)", n)
	}

	if _, err := rt.SyncAll("test", domain.IndexJobIncremental); err != nil {
		t.Fatal(err)
	}
	if n := eng.calls.Load(); n != 2 {
		t.Fatalf("unchanged files were OCR'd again: %d calls", n)
	}
	res, err := svc.Search(domain.AnonymousPublic(), domain.SearchRequest{Query: "계약 조항"})
	if err != nil || len(res.Hits) == 0 {
		t.Fatalf("search for OCR text: %v hits=%d", err, len(res.Hits))
	}
}

// scannedPDF has a single JPEG-only page, so it is skipped without OCR.
func scannedPDF(t *testing.T) []byte {
	t.Helper()
	raw := mixedPDF(t)
	start := bytes.Index(raw, []byte("1 0 obj"))
	end := bytes.Index(raw, []byte("3 0 obj"))
	return append(append([]byte{}, raw[:start]...), raw[end:]...)
}

// TestScanDirectoryOCRsCachedSkippedPDF checks that a PDF cached as skipped for
// having no text is parsed again once OCR is on, and then only once.
func TestScanDirectoryOCRsCachedSkippedPDF(t *testing.T) {
	t.Setenv("DOK3_NARAK_BIN", "off")
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "scan.pdf"), scannedPDF(t), 0o644); err != nil {
		t.Fatal(err)
	}
	scan := func(reg *parser.Registry, prev map[string]cachedFileEntry) scanResult {
		t.Helper()
		res, err := scanDirectory(domain.RegisteredSource{SourceID: "s", Label: "s", Path: src}, false, reg, nil, prev, false, nil, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	off := scan(parser.NewRegistry(), nil)
	if len(off.Docs) != 0 || !off.NextCache["scan.pdf"].Skipped {
		t.Fatalf("without OCR: docs=%d cache=%+v", len(off.Docs), off.NextCache)
	}
	eng := &countingOCR{text: "스캔된 계약 조항"}
	reg := parser.NewRegistryWithOCR(eng, 0)
	on := scan(reg, off.NextCache)
	if len(on.Docs) != 1 || !strings.Contains(on.Docs[0].Body, "스캔된 계약 조항") {
		t.Fatalf("with OCR: docs=%+v skipped=%v", on.Docs, on.Skipped)
	}
	if again := scan(reg, on.NextCache); again.Changed || eng.calls.Load() != 1 {
		t.Fatalf("second scan: changed=%v calls=%d", again.Changed, eng.calls.Load())
	}
	if back := scan(parser.NewRegistry(), on.NextCache); !back.Changed || len(back.Docs) != 0 {
		t.Fatalf("OCR off again: changed=%v docs=%d", back.Changed, len(back.Docs))
	}
}

// TestNarakPDFGetsOCRPages checks that a PDF converted by nk keeps nk's Markdown
// and gains the text of its image-only page.
func TestNarakPDFGetsOCRPages(t *testing.T) {
	nk := writeNKStub(t)
	raw := mixedPDF(t)
	eng := &countingOCR{text: "스캔된 계약 조항"}
	doc, err := parseDocumentWithNarak(parser.NewRegistryWithOCR(eng, 0), nk, "contract.pdf", raw)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Title != "Narak Title" || !strings.Contains(doc.NormalizedText, "Converted from narak-go body.") {
		t.Fatalf("nk text lost: %+v", doc)
	}
	if !strings.Contains(doc.NormalizedText, "스캔된 계약 조항") || !strings.Contains(doc.Markdown, "## Page 2 (OCR)") {
		t.Fatalf("OCR text missing: %q", doc.Markdown)
	}
	if n := eng.calls.Load(); n != 1 {
		t.Fatalf("OCR calls = %d, want 1 (only the scanned page)", n)
	}
	plain, err := parseDocumentWithNarak(parser.NewRegistry(), nk, "contract.pdf", raw)
	if err != nil || strings.Contains(plain.Markdown, "(OCR)") {
		t.Fatalf("without OCR: err=%v md=%q", err, plain.Markdown)
	}
}
