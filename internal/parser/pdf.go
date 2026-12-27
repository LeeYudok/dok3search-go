package parser

import (
	"bytes"
	"compress/zlib"
	"encoding/hex"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

const maxPDFStreamBytes = 32 << 20 // 32 MiB decompressed stream cap.

var (
	rePDFObjHeader  = regexp.MustCompile(`(\d+)\s+(\d+)\s+obj\b`)
	rePDFRef        = regexp.MustCompile(`(\d+)\s+\d+\s+R\b`)
	rePDFContents   = regexp.MustCompile(`/Contents\s+(?:(\d+)\s+\d+\s+R|\[([^\]]+)\])`)
	rePDFTypePage   = regexp.MustCompile(`/Type\s*/Page\b`)
	rePDFTypePages  = regexp.MustCompile(`/Type\s*/Pages\b`)
	rePDFBFCharBlk  = regexp.MustCompile(`(?s)beginbfchar\s*(.*?)\s*endbfchar`)
	rePDFBFRangeBlk = regexp.MustCompile(`(?s)beginbfrange\s*(.*?)\s*endbfrange`)
	rePDFHexPair    = regexp.MustCompile(`<([0-9A-Fa-f]+)>\s*<([0-9A-Fa-f]+)>`)
	rePDFHexTriple  = regexp.MustCompile(`<([0-9A-Fa-f]+)>\s*<([0-9A-Fa-f]+)>\s*<([0-9A-Fa-f]+)>`)
)

type pdfObject struct {
	id         int
	dict       string
	stream     []byte
	hasStream  bool
	isFlate    bool
	isPage     bool
	contentIDs []int
}

// ParsePDF extracts per-page text from PDF files in pure Go without external dependencies.
// Supports uncompressed and FlateDecode streams, BT/ET text operators (Tj, TJ, ', ", Td, TD, Tm, T*),
// literal strings with escapes/octal, UTF-16BE hex strings, and embedded ToUnicode CMaps.
func ParsePDF(filename string, raw []byte) (domain.ParsedDocument, error) {
	return parsePDF(filename, raw, nil, 0)
}

// parsePDF is ParsePDF with optional OCR: when engine is set, pages without
// extractable text have their page image recognized, up to ocrMaxPages.
func parsePDF(filename string, raw []byte, engine OCREngine, ocrMaxPages int) (domain.ParsedDocument, error) {
	objs, pageObjIDs, pageTexts, err := extractPDFPages(filename, raw)
	if err != nil {
		return domain.ParsedDocument{}, err
	}

	warnings := []string{"PDF layout, tables, and embedded images are flattened to plain text"}
	// Without a page tree there is no page image to recognize.
	if engine != nil && len(pageObjIDs) > 0 {
		warnings = append(warnings, ocrPDFPages(objs, pageObjIDs, pageTexts, engine, ocrMaxPages)...)
	}
	var sections []domain.DocumentSection
	var allLines []string
	emptyPages := 0

	for i, text := range pageTexts {
		pageNum := i + 1
		if text == "" {
			emptyPages++
			continue
		}
		heading := fmt.Sprintf("Page %d", pageNum)
		start := len(allLines) + 1
		allLines = append(allLines, "## "+heading)
		for _, line := range strings.Split(text, "\n") {
			allLines = append(allLines, strings.TrimRight(line, " \t"))
		}
		end := len(allLines)
		anchor := fmt.Sprintf("page-%d", pageNum)
		sections = append(sections, domain.DocumentSection{
			SectionID: anchor,
			Heading:   heading,
			Anchor:    anchor,
			Order:     len(sections),
			LineStart: start,
			LineEnd:   end,
			Body:      text,
		})
	}

	if emptyPages > 0 {
		warnings = append(warnings, fmt.Sprintf("%d page(s) yielded no extractable text (possibly scanned images)", emptyPages))
	}
	if len(sections) == 0 {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, filename+": pdf contains no extractable text")
	}

	title := fallbackTitle(filename)
	norm := strings.Join(allLines, "\n")
	return domain.ParsedDocument{
		Title:          title,
		Summary:        extractSummary(norm, title),
		Sections:       sections,
		NormalizedText: norm,
		ParseWarnings:  warnings,
	}, nil
}

