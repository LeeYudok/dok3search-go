package index

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

var indexMagicV3 = [8]byte{'D', 'O', 'K', '3', 'I', 'D', 'X', 3}

const (
	segmentFileName = "index.dok3"
	// Header: 112 fixed bytes, fieldCount float64 average field lengths, then
	// fieldCount 24-byte field metas (368 bytes for schema v5's 8 fields).
	segAvgFieldLenOff = 112
	segFieldMetaOff   = segAvgFieldLenOff + fieldCount*8
	segHeaderSize     = segFieldMetaOff + fieldCount*24
	dictEntrySize     = 16
	bodySegBlockSize  = 16
)

type fieldSegMeta struct {
	dictOff   uint32
	dictCount uint32
	termOff   uint32
	termLen   uint32
	postOff   uint32
	postLen   uint32
}

type docBodyContent struct {
	Body     string
	Sections []StoredSection
}

// checkSegmentFile compares the file with its CRC32 footer. It reads through a
// small buffer: checking the mapped file would leave all of it in the
// process's resident memory.
func checkSegmentFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return domain.WrapError(domain.ErrKindIndex, "open index segment", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return domain.WrapError(domain.ErrKindIndex, "stat index segment", err)
	}
	if info.Size() < segHeaderSize+4 {
		return domain.NewError(domain.ErrKindIndex, "index segment truncated")
	}
	sum := crc32.NewIEEE()
	if _, err := io.CopyBuffer(sum, io.LimitReader(f, info.Size()-4), make([]byte, 1<<20)); err != nil {
		return domain.WrapError(domain.ErrKindIndex, "read index segment", err)
	}
	var want [4]byte
	if _, err := io.ReadFull(f, want[:]); err != nil {
		return domain.WrapError(domain.ErrKindIndex, "read index segment", err)
	}
	if sum.Sum32() != binary.LittleEndian.Uint32(want[:]) {
		return domain.NewError(domain.ErrKindIndex, "index segment CRC32 checksum mismatch")
	}
	return nil
}

