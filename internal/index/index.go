package index

import (
	"encoding/binary"
	"hash/crc32"
	"math"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// SchemaVersion matches dok3-index schema v6 (v6 adds the identifier field
// used by ident search). A stored generation with another version is not
// loaded; the server rebuilds it from the document store.
const SchemaVersion uint32 = 6

const (
	fieldTitle = iota
	fieldTitleChosung
	fieldSymbols
	fieldTagsText
	fieldPathText
	fieldSummary
	fieldBody
	fieldBodyNgram
	// fieldIdent holds every whole identifier token of the body (dok3search-rs
	// identifier_exact): maximal runs of ASCII letters, digits, '_' and '$',
	// lower-cased. Only ident search reads it.
	fieldIdent
	fieldCount
)

var fieldWeights = [fieldCount]float64{
	fieldTitle:        4.0,
	fieldTitleChosung: 3.0,
	fieldSymbols:      3.0,
	fieldTagsText:     2.5,
	fieldPathText:     2.0,
	fieldSummary:      1.5,
	fieldBody:         1.0,
	fieldBodyNgram:    0.35,
	fieldIdent:        3.0,
}

// analyzeChunkDocs is the unit of dynamic work distribution during analysis.
const analyzeChunkDocs = 16

// maxBodyNgrams caps indexed body character n-grams per document.
const maxBodyNgrams = 4096

// StoredSection stores bounded section metadata for fast hit section matching.
type StoredSection struct {
	SectionID string
	Heading   string
	LineStart int
	Body      string
}

// StoredDoc holds lightweight metadata needed to render SearchHit and facets without extra I/O.
// Heavy Body and Sections live in flate-compressed lazy blocks inside the flat DOK3IDX2 segment.
type StoredDoc struct {
	ID               string
	RevisionID       string
	SourceID         string
	Source           string
	Title            string
	Summary          string
	Category         string
	Topic            string
	HasTopic         bool
	Tag              string
	Tags             []string
	Language         string
	Date             string
	HasDate          bool
	SamplePath       string
	HasSamplePath    bool
	PathExact        string
	Ext              string
	AclScope         domain.AclScope
	SnippetSource    string
	DefaultSectionID string
	HasDefaultSec    bool
	HasSections      bool
}

type scoreScratch struct {
	scores []float64
	seen   []uint32
	dirty  []uint32
	gen    uint32
}

// Snapshot is an immutable, lock-free searchable index state backed by a Zap-style flat DOK3IDX2 byte segment.
type Snapshot struct {
	Meta            domain.SearchSnapshotMeta
	AnalyzerVersion uint64
	Docs            []StoredDoc
	DocByID         map[string]uint32
	DocsByScope     map[string][]uint32
	DocsByPathExact map[string][]uint32 // exact relative path → docs
	DocsByName      map[string][]uint32 // file name (last path segment) → docs
	DocsBySvcID     map[string][]uint32 // domain.SvcIDOf(file name) → docs
	AvgFieldLen     [fieldCount]float64
	allPublic       bool
	segData         []byte
	unmapFn         func() error
	bodyBlockCount  uint32
	bodyTblOff      uint32
	bodyDataOff     uint32
	embedOff        uint32
	fieldLensOff    uint32
	secTblOff       uint32
	secDataOff      uint32
	fields          [fieldCount]fieldSegMeta
	scratchPool     chan *scoreScratch

	// refs = in-flight readers + (1 while the Index still owns it) - 1, so the
	// zero value means "owned, no readers". It reaches -1 exactly once, when the
	// owner has retired the snapshot and the last reader has left; only then is
	// the mmap released. A retired snapshot refuses new readers.
	refs atomic.Int64
}

// tryAcquire registers a reader unless the snapshot is already released.
func (s *Snapshot) tryAcquire() bool {
	for {
		r := s.refs.Load()
		if r < 0 {
			return false
		}
		if s.refs.CompareAndSwap(r, r+1) {
			return true
		}
	}
}

// release drops one reference (a reader's, or the owner's on retirement) and
// unmaps the segment when none remain.
func (s *Snapshot) release() {
	if s.refs.Add(-1) == -1 {
		_ = s.Close()
	}
}

// Index provides lock-free concurrent search over atomic Snapshots and serialized commits.
type Index struct {
	vectors Vectors // set once before serving

	engine  *analyzer.Engine
	snap    atomic.Pointer[Snapshot]
	writeMu sync.Mutex
	staging map[string]domain.Document
	genID   string
	epoch   uint64
	seq     uint64
}

// NewInMemory creates an empty in-memory Index with the given generation ID and analyzer engine.
func NewInMemory(genID string, eng *analyzer.Engine) *Index {
	if eng == nil {
		eng = analyzer.NewBuiltinEngine()
	}
	if genID == "" {
		genID = "gen-inmemory-000001"
	}
	idx := &Index{
		engine:  eng,
		staging: make(map[string]domain.Document),
		genID:   genID,
		epoch:   1,
	}
	empty := BuildSnapshot(genID, 1, 0, eng, nil)
	idx.snap.Store(empty)
	return idx
}

// Engine returns the index's analyzer engine.
func (idx *Index) Engine() *analyzer.Engine {
	return idx.engine
}

// Snapshot returns the current immutable search snapshot lock-free.
// The caller holds no reference: a file-backed snapshot may be unmapped once
// it is replaced, so use Search/LookupFiles for reads that can race a swap.
func (idx *Index) Snapshot() *Snapshot {
	return idx.snap.Load()
}

// acquire returns the active snapshot with a reader reference held; the caller
// must release it.
func (idx *Index) acquire() *Snapshot {
	for {
		s := idx.snap.Load()
		if s.tryAcquire() {
			return s
		}
	}
}

// SnapshotMeta returns the metadata of the currently active snapshot.
func (idx *Index) SnapshotMeta() domain.SearchSnapshotMeta {
	return idx.snap.Load().Meta
}

// DocCount returns the number of documents in the active snapshot.
func (idx *Index) DocCount() int {
	return len(idx.snap.Load().Docs)
}

// SwapSnapshot atomically replaces the active search snapshot (used by Blue-Green indexmgr).
// The replaced snapshot is retired and unmapped after its last in-flight reader finishes.
func (idx *Index) SwapSnapshot(s *Snapshot) {
	if s != nil {
		idx.swap(s)
	}
}

// Close retires the active snapshot (unmapping it once in-flight searches
// finish) and leaves an empty snapshot in place. Call it before removing the
// index files: Windows cannot delete a file while a view of it is mapped.
func (idx *Index) Close() {
	idx.writeMu.Lock()
	defer idx.writeMu.Unlock()
	idx.swap(BuildSnapshot(idx.genID, idx.epoch, idx.seq, idx.engine, nil))
}

func (idx *Index) swap(s *Snapshot) {
	if old := idx.snap.Swap(s); old != nil && old != s {
		old.release()
	}
	if idx.vectors != nil {
		idx.vectors.Changed()
	}
}

// UpsertDocument stages a document for the next Commit.
func (idx *Index) UpsertDocument(doc domain.Document) {
	idx.writeMu.Lock()
	defer idx.writeMu.Unlock()
	idx.staging[doc.ID] = doc
}

// DeleteDocument removes a document from staging for the next Commit.
func (idx *Index) DeleteDocument(id string) {
	idx.writeMu.Lock()
	defer idx.writeMu.Unlock()
	delete(idx.staging, id)
}

// Commit builds a new immutable Snapshot from staged documents and swaps it atomically.
func (idx *Index) Commit(seq *uint64) *Snapshot {
	idx.writeMu.Lock()
	defer idx.writeMu.Unlock()
	if seq != nil {
		idx.seq = *seq
	} else {
		idx.seq++
	}
	idx.epoch++
	docs := make([]domain.Document, 0, len(idx.staging))
	for _, d := range idx.staging {
		docs = append(docs, d)
	}
	snap := BuildSnapshot(idx.genID, idx.epoch, idx.seq, idx.engine, docs)
	idx.swap(snap)
	return snap
}

type workerShard struct {
	fields [fieldCount]fieldAccum
}

type builtFieldData struct {
	dictBytes []byte
	termBytes []byte
	postBytes []byte
	dictCount uint32
}

// BuildSnapshot constructs a fresh immutable Zap-style DOK3IDX2 Snapshot from a slice of documents using parallel workers.
func BuildSnapshot(genID string, epoch, seq uint64, eng *analyzer.Engine, docs []domain.Document) *Snapshot {
	if eng == nil {
		eng = analyzer.NewBuiltinEngine()
	}
	sorted := make([]domain.Document, len(docs))
	copy(sorted, docs)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].ID < sorted[j].ID
	})

	n := len(sorted)
	storedDocs := make([]StoredDoc, n)
	bodyTexts := make([]string, n)
	secEncoded := make([][]byte, n)
	embedBytes := make([]byte, n*analyzer.EmbeddingDim)
	fieldLensBytes := make([]byte, fieldCount*n*4)

	workers := 1
	if n >= 64 {
		workers = runtime.NumCPU()
		if workers > n/32 {
			workers = n / 32
		}
		if workers < 1 {
			workers = 1
		}
	}

	shards := make([]workerShard, workers)
	for w := range workers {
		for f := range fieldCount {
			shards[w].fields[f] = newFieldAccum()
		}
	}

	analyzeRange := func(wIdx, lo, hi int) {
		sh := &shards[wIdx]
		var tagBuf, symBuf strings.Builder
		var identBuf []byte
		for i := lo; i < hi; i++ {
			doc := &sorted[i]
			docID := uint32(i)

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
			storedDocs[i] = sd
			bodyTexts[i] = bodyText
			secEncoded[i] = encodeDocSectionsRaw(storedSections)

			// Quantize 128-dim unit embedding to int8 (128 bytes/doc).
			vec := eng.EmbedText(storedDocs[i].EmbeddingText())
			eb := embedBytes[i*analyzer.EmbeddingDim : (i+1)*analyzer.EmbeddingDim]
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
					binary.LittleEndian.PutUint32(fieldLensBytes[(field*n+i)*4:], l)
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
		}
	}

	if workers == 1 {
		analyzeRange(0, 0, n)
	} else {
		// Hand out small ascending doc chunks dynamically: document cost varies
		// widely (a generated source file vs. a one-line note), and fixed equal
		// ranges left most workers idle while one finished a heavy range. Each
		// worker still sees ascending docIDs; encodeMergedField merges by docID.
		chunks := make(chan int, (n+analyzeChunkDocs-1)/analyzeChunkDocs)
		for lo := 0; lo < n; lo += analyzeChunkDocs {
			chunks <- lo
		}
		close(chunks)
		var wg sync.WaitGroup
		for w := range workers {
			wg.Add(1)
			go func(wIdx int) {
				defer wg.Done()
				for lo := range chunks {
					analyzeRange(wIdx, lo, min(lo+analyzeChunkDocs, n))
				}
			}(w)
		}
		wg.Wait()
	}

	var avgFieldLen [fieldCount]float64
	if n > 0 {
		for f := range fieldCount {
			var tot uint64
			for w := range workers {
				tot += shards[w].fields[f].totalLen
			}
			avgFieldLen[f] = float64(tot) / float64(n)
			if avgFieldLen[f] < 1.0 {
				avgFieldLen[f] = 1.0
			}
		}
	}

	// Compress body blocks and build per-field flat dictionaries + delta-varint postings concurrently.
	bodyBlockCount := (n + bodySegBlockSize - 1) / bodySegBlockSize
	compBodyBlocks := make([][]byte, bodyBlockCount)
	builtFields := make([]builtFieldData, fieldCount)

	var buildWG sync.WaitGroup

	// Parallel body block compression.
	if bodyBlockCount > 0 {
		blkWorkers := workers
		if blkWorkers > bodyBlockCount {
			blkWorkers = bodyBlockCount
		}
		blkJobs := make(chan int, bodyBlockCount)
		for b := range bodyBlockCount {
			blkJobs <- b
		}
		close(blkJobs)
		for range blkWorkers {
			buildWG.Add(1)
			go func() {
				defer buildWG.Done()
				for b := range blkJobs {
					lo := b * bodySegBlockSize
					hi := lo + bodySegBlockSize
					if hi > n {
						hi = n
					}
					cb, _ := encodeBodyOnlySegBlock(bodyTexts[lo:hi])
					compBodyBlocks[b] = cb
				}
			}()
		}
	}

	// Parallel per-field dictionary + posting encoding (1 goroutine per field).
	for f := range fieldCount {
		buildWG.Add(1)
		go func(field int) {
			defer buildWG.Done()
			builtFields[field] = encodeMergedField(shards, field)
		}(f)
	}

	metaBytes, _ := encodeMetaSection(storedDocs)
	buildWG.Wait()

	// Assemble the contiguous DOK3IDX3 segment directly from the encoded parts,
	// releasing each part once copied, so the build never holds an extra
	// intermediate copy of the compressed bodies, sections or postings.
	bodyDataTotal := 0
	for b := range bodyBlockCount {
		bodyDataTotal += len(compBodyBlocks[b])
	}
	secDataTotal := 0
	for i := range n {
		secDataTotal += len(secEncoded[i])
	}
	totalSize := segHeaderSize + len(genID) + len(metaBytes) + (bodyBlockCount+1)*4 + bodyDataTotal + len(embedBytes) + len(fieldLensBytes) + (n+1)*4 + secDataTotal + 4
	for f := range fieldCount {
		totalSize += len(builtFields[f].dictBytes) + len(builtFields[f].termBytes) + len(builtFields[f].postBytes)
	}

	seg := make([]byte, segHeaderSize, totalSize)
	appendSection := func(b []byte) (uint32, uint32) {
		off := uint32(len(seg))
		seg = append(seg, b...)
		return off, uint32(len(b))
	}

	genIDOff, genIDLen := appendSection([]byte(genID))
	metaOff, metaLen := appendSection(metaBytes)

	// Body block offset table followed by the compressed body blocks.
	bodyTblOff := uint32(len(seg))
	var curBodyOff uint32
	for b := range bodyBlockCount {
		seg = binary.LittleEndian.AppendUint32(seg, curBodyOff)
		curBodyOff += uint32(len(compBodyBlocks[b]))
	}
	seg = binary.LittleEndian.AppendUint32(seg, curBodyOff)
	bodyTblLen := uint32(len(seg)) - bodyTblOff
	bodyDataOff := uint32(len(seg))
	for b := range bodyBlockCount {
		seg = append(seg, compBodyBlocks[b]...)
		compBodyBlocks[b] = nil
	}
	bodyDataLen := uint32(len(seg)) - bodyDataOff

	embedOff, embedLen := appendSection(embedBytes)
	fieldLensOff, fieldLensLen := appendSection(fieldLensBytes)

	// Uncompressed per-doc section offset table + data (direct O(1) mmap reads, zero flate).
	secTblOff := uint32(len(seg))
	var curSecOff uint32
	for i := range n {
		seg = binary.LittleEndian.AppendUint32(seg, curSecOff)
		curSecOff += uint32(len(secEncoded[i]))
	}
	seg = binary.LittleEndian.AppendUint32(seg, curSecOff)
	secTblLen := uint32(len(seg)) - secTblOff
	secDataOff := uint32(len(seg))
	for i := range n {
		seg = append(seg, secEncoded[i]...)
		secEncoded[i] = nil
	}
	secDataLen := uint32(len(seg)) - secDataOff

	var fieldMetas [fieldCount]fieldSegMeta
	for f := range fieldCount {
		bf := &builtFields[f]
		dOff, _ := appendSection(bf.dictBytes)
		tOff, tLen := appendSection(bf.termBytes)
		pOff, pLen := appendSection(bf.postBytes)
		bf.dictBytes, bf.termBytes, bf.postBytes = nil, nil, nil
		fieldMetas[f] = fieldSegMeta{
			dictOff:   dOff,
			dictCount: bf.dictCount,
			termOff:   tOff,
			termLen:   tLen,
			postOff:   pOff,
			postLen:   pLen,
		}
	}

	// Write the fixed-size header (segHeaderSize bytes).
	copy(seg[0:8], indexMagicV3[:])
	binary.LittleEndian.PutUint32(seg[8:12], SchemaVersion)
	binary.LittleEndian.PutUint32(seg[12:16], 1)
	binary.LittleEndian.PutUint32(seg[16:20], uint32(n))
	binary.LittleEndian.PutUint32(seg[20:24], uint32(bodyBlockCount))
	binary.LittleEndian.PutUint64(seg[24:32], eng.Version())
	binary.LittleEndian.PutUint64(seg[32:40], epoch)
	binary.LittleEndian.PutUint64(seg[40:48], seq)
	binary.LittleEndian.PutUint32(seg[48:52], genIDOff)
	binary.LittleEndian.PutUint32(seg[52:56], genIDLen)
	binary.LittleEndian.PutUint32(seg[56:60], metaOff)
	binary.LittleEndian.PutUint32(seg[60:64], metaLen)
	binary.LittleEndian.PutUint32(seg[64:68], bodyTblOff)
	binary.LittleEndian.PutUint32(seg[68:72], bodyTblLen)
	binary.LittleEndian.PutUint32(seg[72:76], bodyDataOff)
	binary.LittleEndian.PutUint32(seg[76:80], bodyDataLen)
	binary.LittleEndian.PutUint32(seg[80:84], embedOff)
	binary.LittleEndian.PutUint32(seg[84:88], embedLen)
	binary.LittleEndian.PutUint32(seg[88:92], fieldLensOff)
	binary.LittleEndian.PutUint32(seg[92:96], fieldLensLen)
	binary.LittleEndian.PutUint32(seg[96:100], secTblOff)
	binary.LittleEndian.PutUint32(seg[100:104], secTblLen)
	binary.LittleEndian.PutUint32(seg[104:108], secDataOff)
	binary.LittleEndian.PutUint32(seg[108:112], secDataLen)
	for f := range fieldCount {
		binary.LittleEndian.PutUint64(seg[segAvgFieldLenOff+f*8:segAvgFieldLenOff+(f+1)*8], math.Float64bits(avgFieldLen[f]))
	}
	for f := range fieldCount {
		base := segFieldMetaOff + f*24
		fm := fieldMetas[f]
		binary.LittleEndian.PutUint32(seg[base:base+4], fm.dictOff)
		binary.LittleEndian.PutUint32(seg[base+4:base+8], fm.dictCount)
		binary.LittleEndian.PutUint32(seg[base+8:base+12], fm.termOff)
		binary.LittleEndian.PutUint32(seg[base+12:base+16], fm.termLen)
		binary.LittleEndian.PutUint32(seg[base+16:base+20], fm.postOff)
		binary.LittleEndian.PutUint32(seg[base+20:base+24], fm.postLen)
	}

	// Append 4-byte IEEE CRC32 footer.
	sum := crc32.ChecksumIEEE(seg)
	var crcBuf [4]byte
	binary.LittleEndian.PutUint32(crcBuf[:], sum)
	seg = append(seg, crcBuf[:]...)

	// Build Snapshot directly over seg without re-decompressing metaSection.
	docByID := make(map[string]uint32, n)
	docsByScope := make(map[string][]uint32)
	lookup := newFileLookup()
	allPublic := true
	for i := range n {
		d := &storedDocs[i]
		docID := uint32(i)
		docByID[d.ID] = docID
		scopeKey := d.AclScope.String()
		if scopeKey != "public" {
			allPublic = false
		}
		docsByScope[scopeKey] = append(docsByScope[scopeKey], docID)
		lookup.add(d.PathExact, docID)
	}

	poolCap := runtime.NumCPU() * 2
	if poolCap < 8 {
		poolCap = 8
	}

	return &Snapshot{
		Meta: domain.SearchSnapshotMeta{
			GenerationID:          genID,
			Epoch:                 epoch,
			SchemaVersion:         SchemaVersion,
			AclPolicyVersion:      1,
			AppliedChangeSequence: seq,
			ReaderState:           domain.ReaderReady,
		},
		AnalyzerVersion: eng.Version(),
		Docs:            storedDocs,
		DocByID:         docByID,
		DocsByScope:     docsByScope,
		DocsByPathExact: lookup.byPath,
		DocsByName:      lookup.byName,
		DocsBySvcID:     lookup.bySvcID,
		AvgFieldLen:     avgFieldLen,
		allPublic:       allPublic,
		segData:         seg,
		bodyBlockCount:  uint32(bodyBlockCount),
		bodyTblOff:      bodyTblOff,
		bodyDataOff:     bodyDataOff,
		embedOff:        embedOff,
		fieldLensOff:    fieldLensOff,
		secTblOff:       secTblOff,
		secDataOff:      secDataOff,
		fields:          fieldMetas,
		scratchPool:     make(chan *scoreScratch, poolCap),
	}
}

