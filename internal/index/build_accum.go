package index

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"math"
	"sort"
	"strings"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// hitChunkLen is the triple-aligned length of one postings chunk. Chunking
// avoids repeatedly doubling (and copying) one huge slice for large fields.
const hitChunkLen = 3 * 8192

// maxIndexedTermBytes skips pathological tokens (minified blobs, base64) from postings.
const maxIndexedTermBytes = 128

// termOverhead approximates the memory one interned term costs besides its text.
const termOverhead = 64

// fieldAccum collects postings for one field inside one build worker.
//
// Terms are interned per run (map lookups with a []byte key do not allocate),
// per-document term frequencies use a dense counter slice indexed by term ID,
// and postings are appended to one flat (termID, docID, freq) list. When a
// worker reaches its memory budget it writes everything as a sorted run and
// starts over (single-pass in-memory indexing), so memory does not grow with
// the number of documents.
type fieldAccum struct {
	positional bool // hits carry positions, not frequencies
	presence   bool // no one reads the frequencies, so all are stored as one
	ids        map[string]uint32
	terms      []string
	termBytes  int
	counts     []uint32
	touched    []uint32
	hits       [][]uint32 // chunks of (termID, docID, freq) triples, docID ascending
	free       [][]uint32 // full-size chunks kept from earlier runs
	numHits    int
	docLen     uint32
	totalLen   uint64

	// Scratch reused by writeRun.
	offsets []uint32
	cursor  []uint32
	pairs   []uint32
	sorted  []uint32
}

func newFieldAccum(field int) fieldAccum {
	return fieldAccum{positional: field == fieldWords, presence: field == fieldBodyNgram || field == fieldIdent, ids: make(map[string]uint32)}
}

func (fa *fieldAccum) bump(id uint32) {
	if fa.counts[id] == 0 {
		fa.touched = append(fa.touched, id)
	}
	fa.counts[id]++
}

// intern owns its copy of the term, so it never keeps a document body alive.
func (fa *fieldAccum) intern(term string) uint32 {
	id := uint32(len(fa.terms))
	fa.ids[term] = id
	fa.terms = append(fa.terms, term)
	fa.termBytes += len(term)
	fa.counts = append(fa.counts, 0)
	return id
}

func (fa *fieldAccum) addString(term string) {
	fa.docLen++
	if len(term) == 0 || len(term) > maxIndexedTermBytes {
		return
	}
	id, ok := fa.ids[term]
	if !ok {
		id = fa.intern(strings.Clone(term))
	}
	fa.bump(id)
}

// addBytes counts one token held in a reused scratch buffer; it allocates a
// string only the first time this run sees the term.
func (fa *fieldAccum) addBytes(term []byte) {
	fa.docLen++
	if len(term) == 0 || len(term) > maxIndexedTermBytes {
		return
	}
	id, ok := fa.ids[string(term)]
	if !ok {
		id = fa.intern(string(term))
	}
	fa.bump(id)
}

// endDoc flushes the current document's term frequencies and returns its field length.
func (fa *fieldAccum) endDoc(docID uint32) uint32 {
	for _, id := range fa.touched {
		freq := fa.counts[id]
		if fa.presence {
			freq = 1
		}
		fa.push(id, docID, freq)
		fa.counts[id] = 0
	}
	fa.touched = fa.touched[:0]
	l := fa.docLen
	fa.docLen = 0
	fa.totalLen += uint64(l)
	return l
}

// push appends one (termID, docID, value) hit.
func (fa *fieldAccum) push(id, docID, val uint32) {
	last := len(fa.hits) - 1
	if last < 0 || len(fa.hits[last]) == hitChunkLen {
		fa.hits = append(fa.hits, fa.newChunk(last < 0))
		last++
	} else if len(fa.hits[last]) == cap(fa.hits[last]) {
		grown := make([]uint32, len(fa.hits[last]), min(2*cap(fa.hits[last]), hitChunkLen))
		copy(grown, fa.hits[last])
		fa.hits[last] = grown
	}
	fa.hits[last] = append(fa.hits[last], id, docID, val)
	fa.numHits++
}

func (fa *fieldAccum) newChunk(first bool) []uint32 {
	if n := len(fa.free); n > 0 {
		c := fa.free[n-1]
		fa.free = fa.free[:n-1]
		return c
	}
	if first {
		// Start small so tiny fields (titles, tags) stay cheap.
		return make([]uint32, 0, 3*256)
	}
	return make([]uint32, 0, hitChunkLen)
}

// memory approximates the bytes the current run holds.
func (fa *fieldAccum) memory() int {
	return 12*fa.numHits + fa.termBytes + termOverhead*len(fa.terms)
}

func resized(s []uint32, n int) []uint32 {
	if cap(s) < n {
		return make([]uint32, n)
	}
	s = s[:n]
	clear(s)
	return s
}