// openSegmentBytes reads a segment whose checksum is already verified.
func openSegmentBytes(raw []byte, unmap func() error, eng *analyzer.Engine) (*segment, error) {
	if len(raw) < segHeaderSize+4 {
		return nil, domain.NewError(domain.ErrKindIndex, "index segment truncated")
	}
	if !bytes.Equal(raw[:8], indexMagicV3[:]) {
		return nil, domain.NewError(domain.ErrKindIndex, "invalid index segment magic")
	}

	dataLen := uint64(len(raw) - 4)
	checkRange := func(off, length uint32) bool {
		return uint64(off)+uint64(length) <= dataLen
	}

	schemaVer := binary.LittleEndian.Uint32(raw[8:12])
	docCount := binary.LittleEndian.Uint32(raw[16:20])
	bodyBlockCount := binary.LittleEndian.Uint32(raw[20:24])
	analyzerVer := binary.LittleEndian.Uint64(raw[24:32])
	epoch := binary.LittleEndian.Uint64(raw[32:40])
	seq := binary.LittleEndian.Uint64(raw[40:48])

	if schemaVer != SchemaVersion {
		return nil, domain.NewError(domain.ErrKindIndex, fmt.Sprintf("incompatible index schema version %d (expected %d)", schemaVer, SchemaVersion))
	}
	if eng != nil && analyzerVer != eng.Version() {
		return nil, domain.NewError(domain.ErrKindIndex, fmt.Sprintf("incompatible analyzer version %d (expected %d)", analyzerVer, eng.Version()))
	}
	if docCount > 5_000_000 {
		return nil, domain.NewError(domain.ErrKindIndex, "invalid doc count in index segment")
	}

	genIDOff := binary.LittleEndian.Uint32(raw[48:52])
	genIDLen := binary.LittleEndian.Uint32(raw[52:56])
	metaOff := binary.LittleEndian.Uint32(raw[56:60])
	metaLen := binary.LittleEndian.Uint32(raw[60:64])
	bodyTblOff := binary.LittleEndian.Uint32(raw[64:68])
	bodyTblLen := binary.LittleEndian.Uint32(raw[68:72])
	bodyDataOff := binary.LittleEndian.Uint32(raw[72:76])
	bodyDataLen := binary.LittleEndian.Uint32(raw[76:80])
	embedOff := binary.LittleEndian.Uint32(raw[80:84])
	embedLen := binary.LittleEndian.Uint32(raw[84:88])
	fieldLensOff := binary.LittleEndian.Uint32(raw[88:92])
	fieldLensLen := binary.LittleEndian.Uint32(raw[92:96])
	secTblOff := binary.LittleEndian.Uint32(raw[96:100])
	secTblLen := binary.LittleEndian.Uint32(raw[100:104])
	secDataOff := binary.LittleEndian.Uint32(raw[104:108])
	secDataLen := binary.LittleEndian.Uint32(raw[108:112])

	if !checkRange(genIDOff, genIDLen) || !checkRange(metaOff, metaLen) ||
		!checkRange(bodyTblOff, bodyTblLen) || !checkRange(bodyDataOff, bodyDataLen) ||
		!checkRange(embedOff, embedLen) || !checkRange(fieldLensOff, fieldLensLen) ||
		!checkRange(secTblOff, secTblLen) || !checkRange(secDataOff, secDataLen) {
		return nil, domain.NewError(domain.ErrKindIndex, "index segment header section bounds invalid")
	}

	var fields [fieldCount]fieldSegMeta
	for f := range fieldCount {
		base := segFieldMetaOff + f*24
		fm := fieldSegMeta{
			dictOff:   binary.LittleEndian.Uint32(raw[base : base+4]),
			dictCount: binary.LittleEndian.Uint32(raw[base+4 : base+8]),
			termOff:   binary.LittleEndian.Uint32(raw[base+8 : base+12]),
			termLen:   binary.LittleEndian.Uint32(raw[base+12 : base+16]),
			postOff:   binary.LittleEndian.Uint32(raw[base+16 : base+20]),
			postLen:   binary.LittleEndian.Uint32(raw[base+20 : base+24]),
		}
		dictBytesLen := (fm.dictCount + 1) * dictEntrySize
		if !checkRange(fm.dictOff, dictBytesLen) || !checkRange(fm.termOff, fm.termLen) || !checkRange(fm.postOff, fm.postLen) {
			return nil, domain.NewError(domain.ErrKindIndex, "index segment field bounds invalid")
		}
		fields[f] = fm
	}

	genID := string(raw[genIDOff : genIDOff+genIDLen])
	docs, err := decodeMetaSection(raw[metaOff:metaOff+metaLen], int(docCount))
	if err != nil {
		return nil, err
	}

	g := newSegment(docs)
	g.genID, g.epoch, g.seq = genID, epoch, seq
	g.analyzerVersion = analyzerVer
	g.segData, g.unmapFn = raw, unmap
	g.bodyBlockCount = bodyBlockCount
	g.bodyTblOff, g.bodyDataOff = bodyTblOff, bodyDataOff
	g.embedOff, g.fieldLensOff = embedOff, fieldLensOff
	g.secTblOff, g.secDataOff = secTblOff, secDataOff
	g.fields = fields
	if err := g.sumFieldLens(); err != nil {
		return nil, err
	}
	return g, nil
}

func (s *segment) fieldLen(field int, docID uint32) uint32 {
	n := uint32(len(s.docs))
	off := s.fieldLensOff + (uint32(field)*n+docID)*4
	return binary.LittleEndian.Uint32(s.segData[off : off+4])
}

func (s *segment) cosineEmbed(docID uint32, qVec *[analyzer.EmbeddingDim]float32) float32 {
	base := s.embedOff + docID*analyzer.EmbeddingDim
	if int(base)+analyzer.EmbeddingDim > len(s.segData) {
		return 0
	}
	vec := s.segData[base : base+analyzer.EmbeddingDim]
	var dot float32
	for i := range analyzer.EmbeddingDim {
		dot += qVec[i] * float32(int8(vec[i]))
	}
	return dot / 127.0
}

