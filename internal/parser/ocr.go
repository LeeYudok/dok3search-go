package parser

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// OCRImage is one page or file image handed to an OCR engine.
type OCRImage struct {
	// MIME is image/jpeg or image/png.
	MIME string
	Data []byte
}

// OCREngine recognizes text in images. The parser layer has no network
// access, so the engine (an on-prem vision model client) is supplied by the
// caller through NewRegistryWithOCR.
type OCREngine interface {
	Recognize(img OCRImage) (string, error)
}

// DefaultOCRMaxPages bounds how many image-only pages of one PDF are sent to
// the OCR engine when no explicit limit is configured.
const DefaultOCRMaxPages = 50

const (
	minOCRImageSide   = 200
	maxOCRImageSide   = 1 << 16
	maxOCRImagePixels = 40_000_000
	maxOCRImageBytes  = 24 << 20
	maxOCRPDFAncestry = 8
	maxOCRRefDepth    = 4
)

// ocrImageExtensions are standalone image files indexed only when OCR is on.
var ocrImageExtensions = map[string]bool{"png": true, "jpg": true, "jpeg": true}

var (
	rePDFStripRefs   = regexp.MustCompile(`/(?:Parent|Contents|Annots|Thumb|B|StructParents)\s+\d+\s+\d+\s+R`)
	rePDFStripArrays = regexp.MustCompile(`/(?:Contents|Annots|Kids|B)\s*\[[^\]]*\]`)
	rePDFParentRef   = regexp.MustCompile(`/Parent\s+(\d+)\s+\d+\s+R`)
	rePDFImageType   = regexp.MustCompile(`/Subtype\s*/Image\b`)
	rePDFFormType    = regexp.MustCompile(`/Subtype\s*/Form\b`)
	rePDFFilter      = regexp.MustCompile(`/Filter\s*(\[[^\]]*\]|/[A-Za-z0-9]+)`)
	rePDFName        = regexp.MustCompile(`/([A-Za-z0-9]+)`)
	rePDFColorSpace  = regexp.MustCompile(`/ColorSpace\s*(/[A-Za-z0-9]+|\[[^\]]*\]|\d+\s+\d+\s+R)`)
	rePDFImageMask   = regexp.MustCompile(`/ImageMask\s+true\b`)
	rePDFDecodeInv   = regexp.MustCompile(`/Decode\s*\[\s*1(?:\.0*)?\s+0(?:\.0*)?\s*\]`)
	rePDFIntKeys     = map[string]*regexp.Regexp{
		"Width":            pdfIntKeyRegexp("Width"),
		"Height":           pdfIntKeyRegexp("Height"),
		"BitsPerComponent": pdfIntKeyRegexp("BitsPerComponent"),
		"Predictor":        pdfIntKeyRegexp("Predictor"),
		"N":                pdfIntKeyRegexp("N"),
	}
)

// pdfDictInt reads an integer entry, following one indirect reference.
func pdfDictInt(objs map[int]*pdfObject, dict, key string) (int, bool) {
	re := rePDFIntKeys[key]
	if re == nil {
		re = pdfIntKeyRegexp(key)
	}
	m := re.FindStringSubmatch(dict)
	if m == nil {
		return 0, false
	}
	if m[2] != "" {
		id, err := strconv.Atoi(m[1])
		if err != nil {
			return 0, false
		}
		ref := objs[id]
		if ref == nil {
			return 0, false
		}
		v, err := strconv.Atoi(strings.TrimSpace(ref.dict))
		return v, err == nil
	}
	v, err := strconv.Atoi(m[1])
	return v, err == nil
}

func pdfIntKeyRegexp(key string) *regexp.Regexp {
	return regexp.MustCompile(`/` + key + `\s+(\d+)(\s+\d+\s+R)?`)
}

// pdfImageFilters lists the stream filters of an image dictionary in order.
func pdfImageFilters(dict string) []string {
	m := rePDFFilter.FindStringSubmatch(dict)
	if m == nil {
		return nil
	}
	var out []string
	for _, n := range rePDFName.FindAllStringSubmatch(m[1], -1) {
		out = append(out, n[1])
	}
	return out
}