// extractPDFPages returns the PDF's objects, its page object IDs and the text of
// each page ("" when a page has none). Without a page tree the IDs are empty and
// the texts come from every content stream in object ID order.
func extractPDFPages(filename string, raw []byte) (map[int]*pdfObject, []int, []string, error) {
	if !bytes.Contains(raw[:min(len(raw), 1024)], []byte("%PDF-")) {
		return nil, nil, nil, domain.NewError(domain.ErrKindParse, filename+": invalid pdf header")
	}

	objs := parsePDFObjects(raw)
	if len(objs) == 0 {
		return nil, nil, nil, domain.NewError(domain.ErrKindParse, filename+": pdf has no objects")
	}

	// Collect ToUnicode CMap mappings from all decoded streams.
	cmap := make(map[uint32]string)
	decodedStreams := make(map[int][]byte)
	for id, obj := range objs {
		if !obj.hasStream {
			continue
		}
		dec := decodePDFStream(obj)
		if len(dec) == 0 {
			continue
		}
		decodedStreams[id] = dec
		if bytes.Contains(dec, []byte("beginbfchar")) || bytes.Contains(dec, []byte("beginbfrange")) {
			parseToUnicodeCMap(string(dec), cmap)
		}
	}

	// Order pages deterministically by object ID.
	var pageObjIDs []int
	for id, obj := range objs {
		if obj.isPage && len(obj.contentIDs) > 0 {
			pageObjIDs = append(pageObjIDs, id)
		}
	}
	sort.Ints(pageObjIDs)

	var pageTexts []string
	if len(pageObjIDs) > 0 {
		for _, pid := range pageObjIDs {
			var pageBuf strings.Builder
			for _, cid := range objs[pid].contentIDs {
				if stream := decodedStreams[cid]; len(stream) > 0 {
					t := extractPDFContentText(stream, cmap)
					if t != "" {
						if pageBuf.Len() > 0 {
							pageBuf.WriteByte('\n')
						}
						pageBuf.WriteString(t)
					}
				}
			}
			pageTexts = append(pageTexts, strings.TrimSpace(pageBuf.String()))
		}
	} else {
		// Fallback: scan all decoded streams containing BT/ET text blocks in object ID order.
		var streamIDs []int
		for id := range decodedStreams {
			streamIDs = append(streamIDs, id)
		}
		sort.Ints(streamIDs)
		for _, id := range streamIDs {
			dec := decodedStreams[id]
			if bytes.Contains(dec, []byte("BT")) && (bytes.Contains(dec, []byte("Tj")) || bytes.Contains(dec, []byte("TJ"))) {
				if t := strings.TrimSpace(extractPDFContentText(dec, cmap)); t != "" {
					pageTexts = append(pageTexts, t)
				}
			}
		}
	}

	return objs, pageObjIDs, pageTexts, nil
}

func parsePDFObjects(raw []byte) map[int]*pdfObject {
	objs := make(map[int]*pdfObject)
	matches := rePDFObjHeader.FindAllSubmatchIndex(raw, -1)
	for idx, m := range matches {
		id, err := strconv.Atoi(string(raw[m[2]:m[3]]))
		if err != nil {
			continue
		}
		bodyStart := m[1]
		bodyEnd := len(raw)
		if idx+1 < len(matches) {
			bodyEnd = matches[idx+1][0]
		}
		chunk := raw[bodyStart:bodyEnd]
		if endObj := bytes.Index(chunk, []byte("endobj")); endObj >= 0 {
			chunk = chunk[:endObj]
		}

		obj := &pdfObject{id: id}
		streamIdx := bytes.Index(chunk, []byte("stream"))
		if streamIdx >= 0 {
			obj.dict = string(chunk[:streamIdx])
			sStart := streamIdx + len("stream")
			if sStart < len(chunk) && chunk[sStart] == '\r' {
				sStart++
			}
			if sStart < len(chunk) && chunk[sStart] == '\n' {
				sStart++
			}
			sEnd := bytes.LastIndex(chunk[sStart:], []byte("endstream"))
			if sEnd >= 0 {
				obj.stream = bytes.TrimRight(chunk[sStart:sStart+sEnd], "\r\n")
				obj.hasStream = true
				obj.isFlate = strings.Contains(obj.dict, "/FlateDecode") || strings.Contains(obj.dict, "/Fl")
			}
		} else {
			obj.dict = string(chunk)
		}

		if rePDFTypePage.MatchString(obj.dict) && !rePDFTypePages.MatchString(obj.dict) {
			obj.isPage = true
			if cm := rePDFContents.FindStringSubmatch(obj.dict); len(cm) >= 3 {
				if cm[1] != "" {
					if cid, err := strconv.Atoi(cm[1]); err == nil {
						obj.contentIDs = append(obj.contentIDs, cid)
					}
				} else if cm[2] != "" {
					for _, rm := range rePDFRef.FindAllStringSubmatch(cm[2], -1) {
						if cid, err := strconv.Atoi(rm[1]); err == nil {
							obj.contentIDs = append(obj.contentIDs, cid)
						}
					}
				}
			}
		}
		objs[id] = obj
	}
	return objs
}