func (s *segment) lookupTerm(field int, term string) (uint32, []byte, bool) {
	fm := s.fields[field]
	if fm.dictCount == 0 || term == "" {
		return 0, nil, false
	}
	data := s.segData
	dictBase := fm.dictOff
	termBase := fm.termOff

	lo := uint32(0)
	hi := fm.dictCount
	for lo < hi {
		mid := lo + (hi-lo)/2
		eOff := dictBase + mid*dictEntrySize
		tOff := binary.LittleEndian.Uint32(data[eOff : eOff+4])
		tLen := binary.LittleEndian.Uint16(data[eOff+4 : eOff+6])
		tBytes := data[termBase+tOff : termBase+tOff+uint32(tLen)]
		cmp := compareBytesString(tBytes, term)
		if cmp == 0 {
			df := binary.LittleEndian.Uint32(data[eOff+8 : eOff+12])
			pOff := binary.LittleEndian.Uint32(data[eOff+12 : eOff+16])
			nextPOff := binary.LittleEndian.Uint32(data[eOff+dictEntrySize+12 : eOff+dictEntrySize+16])
			return df, data[fm.postOff+pOff : fm.postOff+nextPOff], true
		}
		if cmp < 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return 0, nil, false
}

func compareBytesString(b []byte, s string) int {
	minLen := len(b)
	if len(s) < minLen {
		minLen = len(s)
	}
	for i := range minLen {
		if b[i] != s[i] {
			if b[i] < s[i] {
				return -1
			}
			return 1
		}
	}
	if len(b) < len(s) {
		return -1
	}
	if len(b) > len(s) {
		return 1
	}
	return 0
}

func forEachPosting(postBytes []byte, fn func(docID, freq uint32)) {
	var prev uint32
	pos := 0
	n := len(postBytes)
	for pos < n {
		delta, k1 := binary.Uvarint(postBytes[pos:])
		if k1 <= 0 {
			break
		}
		pos += k1
		prev += uint32(delta >> 1)
		if delta&1 == 1 {
			fn(prev, 1)
			continue
		}
		freq, k2 := binary.Uvarint(postBytes[pos:])
		if k2 <= 0 {
			break
		}
		pos += k2
		fn(prev, uint32(freq))
	}
}

// bodyBlockCache remembers the most recently inflated body block during one
// search. Scans that test many consecutive candidates (quoted phrases with no
// free-text terms) otherwise inflate the same 16-document block once per doc.
type bodyBlockCache struct {
	seg   *segment
	block uint32
	valid bool
	raw   []byte
}

func (s *segment) loadDocBodyCached(bc *bodyBlockCache, docID uint32) string {
	if int(docID) >= len(s.docs) || s.bodyBlockCount == 0 {
		return ""
	}
	blockIdx := docID / bodySegBlockSize
	entryIdx := int(docID % bodySegBlockSize)
	if blockIdx >= s.bodyBlockCount {
		return ""
	}
	tblPos := s.bodyTblOff + blockIdx*4
	start := binary.LittleEndian.Uint32(s.segData[tblPos : tblPos+4])
	end := binary.LittleEndian.Uint32(s.segData[tblPos+4 : tblPos+8])
	comp := s.segData[s.bodyDataOff+start : s.bodyDataOff+end]
	if bc == nil {
		body, err := decodeBodyOnlySegEntry(comp, entryIdx)
		if err != nil {
			return ""
		}
		return body
	}
	if !bc.valid || bc.seg != s || bc.block != blockIdx {
		c := getFlateCodec()
		raw, err := c.inflate(comp)
		if err != nil {
			putFlateCodec(c)
			bc.valid = false
			return ""
		}
		bc.raw = append(bc.raw[:0], raw...)
		putFlateCodec(c)
		bc.seg, bc.block = s, blockIdx
		bc.valid = true
	}
	body, err := bodyEntryFromRaw(bc.raw, entryIdx)
	if err != nil {
		return ""
	}
	return body
}

func (s *segment) loadDocSections(docID uint32) []StoredSection {
	if int(docID) >= len(s.docs) {
		return nil
	}
	tblPos := s.secTblOff + docID*4
	if int(tblPos)+8 > len(s.segData) {
		return nil
	}
	start := binary.LittleEndian.Uint32(s.segData[tblPos : tblPos+4])
	end := binary.LittleEndian.Uint32(s.segData[tblPos+4 : tblPos+8])
	if end <= start {
		return nil
	}
	c := getFlateCodec()
	defer putFlateCodec(c)
	raw, err := c.inflate(s.segData[s.secDataOff+start : s.secDataOff+end])
	if err != nil {
		return nil
	}
	r := &segReader{data: raw}
	secLen, err := r.uvarint()
	if err != nil || secLen == 0 || secLen > 1024 {
		return nil
	}
	secs := make([]StoredSection, secLen)
	for si := range int(secLen) {
		if secs[si].SectionID, err = r.str(); err != nil {
			return nil
		}
		if secs[si].Heading, err = r.str(); err != nil {
			return nil
		}
		ls, err := r.uvarint()
		if err != nil {
			return nil
		}
		secs[si].LineStart = int(ls)
		if secs[si].Body, err = r.str(); err != nil {
			return nil
		}
	}
	return secs
}

// encodeDocSections compresses the sections of one document, which a search
// reads for every hit it returns.
func encodeDocSections(secs []StoredSection) ([]byte, error) {
	if len(secs) == 0 {
		return nil, nil
	}
	var w segWriter
	w.uvarint(uint64(len(secs)))
	for _, sec := range secs {
		w.str(sec.SectionID)
		w.str(sec.Heading)
		w.uvarint(uint64(sec.LineStart))
		w.str(sec.Body)
	}
	c := getFlateCodec()
	defer putFlateCodec(c)
	return c.compress(w.buf.Bytes())
}

// encodeMetaSection compresses the document metadata straight into the scratch.
func encodeMetaSection(s *scratch, docs []StoredDoc) (pieces, error) {
	out := newPieceWriter(s)
	fw, err := flate.NewWriter(out, flate.BestSpeed)
	if err != nil {
		return pieces{}, err
	}
	var w segWriter
	w.uvarint(uint64(len(docs)))
	for i := range docs {
		d := &docs[i]
		w.str(d.ID)
		w.str(d.RevisionID)
		w.str(d.SourceID)
		w.str(d.Source)
		w.str(d.Title)
		w.str(d.Summary)
		w.str(d.Category)
		w.boolVal(d.HasTopic)
		if d.HasTopic {
			w.str(d.Topic)
		}
		w.str(d.Tag)
		w.uvarint(uint64(len(d.Tags)))
		for _, t := range d.Tags {
			w.str(t)
		}
		w.str(d.Language)
		w.boolVal(d.HasDate)
		if d.HasDate {
			w.str(d.Date)
		}
		w.boolVal(d.HasSamplePath)
		if d.HasSamplePath {
			w.str(d.SamplePath)
		}
		w.str(d.PathExact)
		w.str(d.Ext)
		w.str(d.AclScope.String())
		w.str(d.SnippetSource)
		w.boolVal(d.HasDefaultSec)
		if d.HasDefaultSec {
			w.str(d.DefaultSectionID)
		}
		w.boolVal(d.HasSections)
		if w.buf.Len() >= pieceSize {
			if _, err := w.buf.WriteTo(fw); err != nil {
				return pieces{}, err
			}
		}
	}
	if _, err := w.buf.WriteTo(fw); err != nil {
		return pieces{}, err
	}
	if err := fw.Close(); err != nil {
		return pieces{}, err
	}
	return out.finish()
}

func decodeMetaSection(comp []byte, expectedDocs int) ([]StoredDoc, error) {
	c := getFlateCodec()
	defer putFlateCodec(c)
	raw, err := c.inflate(comp)
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindIndex, "decompress meta section", err)
	}
	r := &segReader{data: raw}
	cnt, err := r.uvarint()
	if err != nil || int(cnt) != expectedDocs {
		return nil, domain.NewError(domain.ErrKindIndex, "meta section doc count mismatch")
	}
	docs := make([]StoredDoc, expectedDocs)
	for i := range expectedDocs {
		var d StoredDoc
		if d.ID, err = r.str(); err != nil {
			return nil, err
		}
		if d.RevisionID, err = r.str(); err != nil {
			return nil, err
		}
		if d.SourceID, err = r.str(); err != nil {
			return nil, err
		}
		if d.Source, err = r.str(); err != nil {
			return nil, err
		}
		if d.Title, err = r.str(); err != nil {
			return nil, err
		}
		if d.Summary, err = r.str(); err != nil {
			return nil, err
		}
		if d.Category, err = r.str(); err != nil {
			return nil, err
		}
		if d.HasTopic, err = r.boolVal(); err != nil {
			return nil, err
		}
		if d.HasTopic {
			if d.Topic, err = r.str(); err != nil {
				return nil, err
			}
		}
		if d.Tag, err = r.str(); err != nil {
			return nil, err
		}
		tagLen, err := r.uvarint()
		if err != nil {
			return nil, err
		}
		d.Tags = make([]string, tagLen)
		for ti := range int(tagLen) {
			if d.Tags[ti], err = r.str(); err != nil {
				return nil, err
			}
		}
		if d.Language, err = r.str(); err != nil {
			return nil, err
		}
		if d.HasDate, err = r.boolVal(); err != nil {
			return nil, err
		}
		if d.HasDate {
			if d.Date, err = r.str(); err != nil {
				return nil, err
			}
		}
		if d.HasSamplePath, err = r.boolVal(); err != nil {
			return nil, err
		}
		if d.HasSamplePath {
			if d.SamplePath, err = r.str(); err != nil {
				return nil, err
			}
		}
		if d.PathExact, err = r.str(); err != nil {
			return nil, err
		}
		if d.Ext, err = r.str(); err != nil {
			return nil, err
		}
		scopeStr, err := r.str()
		if err != nil {
			return nil, err
		}
		scope, err := domain.ParseAclScope(scopeStr)
		if err != nil {
			return nil, err
		}
		d.AclScope = scope
		if d.SnippetSource, err = r.str(); err != nil {
			return nil, err
		}
		if d.HasDefaultSec, err = r.boolVal(); err != nil {
			return nil, err
		}
		if d.HasDefaultSec {
			if d.DefaultSectionID, err = r.str(); err != nil {
				return nil, err
			}
		}
		if d.HasSections, err = r.boolVal(); err != nil {
			return nil, err
		}
		docs[i] = d
	}
	return docs, nil
}