func effectiveBody(doc *domain.Document) string {
	if strings.TrimSpace(doc.Body) != "" {
		return doc.Body
	}
	if doc.Markdown != nil {
		return *doc.Markdown
	}
	return ""
}

func buildSnippetSource(doc *domain.Document, body string) string {
	src := strings.TrimSpace(body)
	if src == "" {
		src = strings.TrimSpace(doc.Summary)
	}
	return truncateRunes(src, 1200)
}

// truncateRunes returns string([]rune(s)[:max]) when s is longer than max runes,
// without converting the whole string to a rune slice. A truncated result is a
// copy, so a retained snippet never pins the whole document body in memory.
func truncateRunes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	count := 0
	for i := range s {
		if count == max {
			prefix := s[:i]
			if utf8.ValidString(prefix) {
				return strings.Clone(prefix)
			}
			// Invalid UTF-8: keep the exact per-byte U+FFFD replacement of a []rune round trip.
			return string([]rune(s)[:max])
		}
		count++
	}
	return s
}

func buildStoredSections(sections []domain.DocumentSection) []StoredSection {
	limit := len(sections)
	if limit > 64 {
		limit = 64
	}
	out := make([]StoredSection, 0, limit)
	for _, s := range sections[:limit] {
		body := truncateRunes(s.Body, 400)
		out = append(out, StoredSection{
			SectionID: s.SectionID,
			Heading:   s.Heading,
			LineStart: s.LineStart,
			Body:      body,
		})
	}
	return out
}