// writeRun writes the collected postings to w as one run sorted by term and
// resets the accumulator. Each entry is
//
//	uvarint term length | term | uvarint hit count | uvarint postings length | postings
//
// with postings encoded by postingCodec as in the final segment.
func (fa *fieldAccum) writeRun(w io.Writer) error {
	nt := len(fa.terms)
	fa.offsets = resized(fa.offsets, nt+1)
	for _, chunk := range fa.hits {
		for i := 0; i < len(chunk); i += 3 {
			fa.offsets[chunk[i]+1]++
		}
	}
	for t := range nt {
		fa.offsets[t+1] += fa.offsets[t]
	}
	fa.pairs = resized(fa.pairs, 2*fa.numHits)
	fa.cursor = resized(fa.cursor, nt)
	copy(fa.cursor, fa.offsets[:nt])
	for _, chunk := range fa.hits {
		for i := 0; i < len(chunk); i += 3 {
			at := 2 * fa.cursor[chunk[i]]
			fa.pairs[at] = chunk[i+1]
			fa.pairs[at+1] = chunk[i+2]
			fa.cursor[chunk[i]]++
		}
		if cap(chunk) == hitChunkLen {
			fa.free = append(fa.free, chunk[:0])
		}
	}
	fa.sorted = resized(fa.sorted, nt)
	for i := range fa.sorted {
		fa.sorted[i] = uint32(i)
	}
	sort.Slice(fa.sorted, func(a, b int) bool { return fa.terms[fa.sorted[a]] < fa.terms[fa.sorted[b]] })

	var head, post []byte
	for _, id := range fa.sorted {
		pairs := fa.pairs[2*fa.offsets[id] : 2*fa.offsets[id+1]]
		post = post[:0]
		enc := postingCodec{positional: fa.positional}
		for i := 0; i < len(pairs); i += 2 {
			post = enc.append(post, pairs[i], pairs[i+1])
		}
		term := fa.terms[id]
		head = binary.AppendUvarint(head[:0], uint64(len(term)))
		head = append(head, term...)
		head = binary.AppendUvarint(head, uint64(len(pairs)/2))
		head = binary.AppendUvarint(head, uint64(len(post)))
		if _, err := w.Write(head); err != nil {
			return err
		}
		if _, err := w.Write(post); err != nil {
			return err
		}
	}

	clear(fa.ids)
	clear(fa.terms) // drop the strings, keep the slice
	fa.terms = fa.terms[:0]
	clear(fa.hits)
	fa.hits = fa.hits[:0]
	fa.counts = fa.counts[:0]
	fa.termBytes, fa.numHits = 0, 0
	return nil
}

// runCursor walks one run term by term, and one term's postings by document.
type runCursor struct {
	r            *bufio.Reader
	term         []byte
	docs         uint64 // postings of the current term not read yet
	postLen      uint64
	postingCodec // the current posting
}

func corruptRun(err error) error {
	return domain.WrapError(domain.ErrKindIndex, "read index build run", err)
}

// nextTerm moves to the next term; false means the run is exhausted.
func (c *runCursor) nextTerm() (bool, error) {
	n, err := binary.ReadUvarint(c.r)
	if err == io.EOF {
		return false, nil
	}
	if err != nil {
		return false, corruptRun(err)
	}
	if n > maxIndexedTermBytes {
		return false, corruptRun(io.ErrUnexpectedEOF)
	}
	if uint64(cap(c.term)) < n {
		c.term = make([]byte, maxIndexedTermBytes)
	}
	c.term = c.term[:n]
	if _, err := io.ReadFull(c.r, c.term); err != nil {
		return false, corruptRun(err)
	}
	if c.docs, err = binary.ReadUvarint(c.r); err != nil {
		return false, corruptRun(err)
	}
	if c.postLen, err = binary.ReadUvarint(c.r); err != nil {
		return false, corruptRun(err)
	}
	c.postingCodec = postingCodec{positional: c.positional}
	return true, nil
}

// nextDoc moves to the current term's next posting.
func (c *runCursor) nextDoc() (bool, error) {
	if c.docs == 0 {
		return false, nil
	}
	c.docs--
	delta, err := binary.ReadUvarint(c.r)
	if err != nil {
		return false, corruptRun(err)
	}
	if c.positional {
		if delta&1 == 1 {
			c.sameDoc(delta)
			return true, nil
		}
	} else if delta&1 == 1 {
		c.doc += uint32(delta >> 1)
		c.val = 1
		return true, nil
	}
	val, err := binary.ReadUvarint(c.r)
	if err != nil {
		return false, corruptRun(err)
	}
	c.doc += uint32(delta >> 1)
	c.val = uint32(val)
	return true, nil
}

func byTerm(a, b *runCursor) bool { return bytes.Compare(a.term, b.term) < 0 }
func byDoc(a, b *runCursor) bool  { return a.doc < b.doc }