func encodeBodyOnlySegBlock(bodies []string) ([]byte, error) {
	c := getFlateCodec()
	defer putFlateCodec(c)
	c.scratch.Reset()
	size := binary.MaxVarintLen64
	for _, b := range bodies {
		size += binary.MaxVarintLen64 + len(b)
	}
	c.scratch.Grow(size)
	var tmp [binary.MaxVarintLen64]byte
	k := binary.PutUvarint(tmp[:], uint64(len(bodies)))
	_, _ = c.scratch.Write(tmp[:k])
	for _, b := range bodies {
		k = binary.PutUvarint(tmp[:], uint64(len(b)))
		_, _ = c.scratch.Write(tmp[:k])
		_, _ = c.scratch.WriteString(b)
	}
	return c.compress(c.scratch.Bytes())
}

func decodeBodyOnlySegBlock(comp []byte) ([]string, error) {
	c := getFlateCodec()
	defer putFlateCodec(c)
	raw, err := c.inflate(comp)
	if err != nil {
		return nil, err
	}
	r := &segReader{data: raw}
	cnt, err := r.uvarint()
	if err != nil || cnt > 1024 {
		return nil, domain.NewError(domain.ErrKindIndex, "invalid body block entry count")
	}
	out := make([]string, cnt)
	for i := range int(cnt) {
		b, err := r.str()
		if err != nil {
			return nil, err
		}
		out[i] = b
	}
	return out, nil
}

