package index

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// LoadBody fills a document's Body, Markdown and Sections when the caller kept
// them out of memory. It must be safe for concurrent use.
type LoadBody func(doc *domain.Document) error

// runMemory is the memory all build workers together may use for postings
// before they are written out as sorted runs.
const runMemory = 96 << 20

var errTooLarge = domain.NewError(domain.ErrKindIndex, "index segment would exceed the 4 GiB format limit")

func errSegmentTooLarge() error { return errTooLarge }

// BuildSnapshot constructs an immutable in-memory Snapshot. The only possible
// failure is a single document beyond the format limit; the snapshot is then
// empty.
func BuildSnapshot(genID string, epoch, seq uint64, eng *analyzer.Engine, docs []domain.Document) *Snapshot {
	if eng == nil {
		eng = analyzer.NewBuiltinEngine()
	}
	meta := snapshotMeta(genID, epoch, seq)
	segs, err := buildSegments("", meta, eng, docs, nil, runMemory)
	if err == nil {
		if s, err := newSnapshot(meta, eng.Version(), liveParts(segs)); err == nil {
			return s
		}
	}
	s, _ := newSnapshot(meta, eng.Version(), nil)
	return s
}

func snapshotMeta(genID string, epoch, seq uint64) domain.SearchSnapshotMeta {
	return domain.SearchSnapshotMeta{
		GenerationID:          genID,
		Epoch:                 epoch,
		SchemaVersion:         SchemaVersion,
		AclPolicyVersion:      1,
		AppliedChangeSequence: seq,
		ReaderState:           domain.ReaderReady,
	}
}

// maxSegmentDocs bounds one segment, so a large corpus is built in steps and
// stays below the 4 GiB format limit. Tests lower it.
var maxSegmentDocs = 200_000

// buildSegments indexes docs into as many segments as they need. With a dir
// the segments are files there and bodies are read through load (nil when docs
// already carry them) 16 documents at a time; intermediate data goes to a
// temporary file, so memory use depends on the vocabulary and the stored
// metadata, not on the size of the corpus.
func buildSegments(dir string, meta domain.SearchSnapshotMeta, eng *analyzer.Engine, docs []domain.Document, load LoadBody, memory int) ([]*segment, error) {
	sorted := make([]domain.Document, len(docs))
	copy(sorted, docs)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	var out []*segment
	var build func(docs []domain.Document) error
	build = func(docs []domain.Document) error {
		if len(docs) <= maxSegmentDocs {
			name := segmentFileName
			if len(out) > 0 {
				name = fmt.Sprintf("index-%d.dok3", len(out))
			}
			g, err := buildSegment(dir, name, meta, eng, docs, load, memory)
			if err == nil {
				out = append(out, g)
				return nil
			}
			if !errors.Is(err, errTooLarge) || len(docs) < 2 {
				return err
			}
		}
		if err := build(docs[:len(docs)/2]); err != nil {
			return err
		}
		return build(docs[len(docs)/2:])
	}
	if len(sorted) == 0 {
		return nil, nil
	}
	if err := build(sorted); err != nil {
		closeSegments(out)
		return nil, err
	}
	return out, nil
}

// closeSegments unmaps segments that no snapshot took.
func closeSegments(segs []*segment) {
	for _, g := range segs {
		if g.unmapFn != nil {
			_ = g.unmapFn()
		}
	}
}

func liveParts(segs []*segment) []partSpec {
	out := make([]partSpec, len(segs))
	for i, g := range segs {
		out[i] = partSpec{seg: g}
	}
	return out
}

type builder struct {
	eng       *analyzer.Engine
	src       []domain.Document // sorted by ID; may lack bodies
	load      LoadBody
	scratch   *scratch
	docs      []StoredDoc
	embed     []byte
	fieldLens []byte
	secLens   []uint32
	secs      []span // per document chunk
	bodies    []span // per body block (the same 16 documents)
}