// siftDown restores the min-heap property of h below i.
func siftDown(h []*runCursor, i int, less func(a, b *runCursor) bool) {
	for {
		c := 2*i + 1
		if c >= len(h) {
			return
		}
		if c+1 < len(h) && less(h[c+1], h[c]) {
			c++
		}
		if !less(h[c], h[i]) {
			return
		}
		h[i], h[c] = h[c], h[i]
		i = c
	}
}

func heapify(h []*runCursor, less func(a, b *runCursor) bool) {
	for i := len(h)/2 - 1; i >= 0; i-- {
		siftDown(h, i, less)
	}
}

func heapPop(h []*runCursor, less func(a, b *runCursor) bool) []*runCursor {
	last := len(h) - 1
	h[0] = h[last]
	h = h[:last]
	siftDown(h, 0, less)
	return h
}

func heapPush(h []*runCursor, c *runCursor, less func(a, b *runCursor) bool) []*runCursor {
	h = append(h, c)
	for i := len(h) - 1; i > 0; {
		p := (i - 1) / 2
		if !less(h[i], h[p]) {
			break
		}
		h[i], h[p] = h[p], h[i]
		i = p
	}
	return h
}

type builtField struct {
	dict, terms, posts pieces
	dictCount          uint32
}

// mergeRuns k-way merges the sorted runs of one field into its flat
// dictionary, term bytes and delta-varint postings. Runs of different workers
// cover interleaved documents, so a term's postings are merged by document ID.
func mergeRuns(s *scratch, runs []pieces, positional bool) (builtField, error) {
	dict, terms, posts := newPieceWriter(s), newPieceWriter(s), newPieceWriter(s)
	h := make([]*runCursor, 0, len(runs))
	for _, run := range runs {
		c := &runCursor{r: bufio.NewReaderSize(&spanReader{s: s, spans: run.spans}, 16<<10), postingCodec: postingCodec{positional: positional}}
		ok, err := c.nextTerm()
		if err != nil {
			return builtField{}, err
		}
		if ok {
			h = append(h, c)
		}
	}
	heapify(h, byTerm)

	addEntry := func(termLen int, docs uint64) error {
		if terms.out.size > math.MaxUint32 || posts.out.size > math.MaxUint32 {
			return errSegmentTooLarge()
		}
		var e [dictEntrySize]byte
		binary.LittleEndian.PutUint32(e[0:4], uint32(terms.out.size))
		binary.LittleEndian.PutUint16(e[4:6], uint16(termLen))
		binary.LittleEndian.PutUint32(e[8:12], uint32(docs))
		binary.LittleEndian.PutUint32(e[12:16], uint32(posts.out.size))
		_, err := dict.Write(e[:])
		return err
	}

	var count uint32
	var buf []byte
	same := make([]*runCursor, 0, len(h))
	byDocHeap := make([]*runCursor, 0, len(h))
	for len(h) > 0 {
		same = append(same[:0], h[0])
		h = heapPop(h, byTerm)
		docs := same[0].docs
		for len(h) > 0 && bytes.Equal(h[0].term, same[0].term) {
			docs += h[0].docs
			same = append(same, h[0])
			h = heapPop(h, byTerm)
		}
		if err := addEntry(len(same[0].term), docs); err != nil {
			return builtField{}, err
		}
		count++
		if _, err := terms.Write(same[0].term); err != nil {
			return builtField{}, err
		}
		if len(same) == 1 {
			// One run holds every posting, already in the final encoding.
			if _, err := io.CopyN(posts, same[0].r, int64(same[0].postLen)); err != nil {
				return builtField{}, corruptRun(err)
			}
		} else {
			byDocHeap = byDocHeap[:0]
			for _, c := range same {
				ok, err := c.nextDoc()
				if err != nil {
					return builtField{}, err
				}
				if ok {
					byDocHeap = append(byDocHeap, c)
				}
			}
			heapify(byDocHeap, byDoc)
			enc := postingCodec{positional: positional}
			for len(byDocHeap) > 0 {
				c := byDocHeap[0]
				buf = enc.append(buf[:0], c.doc, c.val)
				if _, err := posts.Write(buf); err != nil {
					return builtField{}, err
				}
				ok, err := c.nextDoc()
				if err != nil {
					return builtField{}, err
				}
				if ok {
					siftDown(byDocHeap, 0, byDoc)
				} else {
					byDocHeap = heapPop(byDocHeap, byDoc)
				}
			}
		}
		for _, c := range same {
			ok, err := c.nextTerm()
			if err != nil {
				return builtField{}, err
			}
			if ok {
				h = heapPush(h, c, byTerm)
			}
		}
	}
	// Sentinel entry at index count holds total termLen & postLen for O(1) slice end lookup.
	if err := addEntry(0, 0); err != nil {
		return builtField{}, err
	}

	out := builtField{dictCount: count}
	var err error
	if out.dict, err = dict.finish(); err != nil {
		return out, err
	}
	if out.terms, err = terms.finish(); err != nil {
		return out, err
	}
	out.posts, err = posts.finish()
	return out, err
}