func decodePDFStream(obj *pdfObject) []byte {
	if !obj.hasStream || len(obj.stream) == 0 {
		return nil
	}
	if !obj.isFlate {
		if len(obj.stream) > maxPDFStreamBytes {
			return obj.stream[:maxPDFStreamBytes]
		}
		return obj.stream
	}
	zr, err := zlib.NewReader(bytes.NewReader(obj.stream))
	if err != nil {
		return nil
	}
	defer zr.Close()
	out, err := io.ReadAll(io.LimitReader(zr, maxPDFStreamBytes))
	if err != nil && len(out) == 0 {
		return nil
	}
	return out
}

func parseToUnicodeCMap(src string, cmap map[uint32]string) {
	for _, blk := range rePDFBFCharBlk.FindAllStringSubmatch(src, -1) {
		for _, m := range rePDFHexPair.FindAllStringSubmatch(blk[1], -1) {
			code, err := strconv.ParseUint(m[1], 16, 32)
			if err != nil {
				continue
			}
			if decoded := decodeHexUTF16BE(m[2]); decoded != "" {
				cmap[uint32(code)] = decoded
			}
		}
	}
	for _, blk := range rePDFBFRangeBlk.FindAllStringSubmatch(src, -1) {
		for _, m := range rePDFHexTriple.FindAllStringSubmatch(blk[1], -1) {
			lo, err1 := strconv.ParseUint(m[1], 16, 32)
			hi, err2 := strconv.ParseUint(m[2], 16, 32)
			dst, err3 := strconv.ParseUint(m[3], 16, 32)
			if err1 != nil || err2 != nil || err3 != nil || hi < lo || hi-lo > 4096 {
				continue
			}
			for c := lo; c <= hi; c++ {
				r := rune(dst + (c - lo))
				cmap[uint32(c)] = string(r)
			}
		}
	}
}

func decodeHexUTF16BE(hexStr string) string {
	if len(hexStr)%2 != 0 {
		hexStr += "0"
	}
	b, err := hex.DecodeString(hexStr)
	if err != nil || len(b) == 0 {
		return ""
	}
	if len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF {
		b = b[2:]
	}
	if len(b)%2 == 0 && len(b) >= 2 {
		u16 := make([]uint16, len(b)/2)
		for i := range u16 {
			u16[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
		}
		return string(utf16.Decode(u16))
	}
	return string(b)
}

func extractPDFContentText(stream []byte, cmap map[uint32]string) string {
	var out strings.Builder
	inBT := false
	n := len(stream)
	i := 0
	var operands []string

	appendText := func(s string) {
		if s == "" {
			return
		}
		out.WriteString(s)
	}

	for i < n {
		b := stream[i]
		if b <= ' ' {
			i++
			continue
		}
		if b == '%' {
			for i < n && stream[i] != '\n' && stream[i] != '\r' {
				i++
			}
			continue
		}
		if b == '(' {
			lit, next := readPDFLiteralString(stream, i)
			operands = append(operands, "S:"+lit)
			i = next
			continue
		}
		if b == '<' {
			if i+1 < n && stream[i+1] == '<' {
				i += 2
				continue
			}
			hexText, next := readPDFHexString(stream, i, cmap)
			operands = append(operands, "S:"+hexText)
			i = next
			continue
		}
		if b == '[' {
			arr, next := readPDFTextArray(stream, i, cmap)
			operands = append(operands, "A:"+arr)
			i = next
			continue
		}
		if b == '>' && i+1 < n && stream[i+1] == '>' {
			i += 2
			continue
		}
		// Read token (number, name, or operator).
		start := i
		for i < n && stream[i] > ' ' && !isPDFDelimiter(stream[i]) {
			i++
		}
		if i == start {
			i++
			continue
		}
		tok := string(stream[start:i])
		switch tok {
		case "BT":
			inBT = true
			operands = operands[:0]
		case "ET":
			if inBT && out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
				out.WriteByte('\n')
			}
			inBT = false
			operands = operands[:0]
		case "T*":
			if inBT {
				out.WriteByte('\n')
			}
			operands = operands[:0]
		case "Td", "TD":
			if inBT && len(operands) >= 2 {
				if ty, err := strconv.ParseFloat(operands[len(operands)-1], 64); err == nil && ty != 0 {
					out.WriteByte('\n')
				} else if tx, err := strconv.ParseFloat(operands[len(operands)-2], 64); err == nil && tx > 2 {
					out.WriteByte(' ')
				}
			}
			operands = operands[:0]
		case "Tm":
			if inBT && out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
				out.WriteByte('\n')
			}
			operands = operands[:0]
		case "Tj", "'", "\"":
			if inBT {
				if tok == "'" || tok == "\"" {
					out.WriteByte('\n')
				}
				for _, op := range operands {
					if s, ok := strings.CutPrefix(op, "S:"); ok {
						appendText(s)
					}
				}
			}
			operands = operands[:0]
		case "TJ":
			if inBT {
				for _, op := range operands {
					if s, ok := strings.CutPrefix(op, "A:"); ok {
						appendText(s)
					}
				}
			}
			operands = operands[:0]
		default:
			if isPDFOperator(tok) {
				operands = operands[:0]
			} else {
				operands = append(operands, tok)
			}
		}
	}
	return collapseSpaces(out.String())
}