// decodeBodyOnlySegEntry inflates a body block into pooled scratch memory and
// copies out only the requested entry, instead of materializing all 16 bodies.
func decodeBodyOnlySegEntry(comp []byte, entryIdx int) (string, error) {
	c := getFlateCodec()
	defer putFlateCodec(c)
	raw, err := c.inflate(comp)
	if err != nil {
		return "", err
	}
	return bodyEntryFromRaw(raw, entryIdx)
}

// bodyEntryFromRaw copies one entry out of an inflated body block.
func bodyEntryFromRaw(raw []byte, entryIdx int) (string, error) {
	r := &segReader{data: raw}
	cnt, err := r.uvarint()
	if err != nil || cnt > 1024 {
		return "", domain.NewError(domain.ErrKindIndex, "invalid body block entry count")
	}
	if entryIdx < 0 || uint64(entryIdx) >= cnt {
		return "", domain.NewError(domain.ErrKindIndex, "body block entry out of range")
	}
	for range entryIdx {
		n, err := r.uvarint()
		if err != nil {
			return "", err
		}
		if n > uint64(len(r.data)-r.pos) {
			return "", domain.NewError(domain.ErrKindIndex, "string exceeds index segment bounds")
		}
		r.pos += int(n)
	}
	return r.str()
}