// pdfPageImage finds the largest image a page paints, searching the page's
// own resources first and then resources inherited from its page-tree parents.
func pdfPageImage(objs map[int]*pdfObject, page *pdfObject) *pdfObject {
	visited := map[int]bool{page.id: true}
	if img := pdfLargestImage(objs, page.dict, visited); img != nil {
		return img
	}
	cur := page
	for i := 0; i < maxOCRPDFAncestry; i++ {
		m := rePDFParentRef.FindStringSubmatch(cur.dict)
		if m == nil {
			return nil
		}
		id, err := strconv.Atoi(m[1])
		if err != nil || objs[id] == nil || visited[id] {
			return nil
		}
		visited[id] = true
		cur = objs[id]
		if img := pdfLargestImage(objs, cur.dict, visited); img != nil {
			return img
		}
	}
	return nil
}

func pdfLargestImage(objs map[int]*pdfObject, startDict string, visited map[int]bool) *pdfObject {
	frontier := []string{pdfStripNonResourceRefs(startDict)}
	var best *pdfObject
	bestArea := 0
	for depth := 0; depth < maxOCRRefDepth && len(frontier) > 0; depth++ {
		var next []string
		for _, d := range frontier {
			for _, rm := range rePDFRef.FindAllStringSubmatch(d, -1) {
				id, err := strconv.Atoi(rm[1])
				if err != nil || visited[id] {
					continue
				}
				visited[id] = true
				obj := objs[id]
				if obj == nil {
					continue
				}
				switch {
				case obj.hasStream && rePDFImageType.MatchString(obj.dict):
					w, _ := pdfDictInt(objs, obj.dict, "Width")
					h, _ := pdfDictInt(objs, obj.dict, "Height")
					if w >= minOCRImageSide && h >= minOCRImageSide && w <= maxOCRImageSide && h <= maxOCRImageSide && w*h > bestArea {
						best, bestArea = obj, w*h
					}
				case obj.hasStream && rePDFFormType.MatchString(obj.dict):
					next = append(next, pdfStripNonResourceRefs(obj.dict))
				case !obj.hasStream:
					next = append(next, pdfStripNonResourceRefs(obj.dict))
				}
			}
		}
		frontier = next
	}
	return best
}

func pdfStripNonResourceRefs(dict string) string {
	d := rePDFStripArrays.ReplaceAllString(dict, "")
	return rePDFStripRefs.ReplaceAllString(d, "")
}

// pdfImageForOCR converts an image XObject into bytes an OCR model accepts:
// DCT (JPEG) streams pass through, Flate-compressed raw samples become PNG.
// The returned reason explains why an image could not be converted.
func pdfImageForOCR(objs map[int]*pdfObject, obj *pdfObject) (OCRImage, string) {
	w, _ := pdfDictInt(objs, obj.dict, "Width")
	h, _ := pdfDictInt(objs, obj.dict, "Height")
	if w <= 0 || h <= 0 || w > maxOCRImageSide || h > maxOCRImageSide || w*h > maxOCRImagePixels {
		return OCRImage{}, "invalid image dimensions"
	}
	filters := pdfImageFilters(obj.dict)
	data := obj.stream
	for len(filters) > 0 && (filters[0] == "FlateDecode" || filters[0] == "Fl") {
		// Raw samples need at most 4 bytes a pixel plus a predictor byte a row.
		inflated, err := inflateLimited(data, w*h*4+h+1024)
		if err != nil {
			return OCRImage{}, "corrupt FlateDecode image"
		}
		data = inflated
		filters = filters[1:]
	}
	if len(filters) > 1 {
		return OCRImage{}, "unsupported image filter chain " + strings.Join(filters, "+")
	}
	if len(filters) == 1 {
		switch filters[0] {
		case "DCTDecode", "DCT":
			if len(data) > maxOCRImageBytes {
				return OCRImage{}, "image too large"
			}
			return OCRImage{MIME: "image/jpeg", Data: data}, ""
		default:
			return OCRImage{}, "unsupported image filter " + filters[0]
		}
	}
	img, reason := pdfRawImage(objs, obj, data)
	if img == nil {
		return OCRImage{}, reason
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return OCRImage{}, "png encode failed"
	}
	if buf.Len() > maxOCRImageBytes {
		return OCRImage{}, "image too large"
	}
	return OCRImage{MIME: "image/png", Data: buf.Bytes()}, ""
}

