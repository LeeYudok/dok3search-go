package index

import (
	"bytes"
	"encoding/binary"
	"sort"
)

// hitChunkLen is the triple-aligned length of one postings chunk. Chunking
// avoids repeatedly doubling (and copying) one huge slice for large fields.
const hitChunkLen = 3 * 32768

// maxIndexedTermBytes skips pathological tokens (minified blobs, base64) from postings.
const maxIndexedTermBytes = 128

// fieldAccum collects postings for one field inside one build worker.
//
// Terms are interned once per worker (map lookups with a []byte key do not
// allocate), per-document term frequencies use a dense counter slice indexed by
// term ID instead of a fresh map per document, and postings are appended to one
// flat (termID, docID, freq) slice instead of two growing slices per term. This
// keeps allocation proportional to the vocabulary, not to the token stream.
type fieldAccum struct {
	ids      map[string]uint32
	terms    []string
	counts   []uint32
	touched  []uint32
	hits     [][]uint32 // fixed-size chunks of (termID, docID, freq) triples, docID ascending
	numHits  int
	docLen   uint32
	totalLen uint64

	// Filled by finalize: postings grouped by term ID as (docID, freq) pairs.
	offsets []uint32
	pairs   []uint32
	sorted  []uint32 // term IDs in ascending term order
}

func newFieldAccum() fieldAccum {
	return fieldAccum{ids: make(map[string]uint32)}
}

func (fa *fieldAccum) bump(id uint32) {
	if fa.counts[id] == 0 {
		fa.touched = append(fa.touched, id)
	}
	fa.counts[id]++
}

func (fa *fieldAccum) intern(term string) uint32 {
	id := uint32(len(fa.terms))
	fa.ids[term] = id
	fa.terms = append(fa.terms, term)
	fa.counts = append(fa.counts, 0)
	return id
}

// addString counts one token occurrence. The token may share memory with the
// source document text; documents outlive the build, so no copy is needed.
func (fa *fieldAccum) addString(term string) {
	fa.docLen++
	if len(term) == 0 || len(term) > maxIndexedTermBytes {
		return
	}
	id, ok := fa.ids[term]
	if !ok {
		id = fa.intern(term)
	}
	fa.bump(id)
}

// addBytes counts one token held in a reused scratch buffer; it allocates a
// string only the first time this worker sees the term.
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
		last := len(fa.hits) - 1
		if last < 0 || len(fa.hits[last]) == hitChunkLen {
			size := hitChunkLen
			if last < 0 {
				// Start small so tiny fields (titles, tags) stay cheap.
				size = 3 * 256
			}
			fa.hits = append(fa.hits, make([]uint32, 0, size))
			last++
		} else if len(fa.hits[last]) == cap(fa.hits[last]) {
			grown := make([]uint32, len(fa.hits[last]), min(2*cap(fa.hits[last]), hitChunkLen))
			copy(grown, fa.hits[last])
			fa.hits[last] = grown
		}
		fa.hits[last] = append(fa.hits[last], id, docID, fa.counts[id])
		fa.counts[id] = 0
		fa.numHits++
	}
	fa.touched = fa.touched[:0]
	l := fa.docLen
	fa.docLen = 0
	fa.totalLen += uint64(l)
	return l
}

// finalize groups the flat hits by term (stable, so docIDs stay ascending),
// sorts term IDs by term text, and releases the build-time scratch memory.
func (fa *fieldAccum) finalize() {
	nt := len(fa.terms)
	offsets := make([]uint32, nt+1)
	for _, chunk := range fa.hits {
		for i := 0; i < len(chunk); i += 3 {
			offsets[chunk[i]+1]++
		}
	}
	for t := range nt {
		offsets[t+1] += offsets[t]
	}
	pairs := make([]uint32, 2*fa.numHits)
	cursor := make([]uint32, nt)
	copy(cursor, offsets[:nt])
	for c, chunk := range fa.hits {
		for i := 0; i < len(chunk); i += 3 {
			tid := chunk[i]
			at := 2 * cursor[tid]
			pairs[at] = chunk[i+1]
			pairs[at+1] = chunk[i+2]
			cursor[tid]++
		}
		fa.hits[c] = nil // release each chunk as soon as it is scattered
	}
	sorted := make([]uint32, nt)
	for i := range sorted {
		sorted[i] = uint32(i)
	}
	terms := fa.terms
	sort.Slice(sorted, func(a, b int) bool { return terms[sorted[a]] < terms[sorted[b]] })

	fa.offsets = offsets
	fa.pairs = pairs
	fa.sorted = sorted
	fa.hits = nil
	fa.counts = nil
	fa.touched = nil
	fa.ids = nil
}

