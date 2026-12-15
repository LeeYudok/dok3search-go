package index

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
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

// SchemaVersion matches dok3-index schema v5.
const SchemaVersion uint32 = 5

const (
	fieldTitle = iota
	fieldTitleChosung
	fieldSymbols
	fieldTagsText
	fieldPathText
	fieldSummary
	fieldBody
	fieldBodyNgram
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
}

// PostingList stores parallel sorted docIDs and term frequencies for one term in one field during build.
type PostingList struct {
	DocIDs []uint32
	Freqs  []uint32
}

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
	DocsByPathExact map[string][]uint32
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
}

// Index provides lock-free concurrent search over atomic Snapshots and serialized commits.
type Index struct {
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
func (idx *Index) Snapshot() *Snapshot {
	return idx.snap.Load()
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
func (idx *Index) SwapSnapshot(s *Snapshot) {
	if s != nil {
		idx.snap.Store(s)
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
	idx.snap.Store(snap)
	return snap
}

type workerShard struct {
	postings [fieldCount]map[string]PostingList
	totalLen [fieldCount]uint64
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
			shards[w].postings[f] = make(map[string]PostingList)
		}
	}

	optsNoGram := analyzer.AnalyzeOptions{SplitIdentifiers: true, CharNgrams: false}
	optsFull := analyzer.AnalyzeOptions{SplitIdentifiers: true, CharNgrams: true}

	analyzeRange := func(wIdx, lo, hi int) {
		sh := &shards[wIdx]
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
			vec := eng.EmbedText(doc.Title + " " + doc.Summary + " " + snippetSrc)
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

			addField := func(field int, terms []string) {
				if len(terms) == 0 {
					return
				}
				binary.LittleEndian.PutUint32(fieldLensBytes[(field*n+i)*4:], uint32(len(terms)))
				sh.totalLen[field] += uint64(len(terms))

				tf := make(map[string]uint32, len(terms)/2+1)
				for _, t := range terms {
					if len(t) == 0 || len(t) > 128 {
						continue
					}
					tf[t]++
				}
				postings := sh.postings[field]
				for term, freq := range tf {
					pl := postings[term]
					pl.DocIDs = append(pl.DocIDs, docID)
					pl.Freqs = append(pl.Freqs, freq)
					postings[term] = pl
				}
			}

			addField(fieldTitle, eng.AnalyzeText(doc.Title, optsNoGram).Terms)
			if chosung := analyzer.ExtractChosung(doc.Title); chosung != "" {
				addField(fieldTitleChosung, strings.Fields(chosung))
			}
			addField(fieldSummary, eng.AnalyzeText(doc.Summary, optsNoGram).Terms)

			var tagBuf strings.Builder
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
			addField(fieldTagsText, eng.AnalyzeText(tagBuf.String(), optsNoGram).Terms)

			var symBuf strings.Builder
			for _, sec := range doc.Sections {
				symBuf.WriteString(sec.Heading)
				symBuf.WriteByte(' ')
			}
			addField(fieldSymbols, eng.AnalyzeText(symBuf.String(), optsNoGram).Terms)

			if pathExact != "" {
				addField(fieldPathText, eng.AnalyzeText(pathExact, optsNoGram).Terms)
			}

			bodyAnalyzed := eng.AnalyzeText(bodyText, optsFull)
			addField(fieldBody, bodyAnalyzed.Terms)
			grams := bodyAnalyzed.CharNgrams
			if len(grams) > 4096 {
				grams = grams[:4096]
			}
			addField(fieldBodyNgram, grams)
		}
	}

	if workers == 1 {
		analyzeRange(0, 0, n)
	} else {
		var wg sync.WaitGroup
		chunk := (n + workers - 1) / workers
		for w := range workers {
			lo := w * chunk
			if lo >= n {
				break
			}
			hi := lo + chunk
			if hi > n {
				hi = n
			}
			wg.Add(1)
			go func(wIdx, start, end int) {
				defer wg.Done()
				analyzeRange(wIdx, start, end)
			}(w, lo, hi)
		}
		wg.Wait()
	}

	var avgFieldLen [fieldCount]float64
	if n > 0 {
		for f := range fieldCount {
			var tot uint64
			for w := range workers {
				tot += shards[w].totalLen[f]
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
			builtFields[field] = mergeAndEncodeField(shards, field)
		}(f)
	}

	metaBytes, _ := encodeMetaSection(storedDocs)
	buildWG.Wait()

	// Assemble body block table + body data.
	var bodyTblBuf bytes.Buffer
	var bodyDataBuf bytes.Buffer
	bodyTblBuf.Grow((bodyBlockCount + 1) * 4)
	var off4 [4]byte
	var curBodyOff uint32
	for b := range bodyBlockCount {
		binary.LittleEndian.PutUint32(off4[:], curBodyOff)
		_, _ = bodyTblBuf.Write(off4[:])
		_, _ = bodyDataBuf.Write(compBodyBlocks[b])
		curBodyOff += uint32(len(compBodyBlocks[b]))
	}
	binary.LittleEndian.PutUint32(off4[:], curBodyOff)
	_, _ = bodyTblBuf.Write(off4[:])

	// Assemble uncompressed per-doc section offset table + data (direct O(1) mmap reads, zero flate).
	var secTblBuf bytes.Buffer
	var secDataBuf bytes.Buffer
	secTblBuf.Grow((n + 1) * 4)
	var curSecOff uint32
	for i := range n {
		binary.LittleEndian.PutUint32(off4[:], curSecOff)
		_, _ = secTblBuf.Write(off4[:])
		if len(secEncoded[i]) > 0 {
			_, _ = secDataBuf.Write(secEncoded[i])
			curSecOff += uint32(len(secEncoded[i]))
		}
	}
	binary.LittleEndian.PutUint32(off4[:], curSecOff)
	_, _ = secTblBuf.Write(off4[:])

	// Assemble contiguous DOK3IDX3 segment buffer.
	totalSize := segHeaderSize + len(genID) + len(metaBytes) + bodyTblBuf.Len() + bodyDataBuf.Len() + len(embedBytes) + len(fieldLensBytes) + secTblBuf.Len() + secDataBuf.Len() + 4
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
	bodyTblOff, bodyTblLen := appendSection(bodyTblBuf.Bytes())
	bodyDataOff, bodyDataLen := appendSection(bodyDataBuf.Bytes())
	embedOff, embedLen := appendSection(embedBytes)
	fieldLensOff, fieldLensLen := appendSection(fieldLensBytes)
	secTblOff, secTblLen := appendSection(secTblBuf.Bytes())
	secDataOff, secDataLen := appendSection(secDataBuf.Bytes())

	var fieldMetas [fieldCount]fieldSegMeta
	for f := range fieldCount {
		bf := &builtFields[f]
		dOff, _ := appendSection(bf.dictBytes)
		tOff, tLen := appendSection(bf.termBytes)
		pOff, pLen := appendSection(bf.postBytes)
		fieldMetas[f] = fieldSegMeta{
			dictOff:   dOff,
			dictCount: bf.dictCount,
			termOff:   tOff,
			termLen:   tLen,
			postOff:   pOff,
			postLen:   pLen,
		}
	}

	// Write fixed 368-byte header.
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
		binary.LittleEndian.PutUint64(seg[112+f*8:112+(f+1)*8], math.Float64bits(avgFieldLen[f]))
	}
	for f := range fieldCount {
		base := 176 + f*24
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
	docsByPathExact := make(map[string][]uint32)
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
		if d.PathExact != "" {
			docsByPathExact[d.PathExact] = append(docsByPathExact[d.PathExact], docID)
			base := filepath.Base(d.PathExact)
			if base != "" && base != d.PathExact {
				docsByPathExact[base] = append(docsByPathExact[base], docID)
			}
		}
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
		DocsByPathExact: docsByPathExact,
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

func mergeAndEncodeField(shards []workerShard, field int) builtFieldData {
	if len(shards) == 1 {
		m := shards[0].postings[field]
		terms := make([]string, 0, len(m))
		for t := range m {
			terms = append(terms, t)
		}
		sort.Strings(terms)
		return encodeFieldPostings(terms, func(t string, emit func(docID, freq uint32)) uint32 {
			pl := m[t]
			for i, docID := range pl.DocIDs {
				emit(docID, pl.Freqs[i])
			}
			return uint32(len(pl.DocIDs))
		})
	}

	seen := make(map[string]struct{}, len(shards[0].postings[field])*2)
	for w := range shards {
		for t := range shards[w].postings[field] {
			seen[t] = struct{}{}
		}
	}
	terms := make([]string, 0, len(seen))
	for t := range seen {
		terms = append(terms, t)
	}
	sort.Strings(terms)

	return encodeFieldPostings(terms, func(t string, emit func(docID, freq uint32)) uint32 {
		var df uint32
		for w := range shards {
			if pl, ok := shards[w].postings[field][t]; ok {
				for i, docID := range pl.DocIDs {
					emit(docID, pl.Freqs[i])
				}
				df += uint32(len(pl.DocIDs))
			}
		}
		return df
	})
}

func encodeFieldPostings(sortedTerms []string, visit func(term string, emit func(docID, freq uint32)) uint32) builtFieldData {
	count := len(sortedTerms)
	dictBytes := make([]byte, (count+1)*dictEntrySize)
	var termBuf bytes.Buffer
	var postBuf bytes.Buffer
	var uv [binary.MaxVarintLen64]byte

	for i, term := range sortedTerms {
		tOff := uint32(termBuf.Len())
		_, _ = termBuf.WriteString(term)
		pOff := uint32(postBuf.Len())

		var prev uint32
		df := visit(term, func(docID, freq uint32) {
			delta := docID - prev
			prev = docID
			k1 := binary.PutUvarint(uv[:], uint64(delta))
			_, _ = postBuf.Write(uv[:k1])
			k2 := binary.PutUvarint(uv[:], uint64(freq))
			_, _ = postBuf.Write(uv[:k2])
		})

		base := i * dictEntrySize
		binary.LittleEndian.PutUint32(dictBytes[base:base+4], tOff)
		binary.LittleEndian.PutUint16(dictBytes[base+4:base+6], uint16(len(term)))
		binary.LittleEndian.PutUint32(dictBytes[base+8:base+12], df)
		binary.LittleEndian.PutUint32(dictBytes[base+12:base+16], pOff)
	}

	// Sentinel entry at index count holds total termLen & postLen for O(1) slice end lookup.
	sentBase := count * dictEntrySize
	binary.LittleEndian.PutUint32(dictBytes[sentBase:sentBase+4], uint32(termBuf.Len()))
	binary.LittleEndian.PutUint32(dictBytes[sentBase+12:sentBase+16], uint32(postBuf.Len()))

	return builtFieldData{
		dictBytes: dictBytes,
		termBytes: termBuf.Bytes(),
		postBytes: postBuf.Bytes(),
		dictCount: uint32(count),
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
	runes := []rune(src)
	if len(runes) > 1200 {
		return string(runes[:1200])
	}
	return src
}

func buildStoredSections(sections []domain.DocumentSection) []StoredSection {
	limit := len(sections)
	if limit > 64 {
		limit = 64
	}
	out := make([]StoredSection, 0, limit)
	for _, s := range sections[:limit] {
		body := s.Body
		runes := []rune(body)
		if len(runes) > 400 {
			body = string(runes[:400])
		}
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
