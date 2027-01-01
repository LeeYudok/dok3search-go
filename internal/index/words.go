package index

import (
	"bytes"
	"encoding/binary"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// fieldWords is the positional field behind quoted phrases. Its terms are the
// words of the lower-cased body followed by those of the title, summary and
// snippet source; each posting is one occurrence with its word position and
// what stands between it and the previous word. That is enough to answer a
// phrase exactly as a substring search of the normalized text would, without
// reading bodies, except where a gap is gapOther.

// Gap kinds. All but gapOther name the exact normalized text of the gap.
const (
	gapOther uint32 = iota
	gapSpace        // only white space, normalized to one space
	gapHyphen
	gapDot
	gapBits = 2
)

// longWord stands for every word longer than maxIndexedTermBytes.
const longWord = "\x00"

func isWordRune(r rune) bool {
	if r < utf8.RuneSelf {
		return r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r >= 'A' && r <= 'Z'
	}
	return r != utf8.RuneError && (unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r))
}

func gapKind(gap string) uint32 {
	switch {
	case gap == "-":
		return gapHyphen
	case gap == ".":
		return gapDot
	case gap != "" && strings.TrimSpace(gap) == "":
		return gapSpace
	}
	return gapOther
}

// forEachWord calls fn for every maximal run of word runes in text with the
// kind of gap before it, and returns the number of words.
func forEachWord(text string, fn func(word string, n int, gap uint32)) int {
	n, end := 0, 0 // end of the previous word
	start := -1
	for i, r := range text {
		if isWordRune(r) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			fn(text[start:i], n, gapKind(text[end:start]))
			n++
			start, end = -1, i
		}
	}
	if start >= 0 {
		fn(text[start:], n, gapKind(text[end:start]))
		n++
	}
	return n
}

// quickText is the text besides the body that a phrase may match in.
func quickText(doc *StoredDoc) string {
	return doc.Title + " " + doc.Summary + " " + doc.SnippetSource
}

// addWords records the positions of all words of one document.
func (fa *fieldAccum) addWords(docID uint32, body, quick string) {
	base := uint32(0)
	add := func(word string, n int, gap uint32) {
		if len(word) > maxIndexedTermBytes {
			word = longWord
		}
		id, ok := fa.ids[word]
		if !ok {
			id = fa.intern(strings.Clone(word))
		}
		fa.push(id, docID, (base+uint32(n))<<gapBits|gap)
	}
	n := forEachWord(strings.ToLower(body), add)
	base = uint32(n) + 1 // a hole, so no phrase spans both texts
	forEachWord(strings.ToLower(quick), add)
}

// postingCodec encodes one term's postings. Counting fields store the document
// delta and the frequency: a number with the low bit set is the delta for a
// frequency of one, otherwise the frequency follows. The positional field stores many values per
// document: a number with the low bit set is the distance to the next position
// in the same document, otherwise it is the document delta and the position
// follows.
type postingCodec struct {
	positional bool
	started    bool
	doc, val   uint32
}

func (c *postingCodec) append(buf []byte, doc, val uint32) []byte {
	if c.positional && c.started && doc == c.doc {
		dist := uint64(val>>gapBits - c.val>>gapBits)
		buf = binary.AppendUvarint(buf, (dist<<gapBits|uint64(val&(1<<gapBits-1)))<<1|1)
	} else if delta := uint64(doc - c.doc); c.positional {
		buf = binary.AppendUvarint(buf, delta<<1)
		buf = binary.AppendUvarint(buf, uint64(val))
	} else if val == 1 {
		buf = binary.AppendUvarint(buf, delta<<1|1)
	} else {
		buf = binary.AppendUvarint(buf, delta<<1)
		buf = binary.AppendUvarint(buf, uint64(val))
	}
	c.started, c.doc, c.val = true, doc, val
	return buf
}

// sameDoc applies a number that continues the current document.
func (c *postingCodec) sameDoc(x uint64) {
	x >>= 1
	c.val = (c.val>>gapBits+uint32(x>>gapBits))<<gapBits | uint32(x&(1<<gapBits-1))
}

// forEachPosition decodes a positional postings list.
func forEachPosition(post []byte, fn func(doc, pos, gap uint32)) {
	var c postingCodec
	for len(post) > 0 {
		x, n := binary.Uvarint(post)
		if n <= 0 {
			return
		}
		post = post[n:]
		if x&1 == 1 {
			c.sameDoc(x)
		} else {
			c.doc += uint32(x >> 1)
			v, n := binary.Uvarint(post)
			if n <= 0 {
				return
			}
			post = post[n:]
			c.val = uint32(v)
		}
		fn(c.doc, c.val>>gapBits, c.val&(1<<gapBits-1))
	}
}