func inflateLimited(src []byte, limit int) ([]byte, error) {
	zr, err := zlib.NewReader(bytes.NewReader(src))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out, err := io.ReadAll(io.LimitReader(zr, int64(limit)))
	if err != nil && len(out) == 0 {
		return nil, err
	}
	return out, nil
}

// pdfColorComponents resolves the component count of an image color space.
func pdfColorComponents(objs map[int]*pdfObject, dict string) (int, string) {
	if rePDFImageMask.MatchString(dict) {
		return 1, ""
	}
	m := rePDFColorSpace.FindStringSubmatch(dict)
	if m == nil {
		return 0, "image has no color space"
	}
	cs := m[1]
	if rm := rePDFRef.FindStringSubmatch(cs); rm != nil && !strings.HasPrefix(cs, "[") {
		id, _ := strconv.Atoi(rm[1])
		if ref := objs[id]; ref != nil {
			cs = strings.TrimSpace(ref.dict)
		}
	}
	switch {
	case strings.Contains(cs, "DeviceGray"), strings.Contains(cs, "CalGray"):
		return 1, ""
	case strings.Contains(cs, "DeviceRGB"), strings.Contains(cs, "CalRGB"):
		return 3, ""
	case strings.Contains(cs, "DeviceCMYK"):
		return 4, ""
	case strings.Contains(cs, "Indexed"):
		return 0, "unsupported Indexed color space"
	case strings.Contains(cs, "ICCBased"):
		rm := rePDFRef.FindStringSubmatch(cs)
		if rm == nil {
			return 0, "unresolvable ICCBased color space"
		}
		id, _ := strconv.Atoi(rm[1])
		ref := objs[id]
		if ref == nil {
			return 0, "unresolvable ICCBased color space"
		}
		if n, ok := pdfDictInt(objs, ref.dict, "N"); ok && (n == 1 || n == 3 || n == 4) {
			return n, ""
		}
		return 0, "unsupported ICCBased component count"
	}
	return 0, "unsupported color space " + strings.TrimSpace(cs)
}

// pdfRawImage decodes uncompressed (post-Flate) image samples.
func pdfRawImage(objs map[int]*pdfObject, obj *pdfObject, data []byte) (image.Image, string) {
	w, okW := pdfDictInt(objs, obj.dict, "Width")
	h, okH := pdfDictInt(objs, obj.dict, "Height")
	if !okW || !okH || w <= 0 || h <= 0 || w > maxOCRImageSide || h > maxOCRImageSide || w*h > maxOCRImagePixels {
		return nil, "invalid image dimensions"
	}
	bpc, ok := pdfDictInt(objs, obj.dict, "BitsPerComponent")
	if !ok {
		bpc = 1 // ImageMask streams may omit it; it is always 1 there.
	}
	if bpc != 1 && bpc != 8 {
		return nil, fmt.Sprintf("unsupported %d-bit image samples", bpc)
	}
	comps, reason := pdfColorComponents(objs, obj.dict)
	if comps == 0 {
		return nil, reason
	}
	if bpc == 1 && comps != 1 {
		return nil, "unsupported 1-bit color image"
	}
	rowBytes := (w*comps*bpc + 7) / 8
	if pred, ok := pdfDictInt(objs, obj.dict, "Predictor"); ok && pred >= 10 {
		bpp := max(1, comps*bpc/8)
		var err error
		data, err = undoPNGPredictor(data, rowBytes, h, bpp)
		if err != nil {
			return nil, err.Error()
		}
	} else if ok && pred == 2 {
		return nil, "unsupported TIFF predictor"
	}
	if len(data) < rowBytes*h {
		return nil, "truncated image samples"
	}
	// Gray samples and stencil masks both read 0 as black (painted) and 1 as
	// white, unless /Decode [1 0] swaps them.
	invert := rePDFDecodeInv.MatchString(obj.dict)
	rect := image.Rect(0, 0, w, h)
	switch {
	case bpc == 1:
		g := image.NewGray(rect)
		for y := 0; y < h; y++ {
			row := data[y*rowBytes : (y+1)*rowBytes]
			for x := 0; x < w; x++ {
				bit := row[x>>3] >> (7 - uint(x&7)) & 1
				v := uint8(0)
				if bit == 1 {
					v = 255
				}
				if invert {
					v = 255 - v
				}
				g.Pix[y*g.Stride+x] = v
			}
		}
		return g, ""
	case comps == 1:
		g := image.NewGray(rect)
		for y := 0; y < h; y++ {
			copy(g.Pix[y*g.Stride:y*g.Stride+w], data[y*rowBytes:])
		}
		if invert {
			for i, v := range g.Pix {
				g.Pix[i] = 255 - v
			}
		}
		return g, ""
	case comps == 3:
		img := image.NewNRGBA(rect)
		for y := 0; y < h; y++ {
			src := data[y*rowBytes:]
			dst := img.Pix[y*img.Stride:]
			for x := 0; x < w; x++ {
				dst[x*4], dst[x*4+1], dst[x*4+2], dst[x*4+3] = src[x*3], src[x*3+1], src[x*3+2], 255
			}
		}
		return img, ""
	default:
		img := image.NewNRGBA(rect)
		for y := 0; y < h; y++ {
			src := data[y*rowBytes:]
			dst := img.Pix[y*img.Stride:]
			for x := 0; x < w; x++ {
				r, g, b := color.CMYKToRGB(src[x*4], src[x*4+1], src[x*4+2], src[x*4+3])
				dst[x*4], dst[x*4+1], dst[x*4+2], dst[x*4+3] = r, g, b, 255
			}
		}
		return img, ""
	}
}