// postingRun is one worker's (docID, freq) pairs for a term during the merge.
type postingRun struct {
	pairs []uint32
	at    int
}

func (fa *fieldAccum) postingCount() int {
	return len(fa.pairs) / 2
}

// encodeMergedField k-way merges the sorted per-worker vocabularies of one field
// and writes the flat dictionary, term bytes and delta-varint postings. Each
// worker's postings are ascending by docID, and a term's runs from different
// workers are merged by docID.
func encodeMergedField(shards []workerShard, field int) builtFieldData {
	accs := make([]*fieldAccum, len(shards))
	totalTerms := 0
	totalPostings := 0
	totalTermBytes := 0
	for w := range shards {
		fa := &shards[w].fields[field]
		fa.finalize()
		accs[w] = fa
		totalTerms += len(fa.terms)
		totalPostings += fa.postingCount()
		for _, t := range fa.terms {
			totalTermBytes += len(t)
		}
	}

	dictBytes := make([]byte, 0, (totalTerms+1)*dictEntrySize)
	var termBuf bytes.Buffer
	termBuf.Grow(totalTermBytes)
	var postBuf bytes.Buffer
	postBuf.Grow(totalPostings * 3)
	var uv [binary.MaxVarintLen64]byte
	var entry [dictEntrySize]byte

	pos := make([]int, len(accs))
	runs := make([]postingRun, 0, len(accs))
	count := 0
	for {
		// Pick the smallest pending term across workers.
		best := ""
		found := false
		for w, fa := range accs {
			if pos[w] >= len(fa.sorted) {
				continue
			}
			t := fa.terms[fa.sorted[pos[w]]]
			if !found || t < best {
				best = t
				found = true
			}
		}
		if !found {
			break
		}

		tOff := uint32(termBuf.Len())
		_, _ = termBuf.WriteString(best)
		pOff := uint32(postBuf.Len())
		// Gather this term's per-worker posting runs (each ascending by docID).
		runs = runs[:0]
		for w, fa := range accs {
			if pos[w] >= len(fa.sorted) {
				continue
			}
			tid := fa.sorted[pos[w]]
			if fa.terms[tid] != best {
				continue
			}
			pos[w]++
			lo, hi := fa.offsets[tid], fa.offsets[tid+1]
			if lo < hi {
				runs = append(runs, postingRun{pairs: fa.pairs[2*lo : 2*hi]})
			}
		}
		var prev, df uint32
		emit := func(docID, freq uint32) {
			k1 := binary.PutUvarint(uv[:], uint64(docID-prev))
			_, _ = postBuf.Write(uv[:k1])
			k2 := binary.PutUvarint(uv[:], uint64(freq))
			_, _ = postBuf.Write(uv[:k2])
			prev = docID
			df++
		}
		if len(runs) == 1 {
			p := runs[0].pairs
			for i := 0; i < len(p); i += 2 {
				emit(p[i], p[i+1])
			}
		} else {
			// Workers take interleaved doc chunks, so k-way merge the runs by docID.
			for {
				bi := -1
				var bd uint32
				for r := range runs {
					if runs[r].at < len(runs[r].pairs) {
						if d := runs[r].pairs[runs[r].at]; bi < 0 || d < bd {
							bi, bd = r, d
						}
					}
				}
				if bi < 0 {
					break
				}
				run := &runs[bi]
				emit(bd, run.pairs[run.at+1])
				run.at += 2
			}
		}

		entry = [dictEntrySize]byte{}
		binary.LittleEndian.PutUint32(entry[0:4], tOff)
		binary.LittleEndian.PutUint16(entry[4:6], uint16(len(best)))
		binary.LittleEndian.PutUint32(entry[8:12], df)
		binary.LittleEndian.PutUint32(entry[12:16], pOff)
		dictBytes = append(dictBytes, entry[:]...)
		count++
	}

	// Sentinel entry at index count holds total termLen & postLen for O(1) slice end lookup.
	entry = [dictEntrySize]byte{}
	binary.LittleEndian.PutUint32(entry[0:4], uint32(termBuf.Len()))
	binary.LittleEndian.PutUint32(entry[12:16], uint32(postBuf.Len()))
	dictBytes = append(dictBytes, entry[:]...)

	// Release per-worker postings as soon as this field is encoded.
	for _, fa := range accs {
		fa.pairs = nil
		fa.offsets = nil
		fa.sorted = nil
		fa.terms = nil
	}

	return builtFieldData{
		dictBytes: dictBytes,
		termBytes: termBuf.Bytes(),
		postBytes: postBuf.Bytes(),
		dictCount: uint32(count),
	}
}