// workerShard is the state of one build worker.
type workerShard struct {
	fields         [fieldCount]fieldAccum
	runs           [fieldCount][]pieces
	tagBuf, symBuf strings.Builder
	identBuf       []byte
}

// writeRuns moves the shard's collected postings to the scratch.
func (sh *workerShard) writeRuns(s *scratch) error {
	for f := range fieldCount {
		if sh.fields[f].numHits == 0 {
			continue
		}
		w := newPieceWriter(s)
		if err := sh.fields[f].writeRun(w); err != nil {
			return err
		}
		run, err := w.finish()
		if err != nil {
			return err
		}
		sh.runs[f] = append(sh.runs[f], run)
	}
	return nil
}

func (sh *workerShard) memory() int {
	total := 0
	for f := range fieldCount {
		total += sh.fields[f].memory()
	}
	return total
}

// analyzeDoc indexes document i into sh and returns its body and sections.
func (b *builder) analyzeDoc(sh *workerShard, i int, doc *domain.Document) (string, []StoredSection) {
	eng := b.eng
	docID := uint32(i)
	tagBuf, symBuf := &sh.tagBuf, &sh.symBuf
	identBuf := sh.identBuf
	pathExact := ""
	if doc.SamplePath != nil && *doc.SamplePath != "" {
		pathExact = normalizePath(*doc.SamplePath)
	} else if doc.SourceURI != "" {
		pathExact = normalizePath(strings.TrimPrefix(doc.SourceURI, "file:///"))
	}

	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(pathExact), "."))
	storedSections := buildStoredSections(doc.Sections)
	var cands []analyzer.SectionCandidate
	if len(storedSections) > 0 {
		cands = make([]analyzer.SectionCandidate, len(storedSections))
		for si, s := range storedSections {
			cands[si] = analyzer.SectionCandidate{
				SectionID: s.SectionID,
				Heading:   s.Heading,
				Body:      s.Body,
			}
		}
	}
	defSec, hasDefSec := analyzer.SelectMatchedSectionID(eng, "", cands)

	bodyText := effectiveBody(doc)
	snippetSrc := buildSnippetSource(doc, bodyText)

	sd := StoredDoc{
		ID:               doc.ID,
		RevisionID:       doc.RevisionID,
		SourceID:         doc.SourceID,
		Source:           doc.Source,
		Title:            doc.Title,
		Summary:          doc.Summary,
		Category:         doc.Category,
		Tag:              doc.Tag,
		Tags:             cloneStrings(doc.Tags),
		Language:         doc.Language,
		PathExact:        pathExact,
		Ext:              ext,
		AclScope:         doc.AclScope,
		SnippetSource:    snippetSrc,
		DefaultSectionID: defSec,
		HasDefaultSec:    hasDefSec,
		HasSections:      len(storedSections) > 0,
	}
	if doc.Topic != nil {
		sd.Topic = *doc.Topic
		sd.HasTopic = true
	}
	if doc.Date != nil {
		sd.Date = *doc.Date
		sd.HasDate = true
	}
	if doc.SamplePath != nil {
		sd.SamplePath = *doc.SamplePath
		sd.HasSamplePath = true
	}
	b.docs[i] = sd

	// Quantize 128-dim unit embedding to int8 (128 bytes/doc).
	vec := eng.EmbedText(sd.EmbeddingText())
	eb := b.embed[i*analyzer.EmbeddingDim : (i+1)*analyzer.EmbeddingDim]
	for d := range analyzer.EmbeddingDim {
		q := int(math.Round(float64(vec[d]) * 127.0))
		if q > 127 {
			q = 127
		} else if q < -127 {
			q = -127
		}
		eb[d] = byte(int8(q))
	}

	endField := func(field int) {
		if l := sh.fields[field].endDoc(docID); l > 0 {
			binary.LittleEndian.PutUint32(b.fieldLens[(field*len(b.docs)+i)*4:], l)
		}
	}
	analyzeField := func(field int, text string) {
		fa := &sh.fields[field]
		eng.ForEachTerm(text, true, fa.addString)
		endField(field)
	}

	analyzeField(fieldTitle, doc.Title)
	if chosung := analyzer.ExtractChosung(doc.Title); chosung != "" {
		fa := &sh.fields[fieldTitleChosung]
		for _, c := range strings.Fields(chosung) {
			fa.addString(c)
		}
		endField(fieldTitleChosung)
	}
	analyzeField(fieldSummary, doc.Summary)

	tagBuf.Reset()
	if doc.Tag != "" {
		tagBuf.WriteString(doc.Tag)
		tagBuf.WriteByte(' ')
	}
	for _, t := range doc.Tags {
		tagBuf.WriteString(t)
		tagBuf.WriteByte(' ')
	}
	for _, kw := range doc.Keywords {
		tagBuf.WriteString(kw)
		tagBuf.WriteByte(' ')
	}
	analyzeField(fieldTagsText, tagBuf.String())

	symBuf.Reset()
	for _, sec := range doc.Sections {
		symBuf.WriteString(sec.Heading)
		symBuf.WriteByte(' ')
	}
	analyzeField(fieldSymbols, symBuf.String())

	if pathExact != "" {
		analyzeField(fieldPathText, pathExact)
	}

	analyzeField(fieldBody, bodyText)
	// Only the first maxBodyNgrams grams are indexed, so stop generating there.
	analyzer.ForEachCharNgram(bodyText, maxBodyNgrams, sh.fields[fieldBodyNgram].addBytes)
	endField(fieldBodyNgram)

	identField := &sh.fields[fieldIdent]
	forEachIdentToken(bodyText, func(tok string) {
		identBuf = appendLowerASCII(identBuf[:0], tok)
		identField.addBytes(identBuf)
	})
	endField(fieldIdent)
	sh.identBuf = identBuf
	sh.fields[fieldWords].addWords(docID, bodyText, quickText(&sd))
	return bodyText, storedSections
}