// undoPNGPredictor reverses PNG row filters (PDF /Predictor 10-15).
func undoPNGPredictor(data []byte, rowBytes, rows, bpp int) ([]byte, error) {
	stride := rowBytes + 1
	if len(data) < stride*rows {
		return nil, fmt.Errorf("truncated predicted image samples")
	}
	out := make([]byte, rowBytes*rows)
	prev := make([]byte, rowBytes)
	for y := 0; y < rows; y++ {
		filter := data[y*stride]
		src := data[y*stride+1 : (y+1)*stride]
		cur := out[y*rowBytes : (y+1)*rowBytes]
		for i := 0; i < rowBytes; i++ {
			var left, upLeft byte
			if i >= bpp {
				left = cur[i-bpp]
				upLeft = prev[i-bpp]
			}
			up := prev[i]
			switch filter {
			case 0:
				cur[i] = src[i]
			case 1:
				cur[i] = src[i] + left
			case 2:
				cur[i] = src[i] + up
			case 3:
				cur[i] = src[i] + byte((int(left)+int(up))/2)
			case 4:
				cur[i] = src[i] + paeth(left, up, upLeft)
			default:
				return nil, fmt.Errorf("invalid PNG predictor filter %d", filter)
			}
		}
		prev = cur
	}
	return out, nil
}