// phraseWord is one word of a phrase with the postings of the terms it matches.
type phraseWord struct {
	offset uint32
	gap    uint32
	posts  [][]byte
	unsure []byte // occurrences of over-long words, which may or may not match
	size   int
}

// phraseMatch says which documents hold a phrase: certain ones, and ones whose
// text has to be read to decide.
type phraseMatch struct {
	yes, check []bool
}

// wordPostings collects the postings of all terms accepted by match.
func (s *segment) wordPostings(match func(term []byte) bool) [][]byte {
	fm := s.fields[fieldWords]
	var out [][]byte
	for i := range fm.dictCount {
		e := s.segData[fm.dictOff+i*dictEntrySize:]
		at := fm.termOff + binary.LittleEndian.Uint32(e)
		if match(s.segData[at : at+uint32(binary.LittleEndian.Uint16(e[4:]))]) {
			next := binary.LittleEndian.Uint32(e[dictEntrySize+12:])
			out = append(out, s.segData[fm.postOff+binary.LittleEndian.Uint32(e[12:]):fm.postOff+next])
		}
	}
	return out
}

// findPhrase marks the segment's documents that hold a normalized phrase in m.
// It reports false when the phrase cannot be answered from the index.
func (s *segment) findPhrase(phrase string, m phraseMatch) bool {
	var words []phraseWord
	var texts []string
	ok, check := true, false
	n := forEachWord(phrase, func(w string, n int, gap uint32) {
		ok = ok && len(w) <= maxIndexedTermBytes
		check = check || n > 0 && gap == gapOther
		texts = append(texts, w)
		words = append(words, phraseWord{offset: uint32(n), gap: gap})
	})
	if !ok || n == 0 {
		return false
	}
	// A phrase may start or end inside a word of the text.
	openStart := strings.HasPrefix(phrase, texts[0])
	openEnd := strings.HasSuffix(phrase, texts[n-1])
	check = check || !openStart || !openEnd
	for i := range words {
		w, text := &words[i], []byte(texts[i])
		start, end := i == 0 && openStart, i == n-1 && openEnd
		switch {
		case start && end:
			w.posts = s.wordPostings(func(t []byte) bool { return bytes.Contains(t, text) })
		case start:
			w.posts = s.wordPostings(func(t []byte) bool { return bytes.HasSuffix(t, text) })
		case end:
			w.posts = s.wordPostings(func(t []byte) bool { return bytes.HasPrefix(t, text) })
		default:
			if _, post, found := s.lookupTerm(fieldWords, texts[i]); found {
				w.posts = [][]byte{post}
			}
		}
		if start || end {
			if _, post, found := s.lookupTerm(fieldWords, longWord); found {
				w.unsure = post
			}
		}
		for _, p := range w.posts {
			w.size += len(p)
		}
		w.size += len(w.unsure)
	}
	sort.SliceStable(words, func(a, b int) bool { return words[a].size < words[b].size })

	// Intersect from the rarest word on. A key is the document and the position
	// the phrase would start at, shifted by n so it cannot become negative.
	type start struct {
		key    uint64
		unsure bool
	}
	scan := func(w *phraseWord, fn func(key uint64, doc uint32, unsure bool)) {
		visit := func(unsure bool) func(doc, pos, gap uint32) {
			return func(doc, pos, gap uint32) {
				if w.offset == 0 || gap == w.gap {
					fn(uint64(doc)<<32|uint64(pos+uint32(n)-w.offset), doc, unsure)
				}
			}
		}
		for _, p := range w.posts {
			forEachPosition(p, visit(false))
		}
		forEachPosition(w.unsure, visit(true))
	}
	var starts []start
	scan(&words[0], func(key uint64, _ uint32, unsure bool) { starts = append(starts, start{key, unsure}) })
	slices.SortFunc(starts, func(a, b start) int {
		if a.key < b.key {
			return -1
		}
		return 1 // one position holds one word, so keys are distinct
	})
	docs := make([]bool, len(s.docs))
	for i := 1; i < len(words) && len(starts) > 0; i++ {
		clear(docs)
		for _, st := range starts {
			docs[st.key>>32] = true
		}
		seen := make([]bool, len(starts))
		scan(&words[i], func(key uint64, doc uint32, unsure bool) {
			if !docs[doc] {
				return
			}
			at, found := slices.BinarySearchFunc(starts, key, func(st start, k uint64) int {
				if st.key < k {
					return -1
				} else if st.key > k {
					return 1
				}
				return 0
			})
			if found {
				seen[at] = true
				starts[at].unsure = starts[at].unsure || unsure
			}
		})
		kept := starts[:0]
		for j, st := range starts {
			if seen[j] {
				kept = append(kept, st)
			}
		}
		starts = kept
	}
	for _, st := range starts {
		if check || st.unsure {
			m.check[st.key>>32] = true
		} else {
			m.yes[st.key>>32] = true
		}
	}
	return true
}