// analyzeChunk indexes the documents of one body block.
func (b *builder) analyzeChunk(sh *workerShard, block int) error {
	lo := block * bodySegBlockSize
	hi := min(lo+bodySegBlockSize, len(b.src))
	bodies := make([]string, 0, bodySegBlockSize)
	var secs []byte
	for i := lo; i < hi; i++ {
		doc := b.src[i]
		if b.load != nil {
			if err := b.load(&doc); err != nil {
				return err
			}
		}
		body, sections := b.analyzeDoc(sh, i, &doc)
		bodies = append(bodies, body)
		enc, err := encodeDocSections(sections)
		if err != nil {
			return domain.WrapError(domain.ErrKindIndex, "compress index sections", err)
		}
		b.secLens[i] = uint32(len(enc))
		secs = append(secs, enc...)
	}
	comp, err := encodeBodyOnlySegBlock(bodies)
	if err != nil {
		return domain.WrapError(domain.ErrKindIndex, "compress index body block", err)
	}
	if b.bodies[block], err = b.scratch.append(comp); err != nil {
		return err
	}
	b.secs[block], err = b.scratch.append(secs)
	return err
}

// parallel runs fn(worker, job) for every job and stops at the first error.
func parallel(workers, jobs int, fn func(worker, job int) error) error {
	var next atomic.Int64
	var failed atomic.Bool
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for !failed.Load() {
				j := int(next.Add(1)) - 1
				if j >= jobs {
					return
				}
				if err := fn(w, j); err != nil {
					errs[w] = err
					failed.Store(true)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// buildSegment indexes docs, sorted by ID, into one segment.
func buildSegment(dir, name string, snapMeta domain.SearchSnapshotMeta, eng *analyzer.Engine, sorted []domain.Document, load LoadBody, memory int) (*segment, error) {
	n := len(sorted)
	blocks := (n + bodySegBlockSize - 1) / bodySegBlockSize

	s := &scratch{}
	if dir != "" {
		var err error
		if s, err = newFileScratch(dir); err != nil {
			return nil, err
		}
	}
	defer s.close()
	b := &builder{
		eng: eng, src: sorted, load: load, scratch: s,
		docs:      make([]StoredDoc, n),
		embed:     make([]byte, n*analyzer.EmbeddingDim),
		fieldLens: make([]byte, fieldCount*n*4),
		secLens:   make([]uint32, n),
		secs:      make([]span, blocks),
		bodies:    make([]span, blocks),
	}

	workers := 1
	if n >= 64 {
		workers = max(1, min(runtime.GOMAXPROCS(0), n/32))
	}
	shards := make([]workerShard, workers)
	for w := range workers {
		for f := range fieldCount {
			shards[w].fields[f] = newFieldAccum(f)
		}
	}
	// Blocks are handed out in ascending order one at a time: document cost
	// varies widely, and each worker still sees ascending document IDs.
	err := parallel(workers, blocks, func(w, block int) error {
		sh := &shards[w]
		if err := b.analyzeChunk(sh, block); err != nil {
			return err
		}
		if sh.memory() > memory/workers {
			return sh.writeRuns(s)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := parallel(workers, workers, func(_, w int) error { return shards[w].writeRuns(s) }); err != nil {
		return nil, err
	}

	var totals [fieldCount]uint64
	var runs [fieldCount][]pieces
	for f := range fieldCount {
		for w := range workers {
			totals[f] += shards[w].fields[f].totalLen
			runs[f] = append(runs[f], shards[w].runs[f]...)
		}
	}
	clear(shards)

	var fields [fieldCount]builtField
	if err := parallel(workers, fieldCount, func(_, f int) error {
		var err error
		fields[f], err = mergeRuns(s, runs[f], f == fieldWords)
		return err
	}); err != nil {
		return nil, err
	}
	meta, err := encodeMetaSection(s, b.docs)
	if err != nil {
		return nil, err
	}

	g := newSegment(b.docs)
	g.genID, g.epoch, g.seq = snapMeta.GenerationID, snapMeta.Epoch, snapMeta.AppliedChangeSequence
	g.analyzerVersion = eng.Version()
	g.fieldTotals = totals
	if err := b.writeSegment(g, dir, name, meta, &fields); err != nil {
		return nil, err
	}
	return g, nil
}

// writeSegment streams the finished parts into one DOK3IDX3 segment (header,
// sections, CRC32 footer) and points g at it.
func (b *builder) writeSegment(g *segment, dir, name string, meta pieces, fields *[fieldCount]builtField) error {
	offsets := func(count int, size func(i int) int64) ([]byte, int64) {
		tbl := make([]byte, 0, (count+1)*4)
		var at int64
		for i := range count {
			tbl = binary.LittleEndian.AppendUint32(tbl, uint32(at))
			at += size(i)
		}
		return binary.LittleEndian.AppendUint32(tbl, uint32(at)), at
	}
	bodyTbl, bodyLen := offsets(len(b.bodies), func(i int) int64 { return b.bodies[i].n })
	secTbl, secLen := offsets(len(b.secLens), func(i int) int64 { return int64(b.secLens[i]) })

	// Lay the sections out first; every length is known before writing starts.
	type part struct {
		data  []byte
		spans []span
	}
	var parts []part
	at := int64(segHeaderSize)
	place := func(p part, n int64) (uint32, uint32) {
		parts = append(parts, p)
		off := at
		at += n
		return uint32(off), uint32(n)
	}
	bytesPart := func(d []byte) (uint32, uint32) { return place(part{data: d}, int64(len(d))) }
	piecesPart := func(p pieces) (uint32, uint32) { return place(part{spans: p.spans}, p.size) }

	hdr := make([]byte, segHeaderSize)
	put := func(pos int, v uint32) { binary.LittleEndian.PutUint32(hdr[pos:], v) }
	putRange := func(pos int, off, n uint32) { put(pos, off); put(pos+4, n) }
	section := func(pos int, off, n uint32) uint32 { putRange(pos, off, n); return off }

	copy(hdr, indexMagicV3[:])
	put(8, SchemaVersion)
	put(12, 1)
	put(16, uint32(len(b.docs)))
	put(20, uint32(len(b.bodies)))
	binary.LittleEndian.PutUint64(hdr[24:], g.analyzerVersion)
	binary.LittleEndian.PutUint64(hdr[32:], g.epoch)
	binary.LittleEndian.PutUint64(hdr[40:], g.seq)
	off, n := bytesPart([]byte(g.genID))
	putRange(48, off, n)
	off, n = piecesPart(meta)
	putRange(56, off, n)
	g.bodyBlockCount = uint32(len(b.bodies))
	off, n = bytesPart(bodyTbl)
	g.bodyTblOff = section(64, off, n)
	off, n = place(part{spans: b.bodies}, bodyLen)
	g.bodyDataOff = section(72, off, n)
	off, n = bytesPart(b.embed)
	g.embedOff = section(80, off, n)
	off, n = bytesPart(b.fieldLens)
	g.fieldLensOff = section(88, off, n)
	off, n = bytesPart(secTbl)
	g.secTblOff = section(96, off, n)
	off, n = place(part{spans: b.secs}, secLen)
	g.secDataOff = section(104, off, n)
	for f := range fieldCount {
		avg := 0.0
		if n := len(b.docs); n > 0 {
			avg = max(float64(g.fieldTotals[f])/float64(n), 1.0)
		}
		fm := &g.fields[f]
		fm.dictCount = fields[f].dictCount
		fm.dictOff, _ = piecesPart(fields[f].dict)
		fm.termOff, fm.termLen = piecesPart(fields[f].terms)
		fm.postOff, fm.postLen = piecesPart(fields[f].posts)
		binary.LittleEndian.PutUint64(hdr[segAvgFieldLenOff+f*8:], math.Float64bits(avg))
		base := segFieldMetaOff + f*24
		putRange(base, fm.dictOff, fm.dictCount)
		putRange(base+8, fm.termOff, fm.termLen)
		putRange(base+16, fm.postOff, fm.postLen)
	}
	if at > math.MaxUint32 {
		return errSegmentTooLarge()
	}

	write := func(out io.Writer) error {
		sum := crc32.NewIEEE()
		w := io.MultiWriter(out, sum)
		if _, err := w.Write(hdr); err != nil {
			return err
		}
		buf := make([]byte, 256<<10)
		for _, p := range parts {
			if _, err := w.Write(p.data); err != nil {
				return err
			}
			if _, err := io.CopyBuffer(w, &spanReader{s: b.scratch, spans: p.spans}, buf); err != nil {
				return err
			}
		}
		_, err := out.Write(binary.LittleEndian.AppendUint32(nil, sum.Sum32()))
		return err
	}
	if dir == "" {
		seg := &sliceWriter{buf: make([]byte, 0, at+4)}
		if err := write(seg); err != nil {
			return err
		}
		g.segData = seg.buf
		return nil
	}
	dst := filepath.Join(dir, name)
	if err := atomicWriteIndexFile(dst, func(f io.Writer) error {
		w := bufio.NewWriterSize(f, 256<<10)
		if err := write(w); err != nil {
			return err
		}
		return w.Flush()
	}); err != nil {
		return err
	}
	raw, unmap, err := mapFileReadOnly(dst)
	if err != nil {
		return err
	}
	if int64(len(raw)) != at+4 {
		if unmap != nil {
			_ = unmap()
		}
		return domain.NewError(domain.ErrKindIndex, "saved index segment has an unexpected size")
	}
	g.segData, g.unmapFn = raw, unmap
	g.file = filepath.Base(dir) + "/" + name
	return nil
}

type sliceWriter struct{ buf []byte }

func (w *sliceWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	return len(p), nil
}