func paeth(a, b, c byte) byte {
	p := int(a) + int(b) - int(c)
	pa, pb, pc := absInt(p-int(a)), absInt(p-int(b)), absInt(p-int(c))
	switch {
	case pa <= pb && pa <= pc:
		return a
	case pb <= pc:
		return b
	default:
		return c
	}
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// ocrPDFPages recognizes text on image-only pages in place. pageIDs and
// pageTexts are parallel; only empty entries are considered, at most maxPages.
func ocrPDFPages(objs map[int]*pdfObject, pageIDs []int, pageTexts []string, engine OCREngine, maxPages int) []string {
	if maxPages <= 0 {
		maxPages = DefaultOCRMaxPages
	}
	type job struct {
		idx int
		img OCRImage
	}
	var jobs []job
	reasons := map[string]int{}
	noImage, overLimit := 0, 0
	for i, pid := range pageIDs {
		if pageTexts[i] != "" {
			continue
		}
		imgObj := pdfPageImage(objs, objs[pid])
		if imgObj == nil {
			noImage++
			continue
		}
		if len(jobs) >= maxPages {
			overLimit++
			continue
		}
		img, reason := pdfImageForOCR(objs, imgObj)
		if reason != "" {
			reasons[reason]++
			continue
		}
		jobs = append(jobs, job{idx: i, img: img})
	}

	results := make([]string, len(jobs))
	errs := make([]error, len(jobs))
	var wg sync.WaitGroup
	for j := range jobs {
		wg.Add(1)
		go func(j int) {
			defer wg.Done()
			results[j], errs[j] = engine.Recognize(jobs[j].img)
		}(j)
	}
	wg.Wait()

	var warnings []string
	recognized, failed := 0, 0
	var firstErr error
	for j, jb := range jobs {
		if errs[j] != nil {
			failed++
			if firstErr == nil {
				firstErr = errs[j]
			}
			continue
		}
		if t := strings.TrimSpace(results[j]); t != "" {
			pageTexts[jb.idx] = t
			recognized++
		}
	}
	if recognized > 0 {
		warnings = append(warnings, fmt.Sprintf("%d page(s) recognized by OCR", recognized))
	}
	if failed > 0 {
		warnings = append(warnings, fmt.Sprintf("OCR failed on %d page(s): %v", failed, firstErr))
	}
	if overLimit > 0 {
		warnings = append(warnings, fmt.Sprintf("OCR skipped %d page(s) beyond the %d-page limit", overLimit, maxPages))
	}
	if noImage > 0 {
		warnings = append(warnings, fmt.Sprintf("OCR found no page image on %d page(s)", noImage))
	}
	reasonKeys := make([]string, 0, len(reasons))
	for r := range reasons {
		reasonKeys = append(reasonKeys, r)
	}
	sort.Strings(reasonKeys)
	for _, r := range reasonKeys {
		warnings = append(warnings, fmt.Sprintf("OCR skipped %d page(s): %s", reasons[r], r))
	}
	return warnings
}

// OCRPage is the text recognized on one image-only PDF page.
type OCRPage struct {
	Number int // 1-based
	Text   string
}

// OCRScannedPDFPages recognizes the pages of a PDF that have no extractable
// text, for callers that convert the rest of the document with another tool.
// It returns nothing when OCR is off or the PDF cannot be read.
func (r *Registry) OCRScannedPDFPages(filename string, raw []byte) ([]OCRPage, []string) {
	if r.ocr == nil {
		return nil, nil
	}
	objs, pageIDs, texts, err := extractPDFPages(filename, raw)
	if err != nil || len(pageIDs) == 0 {
		return nil, nil
	}
	hadText := make([]bool, len(texts))
	for i, t := range texts {
		hadText[i] = t != ""
	}
	warnings := ocrPDFPages(objs, pageIDs, texts, r.ocr, r.ocrMaxPages)
	var pages []OCRPage
	for i, t := range texts {
		if t != "" && !hadText[i] {
			pages = append(pages, OCRPage{Number: i + 1, Text: t})
		}
	}
	return pages, warnings
}

// imageMIME sniffs PNG and JPEG signatures.
func imageMIME(raw []byte) string {
	switch {
	case bytes.HasPrefix(raw, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(raw, []byte{0xFF, 0xD8, 0xFF}):
		return "image/jpeg"
	}
	return ""
}

// ParseImage recognizes the text of a standalone PNG or JPEG file.
func ParseImage(filename string, raw []byte, engine OCREngine) (domain.ParsedDocument, error) {
	if engine == nil {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, filename+": image files require OCR")
	}
	mime := imageMIME(raw)
	if mime == "" {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, filename+": not a PNG or JPEG image")
	}
	if len(raw) > maxOCRImageBytes {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, filename+": image too large for OCR")
	}
	text, err := engine.Recognize(OCRImage{MIME: mime, Data: raw})
	if err != nil {
		return domain.ParsedDocument{}, domain.WrapError(domain.ErrKindParse, filename+": OCR failed", err)
	}
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	if text == "" {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, filename+": OCR recognized no text")
	}
	title := fallbackTitle(filename)
	return domain.ParsedDocument{
		Title:   title,
		Summary: extractSummary(text, title),
		Sections: []domain.DocumentSection{{
			SectionID: "body",
			Heading:   title,
			Anchor:    "body",
			Order:     0,
			LineStart: 1,
			LineEnd:   strings.Count(text, "\n") + 1,
			Body:      text,
		}},
		NormalizedText: text,
		ParseWarnings:  []string{"text recognized by OCR"},
	}, nil
}