func atomicWriteIndexFile(dst string, write func(io.Writer) error) error {
	tmp := dst + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return domain.WrapError(domain.ErrKindIndex, "create temp index file", err)
	}
	if err := write(f); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return domain.WrapError(domain.ErrKindIndex, "write temp index file", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return domain.WrapError(domain.ErrKindIndex, "sync temp index file", err)
	}
	// Always close file handle before rename (required on Windows).
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return domain.WrapError(domain.ErrKindIndex, "close temp index file", err)
	}
	delays := []time.Duration{5 * time.Millisecond, 10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond}
	var lastErr error
	for i := 0; i <= len(delays); i++ {
		if err := os.Rename(tmp, dst); err == nil {
			return nil
		} else {
			lastErr = err
			if !errors.Is(err, os.ErrPermission) || i == len(delays) {
				break
			}
			time.Sleep(delays[i])
		}
	}
	_ = os.Remove(tmp)
	return domain.WrapError(domain.ErrKindIndex, "rename temp index file", lastErr)
}

type segWriter struct {
	buf bytes.Buffer
}

func (w *segWriter) uvarint(v uint64) {
	var tmp [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(tmp[:], v)
	_, _ = w.buf.Write(tmp[:n])
}

func (w *segWriter) str(s string) {
	w.uvarint(uint64(len(s)))
	_, _ = w.buf.WriteString(s)
}

func (w *segWriter) boolVal(v bool) {
	if v {
		_ = w.buf.WriteByte(1)
	} else {
		_ = w.buf.WriteByte(0)
	}
}

type segReader struct {
	data []byte
	pos  int
}

func (r *segReader) uvarint() (uint64, error) {
	v, n := binary.Uvarint(r.data[r.pos:])
	if n <= 0 {
		return 0, domain.NewError(domain.ErrKindIndex, "corrupt varint in index segment")
	}
	r.pos += n
	return v, nil
}

func (r *segReader) str() (string, error) {
	n, err := r.uvarint()
	if err != nil {
		return "", err
	}
	if n > uint64(len(r.data)-r.pos) {
		return "", domain.NewError(domain.ErrKindIndex, "string exceeds index segment bounds")
	}
	out := string(r.data[r.pos : r.pos+int(n)])
	r.pos += int(n)
	return out, nil
}

func (r *segReader) boolVal() (bool, error) {
	if r.pos >= len(r.data) {
		return false, domain.NewError(domain.ErrKindIndex, "unexpected EOF reading bool")
	}
	b := r.data[r.pos]
	r.pos++
	return b != 0, nil
}
