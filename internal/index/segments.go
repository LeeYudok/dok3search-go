package index

import (
	"encoding/binary"
	"fmt"
	"math"
	"runtime"
	"slices"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// segment is one immutable index file. Snapshots of successive generations
// share the segments that did not change.
type segment struct {
	docs        []StoredDoc // sorted by ID; a document's position is its local ID
	docByID     map[string]uint32
	docsByScope map[string][]uint32
	files       fileLookup
	fieldTotals [fieldCount]uint64 // summed field lengths
	allPublic   bool

	// file is "<generation>/<name>", empty for a segment in memory only.
	file            string
	genID           string
	epoch, seq      uint64
	analyzerVersion uint64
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

	refs atomic.Int64 // snapshots that use the segment
}

// release drops one snapshot's use and unmaps the file after the last one.
func (g *segment) release() error {
	if g.refs.Add(-1) != 0 || g.unmapFn == nil {
		return nil
	}
	return g.unmapFn()
}

// newSegment builds the in-memory lookup tables for docs.
func newSegment(docs []StoredDoc) *segment {
	g := &segment{
		docs:        docs,
		docByID:     make(map[string]uint32, len(docs)),
		docsByScope: make(map[string][]uint32),
		files:       newFileLookup(),
		allPublic:   true,
	}
	for i := range docs {
		d := &docs[i]
		docID := uint32(i)
		g.docByID[d.ID] = docID
		scopeKey := d.AclScope.String()
		if scopeKey != "public" {
			g.allPublic = false
		}
		g.docsByScope[scopeKey] = append(g.docsByScope[scopeKey], docID)
		g.files.add(d.PathExact, docID)
	}
	return g
}

// segPart is a segment as one snapshot sees it: with its position in the
// snapshot's document numbers and the documents deleted or replaced since the
// segment was written.
type segPart struct {
	*segment
	base  uint32
	dead  bitmap // nil when every document is live
	deadN int
}

func (p *segPart) end() uint32 { return p.base + uint32(len(p.docs)) }

type bitmap []byte

func newBitmap(n int) bitmap       { return make(bitmap, (n+7)/8) }
func (b bitmap) has(i uint32) bool { return b != nil && b[i>>3]&(1<<(i&7)) != 0 }
func (b bitmap) set(i uint32)      { b[i>>3] |= 1 << (i & 7) }
func (b bitmap) count(n uint32) int { // bits below n
	c := 0
	for i := range n {
		if b.has(i) {
			c++
		}
	}
	return c
}

// Snapshot is an immutable, lock-free searchable index state: one or more
// segments and the deletions in them. Documents are numbered across segments.
// Results, including scores, equal those of one segment with the live
// documents.
type Snapshot struct {
	Meta            domain.SearchSnapshotMeta
	AnalyzerVersion uint64
	AvgFieldLen     [fieldCount]float64

	parts     []segPart
	total     int // document numbers, including dead documents
	live      int
	liveMask  []bool // nil when no document is dead
	allPublic bool

	orderOnce sync.Once
	order     []uint32 // live documents by ID, see idOrder

	scratchPool chan *scoreScratch

	// refs = in-flight readers + (1 while the Index still owns it) - 1, so the
	// zero value means "owned, no readers". It reaches -1 exactly once, when the
	// owner has retired the snapshot and the last reader has left; only then is
	// the mmap released. A retired snapshot refuses new readers.
	refs   atomic.Int64
	closed atomic.Bool
}

// partSpec is a segment to put into a snapshot and its dead documents.
type partSpec struct {
	seg  *segment
	dead bitmap
}

// newSnapshot combines segments into a snapshot and takes a use of each.
func newSnapshot(meta domain.SearchSnapshotMeta, analyzerVersion uint64, specs []partSpec) (*Snapshot, error) {
	s := &Snapshot{
		Meta:            meta,
		AnalyzerVersion: analyzerVersion,
		allPublic:       true,
		scratchPool:     make(chan *scoreScratch, max(runtime.NumCPU()*2, 8)),
	}
	var totals [fieldCount]uint64
	for _, spec := range specs {
		p := segPart{segment: spec.seg, base: uint32(s.total), dead: spec.dead}
		if p.dead != nil {
			if p.deadN = p.dead.count(uint32(len(p.docs))); p.deadN == 0 {
				p.dead = nil
			}
		}
		for f := range fieldCount {
			totals[f] += p.fieldTotals[f]
		}
		if p.dead != nil {
			for id := range uint32(len(p.docs)) {
				if !p.dead.has(id) {
					continue
				}
				for f := range fieldCount {
					totals[f] -= uint64(p.fieldLen(f, id))
				}
			}
		}
		s.allPublic = s.allPublic && p.allPublic
		s.total += len(p.docs)
		s.live += len(p.docs) - p.deadN
		s.parts = append(s.parts, p)
	}
	if int64(s.total) > math.MaxInt32 {
		return nil, domain.NewError(domain.ErrKindIndex, "too many documents in the index")
	}
	if s.live != s.total {
		s.liveMask = make([]bool, s.total)
		for i := range s.parts {
			p := &s.parts[i]
			for id := range uint32(len(p.docs)) {
				s.liveMask[p.base+id] = !p.dead.has(id)
			}
		}
	}
	for f := range fieldCount {
		if s.live > 0 {
			s.AvgFieldLen[f] = max(float64(totals[f])/float64(s.live), 1.0)
		}
	}
	for i := range s.parts {
		s.parts[i].refs.Add(1)
	}
	if slices.ContainsFunc(s.parts, func(p segPart) bool { return p.unmapFn != nil }) {
		runtime.SetFinalizer(s, func(s *Snapshot) { _ = s.Close() })
	}
	return s, nil
}

// Close gives up the snapshot's segments; a file is unmapped when no other
// snapshot uses it.
func (s *Snapshot) Close() error {
	if s == nil || !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	var first error
	for i := range s.parts {
		if err := s.parts[i].release(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// DocCount is the number of live documents.
func (s *Snapshot) DocCount() int { return s.live }

// part returns the segment holding document id.
func (s *Snapshot) part(id uint32) *segPart {
	for i := range s.parts {
		if p := &s.parts[i]; id < p.end() {
			return p
		}
	}
	return &s.parts[len(s.parts)-1]
}

// doc is called for every candidate, so the first segment, usually by far the
// largest, is checked in a part small enough to be inlined.
func (s *Snapshot) doc(id uint32) *StoredDoc {
	if docs := s.parts[0].docs; int(id) < len(docs) {
		return &docs[id]
	}
	return s.laterDoc(id)
}

func (s *Snapshot) laterDoc(id uint32) *StoredDoc {
	p := s.part(id)
	return &p.docs[id-p.base]
}

// eachDoc calls fn for every live document.
func (s *Snapshot) eachDoc(fn func(*StoredDoc)) {
	for i := range s.parts {
		p := &s.parts[i]
		for id := range p.docs {
			if !p.dead.has(uint32(id)) {
				fn(&p.docs[id])
			}
		}
	}
}

// find returns the live document with the given ID.
func (s *Snapshot) find(id string) (*segPart, uint32, bool) {
	for i := range s.parts {
		p := &s.parts[i]
		if at, ok := p.docByID[id]; ok && !p.dead.has(at) {
			return p, at, true
		}
	}
	return nil, 0, false
}

// idOrder lists the live documents by ascending ID. One segment is already in
// that order; for several the merged order is computed once.
func (s *Snapshot) idOrder() []uint32 {
	s.orderOnce.Do(func() {
		order := make([]uint32, 0, s.live)
		for i := range s.parts {
			p := &s.parts[i]
			next := make([]uint32, 0, len(order)+len(p.docs))
			for id := range uint32(len(p.docs)) {
				if p.dead.has(id) {
					continue
				}
				for len(order) > 0 && s.doc(order[0]).ID < p.docs[id].ID {
					next, order = append(next, order[0]), order[1:]
				}
				next = append(next, p.base+id)
			}
			order = append(next, order...)
		}
		s.order = order
	})
	return s.order
}

// eachPosting calls fn for every posting of term, dead documents included.
func (s *Snapshot) eachPosting(field int, term string, fn func(docID, freq uint32)) {
	for i := range s.parts {
		p := &s.parts[i]
		if _, post, ok := p.lookupTerm(field, term); ok {
			forEachPosting(post, func(id, freq uint32) { fn(p.base+id, freq) })
		}
	}
}

// scoreTerm adds the BM25 score of term in field for every allowed document.
// allowed is never nil when the snapshot has dead documents.
func (s *Snapshot) scoreTerm(field int, term string, boost float64, allowed []bool, buf *[]uint32, add func(docID uint32, score float64)) {
	type list struct {
		p    *segPart
		post []byte
		live []uint32 // (document, frequency) pairs, for a segment with dead documents
	}
	var lists []list
	df := 0
	*buf = (*buf)[:0]
	for i := range s.parts {
		p := &s.parts[i]
		n, post, ok := p.lookupTerm(field, term)
		if !ok || n == 0 {
			continue
		}
		l := list{p: p, post: post}
		if p.dead == nil {
			df += int(n)
		} else {
			// The document frequency must not count dead documents.
			start := len(*buf)
			forEachPosting(post, func(id, freq uint32) {
				if !p.dead.has(id) {
					*buf = append(*buf, id, freq)
				}
			})
			l.live = (*buf)[start:]
			df += len(l.live) / 2
		}
		lists = append(lists, l)
	}
	if df == 0 {
		return
	}
	idf := math.Log(1.0 + (float64(s.live)-float64(df)+0.5)/(float64(df)+0.5))
	avgLen := s.AvgFieldLen[field]
	weight := fieldWeights[field] * boost
	for _, l := range lists {
		base := l.p.base
		n := len(l.p.docs)
		lens := l.p.segData[int(l.p.fieldLensOff)+field*n*4:][:n*4]
		mask := allowed
		if mask != nil {
			mask = mask[base:][:n]
		}
		// This is the hot loop of a keyword search: the postings are decoded
		// in place instead of through forEachPosting.
		var id, freq uint32
		for post, i := l.post, 0; ; {
			if l.p.dead != nil {
				if i >= len(l.live) {
					break
				}
				id, freq = l.live[i], l.live[i+1]
				i += 2
			} else {
				if len(post) == 0 {
					break
				}
				delta, k := uint64(post[0]), 1
				if delta >= 0x80 {
					if delta, k = binary.Uvarint(post); k <= 0 {
						break
					}
				}
				post = post[k:]
				if len(post) == 0 {
					break
				}
				f, k := uint64(post[0]), 1
				if f >= 0x80 {
					if f, k = binary.Uvarint(post); k <= 0 {
						break
					}
				}
				post = post[k:]
				id += uint32(delta)
				freq = uint32(f)
			}
			if mask != nil && !mask[id] {
				continue
			}
			tf := float64(freq)
			dl := float64(binary.LittleEndian.Uint32(lens[id*4:]))
			denom := tf + bm25K1*(1.0-bm25B+bm25B*(dl/avgLen))
			add(base+id, weight*idf*((tf*(bm25K1+1.0))/denom))
		}
	}
}

// fuzzyLookupTerms returns the first maxMatches indexed terms, in order, within
// Levenshtein distance maxDist of target.
func (s *Snapshot) fuzzyLookupTerms(field int, target string, maxDist, maxMatches int) []string {
	var out []string
	for i := range s.parts {
		out = append(out, s.parts[i].fuzzyLookupTerms(field, target, maxDist, maxMatches)...)
	}
	if len(s.parts) > 1 {
		sort.Strings(out)
		out = slices.Compact(out)
	}
	return out[:min(len(out), maxMatches)]
}

// liveTerm reports whether a live document holds the term with these postings.
func (p *segPart) liveTerm(post []byte) bool {
	if p.dead == nil {
		return true
	}
	found := false
	forEachPosting(post, func(id, _ uint32) { found = found || !p.dead.has(id) })
	return found
}

// findPhrase looks a normalized phrase up in the positional field. It reports
// false when the phrase cannot be answered from it.
func (s *Snapshot) findPhrase(phrase string) (phraseMatch, bool) {
	m := phraseMatch{yes: make([]bool, s.total), check: make([]bool, s.total)}
	for i := range s.parts {
		p := &s.parts[i]
		part := phraseMatch{yes: m.yes[p.base:p.end()], check: m.check[p.base:p.end()]}
		if !p.findPhrase(phrase, part) {
			return phraseMatch{}, false // depends on the phrase only
		}
	}
	return m, true
}

func (s *Snapshot) cosineEmbed(docID uint32, qVec *[analyzer.EmbeddingDim]float32) float32 {
	p := s.part(docID)
	return p.cosineEmbed(docID-p.base, qVec)
}

func (s *Snapshot) loadDocBody(docID uint32) string {
	return s.loadDocBodyCached(nil, docID)
}

func (s *Snapshot) loadDocBodyCached(bc *bodyBlockCache, docID uint32) string {
	if int(docID) >= s.total {
		return ""
	}
	p := s.part(docID)
	return p.loadDocBodyCached(bc, docID-p.base)
}

func (s *Snapshot) loadDocSections(docID uint32) []StoredSection {
	if int(docID) >= s.total {
		return nil
	}
	p := s.part(docID)
	return p.loadDocSections(docID - p.base)
}

// sumFieldLens fills fieldTotals from the stored field lengths.
func (g *segment) sumFieldLens() error {
	n := len(g.docs)
	if int64(g.fieldLensOff)+int64(fieldCount*n*4) > int64(len(g.segData)) {
		return domain.NewError(domain.ErrKindIndex, fmt.Sprintf("field lengths of %d documents are out of bounds", n))
	}
	lens := g.segData[g.fieldLensOff:]
	for f := range fieldCount {
		var sum uint64
		for i := f * n; i < (f+1)*n; i++ {
			sum += uint64(binary.LittleEndian.Uint32(lens[i*4:]))
		}
		g.fieldTotals[f] = sum
	}
	return nil
}