func normalizePath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimLeft(p, "/")
	return p
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

// fileLookup holds the exact-match keys served by POST /api/v1/files.
type fileLookup struct {
	byPath  map[string][]uint32
	byName  map[string][]uint32
	bySvcID map[string][]uint32
}

func newFileLookup() fileLookup {
	return fileLookup{
		byPath:  make(map[string][]uint32),
		byName:  make(map[string][]uint32),
		bySvcID: make(map[string][]uint32),
	}
}

func (l fileLookup) add(path string, docID uint32) {
	if path == "" {
		return
	}
	l.byPath[path] = append(l.byPath[path], docID)
	name := domain.FileNameOf(path)
	if name == "" {
		return
	}
	l.byName[name] = append(l.byName[name], docID)
	if svcid := domain.SvcIDOf(name); svcid != "" {
		l.bySvcID[svcid] = append(l.bySvcID[svcid], docID)
	}
}

// isIdentByte reports whether b belongs to an identifier token. Bytes >= 0x80
// never do, so a byte scan splits UTF-8 text like the rune-based rs tokenizer.
func isIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
}

// forEachIdentToken calls fn for every maximal identifier run in text.
func forEachIdentToken(text string, fn func(tok string)) {
	start := -1
	for i := 0; i <= len(text); i++ {
		if i < len(text) && isIdentByte(text[i]) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			fn(text[start:i])
			start = -1
		}
	}
}

func appendLowerASCII(dst []byte, s string) []byte {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		dst = append(dst, c)
	}
	return dst
}
