package index

import (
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
// v7 adds the word positions behind quoted phrases.
const SchemaVersion uint32 = 7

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
	// fieldWords holds word positions for quoted phrases (words.go).
	fieldWords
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