func isPDFDelimiter(b byte) bool {
	return b == '(' || b == ')' || b == '<' || b == '>' || b == '[' || b == ']' || b == '{' || b == '}' || b == '/' || b == '%'
}

func isPDFOperator(tok string) bool {
	if tok == "" || tok[0] == '/' || (tok[0] >= '0' && tok[0] <= '9') || tok[0] == '-' || tok[0] == '+' || tok[0] == '.' {
		return false
	}
	return true
}

func readPDFLiteralString(stream []byte, start int) (string, int) {
	var b bytes.Buffer
	depth := 0
	i := start
	for i < len(stream) {
		ch := stream[i]
		if ch == '\\' && i+1 < len(stream) {
			i++
			esc := stream[i]
			switch esc {
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case '(', ')', '\\':
				b.WriteByte(esc)
			default:
				if esc >= '0' && esc <= '7' {
					val := int(esc - '0')
					for k := 0; k < 2 && i+1 < len(stream) && stream[i+1] >= '0' && stream[i+1] <= '7'; k++ {
						i++
						val = val*8 + int(stream[i]-'0')
					}
					b.WriteByte(byte(val & 0xff))
				} else {
					b.WriteByte(esc)
				}
			}
			i++
			continue
		}
		if ch == '(' {
			if depth > 0 {
				b.WriteByte('(')
			}
			depth++
			i++
			continue
		}
		if ch == ')' {
			depth--
			i++
			if depth == 0 {
				break
			}
			b.WriteByte(')')
			continue
		}
		b.WriteByte(ch)
		i++
	}
	raw := b.Bytes()
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		return decodeHexUTF16BE(hex.EncodeToString(raw)), i
	}
	return string(raw), i
}

func readPDFHexString(stream []byte, start int, cmap map[uint32]string) (string, int) {
	end := bytes.IndexByte(stream[start+1:], '>')
	if end < 0 {
		return "", len(stream)
	}
	rawHex := strings.Map(func(r rune) rune {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') {
			return r
		}
		return -1
	}, string(stream[start+1:start+1+end]))
	next := start + 1 + end + 1

	if len(rawHex) == 0 {
		return "", next
	}
	if len(rawHex)%2 != 0 {
		rawHex += "0"
	}
	decoded, err := hex.DecodeString(rawHex)
	if err != nil {
		return "", next
	}
	if len(decoded) >= 2 && decoded[0] == 0xFE && decoded[1] == 0xFF {
		return decodeHexUTF16BE(rawHex), next
	}
	if len(cmap) > 0 {
		var sb strings.Builder
		if len(decoded)%2 == 0 {
			matched := false
			for j := 0; j < len(decoded); j += 2 {
				code := uint32(decoded[j])<<8 | uint32(decoded[j+1])
				if s, ok := cmap[code]; ok {
					sb.WriteString(s)
					matched = true
				}
			}
			if matched {
				return sb.String(), next
			}
		}
		sb.Reset()
		matched := false
		for _, bt := range decoded {
			if s, ok := cmap[uint32(bt)]; ok {
				sb.WriteString(s)
				matched = true
			}
		}
		if matched {
			return sb.String(), next
		}
	}
	return string(decoded), next
}

func readPDFTextArray(stream []byte, start int, cmap map[uint32]string) (string, int) {
	var out strings.Builder
	i := start + 1
	for i < len(stream) {
		ch := stream[i]
		if ch == ']' {
			return out.String(), i + 1
		}
		if ch <= ' ' {
			i++
			continue
		}
		if ch == '(' {
			s, next := readPDFLiteralString(stream, i)
			out.WriteString(s)
			i = next
			continue
		}
		if ch == '<' {
			s, next := readPDFHexString(stream, i, cmap)
			out.WriteString(s)
			i = next
			continue
		}
		numStart := i
		for i < len(stream) && stream[i] > ' ' && stream[i] != ']' && stream[i] != '(' && stream[i] != '<' {
			i++
		}
		if num, err := strconv.ParseFloat(string(stream[numStart:i]), 64); err == nil && num < -150 {
			out.WriteByte(' ')
		}
	}
	return out.String(), i
}
