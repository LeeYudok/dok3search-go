package analyzer

import (
	"bytes"
	"encoding/binary"
	"encoding/csv"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

var (
	kodicMagic   = [8]byte{'D', 'K', 'K', 'O', 'D', 'I', 'C', 0}
	kodicEnd     = [4]byte{'E', 'N', 'D', 0}
	kodicVersion = uint32(1)
)

const (
	kodicMaxBytes    = 512 << 20
	kodicMaxCount    = 32_000_000
	kodicPathClamp   = int32(2147483647 - 131072)
	kodicMaxSentence = 32 * 1024
)

// KodicCategory describes a character category from char.def.
type KodicCategory struct {
	Name   string
	Invoke bool
	Group  bool
	Length uint32
}

// KodicCharRange maps a Unicode codepoint range [Lo, Hi] to category IDs.
type KodicCharRange struct {
	Lo         uint32
	Hi         uint32
	Categories []uint16
}

// KodicPenaltyRule defines a left-space penalty for matching POS tags.
type KodicPenaltyRule struct {
	Cost int32
	Tags []string
}

// KodicLexicon stores parallel arrays of morphological entries and feature strings.
type KodicLexicon struct {
	LeftID   []uint16
	RightID  []uint16
	Cost     []int16
	Features []string
}

// KodicDictionary is a compiled mecab-ko-dic dictionary in DKKODIC v1 format.
type KodicDictionary struct {
	Label         string
	Categories    []KodicCategory
	Ranges        []KodicCharRange
	Penalties     []KodicPenaltyRule
	RightSize     uint32
	LeftSize      uint32
	Matrix        []int16
	UnknownCat    []uint16
	Unknown       KodicLexicon
	TrieLabels    []uint32
	TrieChildren  []uint32
	TrieEntries   []uint32
	Words         KodicLexicon
	unknownByCat  map[uint16][]int
	spaceCatIndex int
	spacePenalty  map[string]int32
	checksum      uint32 // of the file and the user words
}

// KodicMorpheme is one segmented token from Viterbi decoding.
type KodicMorpheme struct {
	Surface  string
	Start    int
	End      int
	POS      string
	Kind     string
	Expr     string
	Features string
}

// LoadKodicDictionary reads and validates a compiled ko-dic.bin file.
func LoadKodicDictionary(path string) (*KodicDictionary, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read kodic dictionary %s: %w", path, err)
	}
	d, err := ReadKodicDictionary(data)
	if err != nil {
		return nil, err
	}
	d.checksum = crc32.ChecksumIEEE(data)
	return d, nil
}

// SaveKodicDictionary writes a KodicDictionary atomically to path.
func SaveKodicDictionary(d *KodicDictionary, path string) error {
	data := WriteKodicDictionary(d)
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create kodic dir %s: %w", dir, err)
		}
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return fmt.Errorf("create temp kodic %s: %w", tmp, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("write temp kodic %s: %w", tmp, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("sync temp kodic %s: %w", tmp, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("close temp kodic %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename kodic %s: %w", path, err)
	}
	return nil
}

// WriteKodicDictionary serializes d into DKKODIC v1 little-endian binary format.
func WriteKodicDictionary(d *KodicDictionary) []byte {
	var buf bytes.Buffer
	w := &kodicWriter{buf: &buf}
	w.bytes(kodicMagic[:])
	w.u32(kodicVersion)
	w.str(d.Label)

	w.u32(uint32(len(d.Categories)))
	for _, c := range d.Categories {
		w.str(c.Name)
		if c.Invoke {
			w.u8(1)
		} else {
			w.u8(0)
		}
		if c.Group {
			w.u8(1)
		} else {
			w.u8(0)
		}
		w.u32(c.Length)
	}

	w.u32(uint32(len(d.Ranges)))
	for _, r := range d.Ranges {
		w.u32(r.Lo)
		w.u32(r.Hi)
		w.u16s(r.Categories)
	}

	w.u32(uint32(len(d.Penalties)))
	for _, p := range d.Penalties {
		w.i32(p.Cost)
		w.u32(uint32(len(p.Tags)))
		for _, tag := range p.Tags {
			w.str(tag)
		}
	}

	w.u32(d.RightSize)
	w.u32(d.LeftSize)
	w.i16s(d.Matrix)

	w.u16s(d.UnknownCat)
	w.lexicon(&d.Unknown)

	w.u32s(d.TrieLabels)
	w.u32s(d.TrieChildren)
	w.u32s(d.TrieEntries)

	w.lexicon(&d.Words)
	w.bytes(kodicEnd[:])
	return buf.Bytes()
}

// ReadKodicDictionary decodes and validates DKKODIC v1 bytes without panicking.
func ReadKodicDictionary(data []byte) (*KodicDictionary, error) {
	if len(data) < len(kodicMagic)+4+len(kodicEnd) || len(data) > kodicMaxBytes {
		return nil, errors.New("kodic: invalid dictionary size")
	}
	r := &kodicReader{data: data}
	magic, err := r.bytes(8)
	if err != nil || !bytes.Equal(magic, kodicMagic[:]) {
		return nil, errors.New("kodic: invalid magic header")
	}
	ver, err := r.u32()
	if err != nil || ver != kodicVersion {
		return nil, fmt.Errorf("kodic: unsupported format version %d", ver)
	}
	label, err := r.str()
	if err != nil {
		return nil, err
	}

	catCount, err := r.count(16)
	if err != nil {
		return nil, err
	}
	cats := make([]KodicCategory, catCount)
	for i := range catCount {
		name, err := r.str()
		if err != nil {
			return nil, err
		}
		inv, err := r.u8()
		if err != nil {
			return nil, err
		}
		grp, err := r.u8()
		if err != nil {
			return nil, err
		}
		length, err := r.u32()
		if err != nil {
			return nil, err
		}
		cats[i] = KodicCategory{Name: name, Invoke: inv != 0, Group: grp != 0, Length: length}
	}

	rangeCount, err := r.count(12)
	if err != nil {
		return nil, err
	}
	ranges := make([]KodicCharRange, rangeCount)
	for i := range rangeCount {
		lo, err := r.u32()
		if err != nil {
			return nil, err
		}
		hi, err := r.u32()
		if err != nil {
			return nil, err
		}
		cs, err := r.u16s()
		if err != nil {
			return nil, err
		}
		ranges[i] = KodicCharRange{Lo: lo, Hi: hi, Categories: cs}
	}

	penCount, err := r.count(8)
	if err != nil {
		return nil, err
	}
	penalties := make([]KodicPenaltyRule, penCount)
	for i := range penCount {
		cost, err := r.i32()
		if err != nil {
			return nil, err
		}
		tc, err := r.count(4)
		if err != nil {
			return nil, err
		}
		tags := make([]string, tc)
		for j := range tc {
			t, err := r.str()
			if err != nil {
				return nil, err
			}
			tags[j] = t
		}
		penalties[i] = KodicPenaltyRule{Cost: cost, Tags: tags}
	}

	rightSize, err := r.u32()
	if err != nil {
		return nil, err
	}
	leftSize, err := r.u32()
	if err != nil {
		return nil, err
	}
	matrix, err := r.i16s()
	if err != nil {
		return nil, err
	}
	if uint64(rightSize)*uint64(leftSize) != uint64(len(matrix)) {
		return nil, errors.New("kodic: matrix length mismatch")
	}

	unkCat, err := r.u16s()
	if err != nil {
		return nil, err
	}
	unkLex, err := r.lexicon()
	if err != nil {
		return nil, err
	}
	if len(unkCat) != len(unkLex.LeftID) {
		return nil, errors.New("kodic: unknown category length mismatch")
	}

	trieLabels, err := r.u32s()
	if err != nil {
		return nil, err
	}
	trieChildren, err := r.u32s()
	if err != nil {
		return nil, err
	}
	trieEntries, err := r.u32s()
	if err != nil {
		return nil, err
	}
	if len(trieLabels) == 0 || len(trieChildren) != len(trieLabels)+1 || len(trieEntries) != len(trieLabels)+1 {
		return nil, errors.New("kodic: invalid trie layout")
	}

	wordLex, err := r.lexicon()
	if err != nil {
		return nil, err
	}

	endTag, err := r.bytes(4)
	if err != nil || !bytes.Equal(endTag, kodicEnd[:]) {
		return nil, errors.New("kodic: missing END trailer")
	}
	if r.pos != len(r.data) {
		return nil, errors.New("kodic: trailing bytes after END")
	}

	dict := &KodicDictionary{
		Label:         label,
		Categories:    cats,
		Ranges:        ranges,
		Penalties:     penalties,
		RightSize:     rightSize,
		LeftSize:      leftSize,
		Matrix:        matrix,
		UnknownCat:    unkCat,
		Unknown:       unkLex,
		TrieLabels:    trieLabels,
		TrieChildren:  trieChildren,
		TrieEntries:   trieEntries,
		Words:         wordLex,
		unknownByCat:  make(map[uint16][]int),
		spaceCatIndex: -1,
	}
	dict.initDerived()
	return dict, nil
}

func (d *KodicDictionary) initDerived() {
	d.unknownByCat = make(map[uint16][]int)
	for i, cat := range d.UnknownCat {
		d.unknownByCat[cat] = append(d.unknownByCat[cat], i)
	}
	d.spacePenalty = make(map[string]int32)
	for _, p := range d.Penalties {
		for _, tag := range p.Tags {
			d.spacePenalty[tag] = p.Cost
		}
	}
	d.spaceCatIndex = -1
	for i, c := range d.Categories {
		if c.Name == "SPACE" {
			d.spaceCatIndex = i
			break
		}
	}
}

func (d *KodicDictionary) connectionCost(rightID, leftID uint16) int32 {
	if uint32(rightID) >= d.RightSize || uint32(leftID) >= d.LeftSize {
		return 0
	}
	idx := uint64(leftID)*uint64(d.RightSize) + uint64(rightID)
	if idx >= uint64(len(d.Matrix)) {
		return 0
	}
	return int32(d.Matrix[idx])
}

func (d *KodicDictionary) charCategories(r rune) []uint16 {
	cp := uint32(r)
	for _, rg := range d.Ranges {
		if cp >= rg.Lo && cp <= rg.Hi {
			return rg.Categories
		}
	}
	if len(d.Categories) > 0 {
		return []uint16{0}
	}
	return nil
}

// lookupPrefix appends the words that start at start to out.
func (d *KodicDictionary) lookupPrefix(out []kodicMatch, runes []rune, start int) []kodicMatch {
	if len(d.TrieLabels) == 0 {
		return out
	}
	node := uint32(0)
	for i := start; i < len(runes); i++ {
		ch := uint32(runes[i])
		cStart := d.TrieChildren[node]
		cEnd := d.TrieChildren[node+1]
		if cStart > cEnd || int(cEnd) > len(d.TrieLabels) {
			break
		}
		// Binary search child labels in [cStart, cEnd).
		lo, hi := cStart, cEnd
		found := false
		for lo < hi {
			mid := lo + (hi-lo)/2
			lbl := d.TrieLabels[mid]
			if lbl == ch {
				node = mid
				found = true
				break
			}
			if lbl < ch {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		if !found {
			break
		}
		eStart := d.TrieEntries[node]
		eEnd := d.TrieEntries[node+1]
		if eStart < eEnd && int(eEnd) <= len(d.Words.LeftID) {
			for ei := eStart; ei < eEnd; ei++ {
				out = append(out, kodicMatch{
					endPos:  i + 1,
					wordIdx: int(ei),
				})
			}
		}
	}
	return out
}

type kodicMatch struct {
	endPos  int
	wordIdx int
}

// kodicEdge is a word in the lattice. The edges that end at one position form a
// list in the order they were added.
type kodicEdge struct {
	pathCost   int32
	prev, next int32 // edge indexes, -1 for none
	start, end int32 // rune positions
	wordIdx    int32
	rightID    uint16
	unknown    bool
}

// kodicLattice is the working memory for one sentence. It is reused, since a
// dictionary lattice is hundreds of times larger than its sentence.
type kodicLattice struct {
	runes       []rune
	byteOffsets []int32
	first, last []int32 // edges that end at a position, -1 for none
	edges       []kodicEdge
	matches     []kodicMatch
	path        []int32
}

var kodicLattices sync.Pool // of *kodicLattice

// reset prepares the lattice for sentence and returns its length in runes.
func (l *kodicLattice) reset(sentence string) int {
	l.runes, l.byteOffsets = l.runes[:0], l.byteOffsets[:0]
	l.first, l.last = append(l.first[:0], 0), append(l.last[:0], 0)
	// A byte that is not UTF-8 counts as one rune.
	for pos, r := range sentence {
		l.runes = append(l.runes, r)
		l.byteOffsets = append(l.byteOffsets, int32(pos))
		l.first = append(l.first, -1)
		l.last = append(l.last, -1)
	}
	l.byteOffsets = append(l.byteOffsets, int32(len(sentence)))
	l.edges = append(l.edges[:0], kodicEdge{prev: -1, next: -1})
	l.path = l.path[:0]
	return len(l.runes)
}

// add appends e to the edges that end at position at.
func (l *kodicLattice) add(at int, e kodicEdge) {
	e.next = -1
	i := int32(len(l.edges))
	l.edges = append(l.edges, e)
	if l.first[at] < 0 {
		l.first[at] = i
	} else {
		l.edges[l.last[at]].next = i
	}
	l.last[at] = i
}

// Segment runs Viterbi decoding over text and returns morphemes (whitespace dropped).
func (d *KodicDictionary) Segment(text string) []KodicMorpheme {
	if d == nil || text == "" {
		return nil
	}
	var all []KodicMorpheme
	offset := 0
	for offset < len(text) {
		end := nextSentenceBreak(text, offset)
		chunk := text[offset:end]
		all = append(all, d.segmentSentence(chunk, offset)...)
		offset = end
	}
	return all
}

// leftSpacePenalty is the extra cost of a word that follows a space although its
// part of speech, such as a particle, is written together with the word before.
func (d *KodicDictionary) leftSpacePenalty(features string) int32 {
	if len(d.spacePenalty) == 0 {
		return 0
	}
	tag := features
	if i := strings.IndexAny(features, ",+"); i >= 0 {
		tag = features[:i]
	}
	return d.spacePenalty[tag]
}

func nextSentenceBreak(text string, start int) int {
	limit := start + kodicMaxSentence
	if limit > len(text) {
		limit = len(text)
	}
	// Do not cut a character in two.
	for limit < len(text) && limit > start+1 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	for i := start; i < limit; {
		r, sz := decodeRuneAt(text, i)
		i += sz
		if r == '\n' || r == '\t' || r == '。' || r == '、' {
			return i
		}
	}
	return limit
}

func decodeRuneAt(s string, i int) (rune, int) {
	b := s[i]
	if b < 0x80 {
		return rune(b), 1
	}
	for _, r := range s[i:] {
		return r, len(string(r))
	}
	return rune(b), 1
}

func (d *KodicDictionary) segmentSentence(sentence string, baseOffset int) []KodicMorpheme {
	if sentence == "" {
		return nil
	}
	l, ok := kodicLattices.Get().(*kodicLattice)
	if !ok {
		l = &kodicLattice{}
	}
	defer kodicLattices.Put(l)
	n := l.reset(sentence)
	runes := l.runes

	addEdge := func(start, end int, leftID, rightID uint16, wordCost int32, unknown bool, wordIdx int) {
		bestCost := kodicPathClamp
		best := int32(-1)
		for pi := l.first[start]; pi >= 0; pi = l.edges[pi].next {
			prev := &l.edges[pi]
			c := int64(prev.pathCost) + int64(d.connectionCost(prev.rightID, leftID)) + int64(wordCost)
			if c > int64(kodicPathClamp) {
				c = int64(kodicPathClamp)
			}
			if int32(c) < bestCost || best < 0 {
				bestCost = int32(c)
				best = pi
			}
		}
		if best >= 0 {
			l.add(end, kodicEdge{pathCost: bestCost, prev: best, start: int32(start), end: int32(end), wordIdx: int32(wordIdx), rightID: rightID, unknown: unknown})
		}
	}

	for i := range n {
		if l.first[i] < 0 {
			continue
		}
		if unicode.IsSpace(runes[i]) {
			// As in MeCab, the words around a space are connected directly.
			for e := l.first[i]; e >= 0; e = l.edges[e].next {
				l.add(i+1, l.edges[e])
			}
			continue
		}
		afterSpace := i > 0 && unicode.IsSpace(runes[i-1])
		l.matches = d.lookupPrefix(l.matches[:0], runes, i)
		matches := l.matches
		for _, m := range matches {
			cost := int32(d.Words.Cost[m.wordIdx])
			if afterSpace {
				cost += d.leftSpacePenalty(d.Words.Features[m.wordIdx])
			}
			addEdge(i, m.endPos, d.Words.LeftID[m.wordIdx], d.Words.RightID[m.wordIdx], cost, false, m.wordIdx)
		}

		cats := d.charCategories(runes[i])
		if len(cats) == 0 {
			continue
		}
		catID := cats[0]
		invoke := len(matches) == 0
		var group bool
		var maxLen uint32
		if int(catID) < len(d.Categories) {
			c := d.Categories[catID]
			if c.Invoke {
				invoke = true
			}
			group = c.Group
			maxLen = c.Length
		}
		if !invoke {
			continue
		}
		unkIndices := d.unknownByCat[catID]
		if len(unkIndices) == 0 {
			// Fallback single char unknown edge so Viterbi never stalls.
			addEdge(i, i+1, 0, 0, 5000, true, -1)
			continue
		}
		emitUnknown := func(end int) {
			for _, ui := range unkIndices {
				addEdge(i, end, d.Unknown.LeftID[ui], d.Unknown.RightID[ui], int32(d.Unknown.Cost[ui]), true, ui)
			}
		}
		if group {
			end := i + 1
			for end < n {
				nc := d.charCategories(runes[end])
				if len(nc) == 0 || nc[0] != catID {
					break
				}
				end++
			}
			emitUnknown(end)
		}
		if maxLen > 0 {
			limit := i + int(maxLen)
			if limit > n {
				limit = n
			}
			for end := i + 1; end <= limit; end++ {
				if end > i+1 {
					nc := d.charCategories(runes[end-1])
					if len(nc) == 0 || nc[0] != catID {
						break
					}
				}
				emitUnknown(end)
			}
		}
		if !group && maxLen == 0 {
			emitUnknown(i + 1)
		}
	}

	if l.first[n] < 0 {
		return nil
	}
	best := l.first[n]
	bestCost := kodicPathClamp
	for i := best; i >= 0; i = l.edges[i].next {
		cost := int64(l.edges[i].pathCost) + int64(d.connectionCost(l.edges[i].rightID, 0))
		if int32(cost) < bestCost || i == l.first[n] {
			bestCost = int32(cost)
			best = i
		}
	}
	for i := best; i >= 0; i = l.edges[i].prev {
		l.path = append(l.path, i)
	}

	out := make([]KodicMorpheme, 0, len(l.path))
	for i := len(l.path) - 1; i >= 0; i-- {
		e := l.edges[l.path[i]]
		bStart := int(l.byteOffsets[e.start])
		bEnd := int(l.byteOffsets[e.end])
		surface := sentence[bStart:bEnd]
		if strings.TrimSpace(surface) == "" {
			continue
		}
		var feat string
		if e.unknown {
			if e.wordIdx >= 0 && int(e.wordIdx) < len(d.Unknown.Features) {
				feat = d.Unknown.Features[e.wordIdx]
			}
		} else if e.wordIdx >= 0 && int(e.wordIdx) < len(d.Words.Features) {
			feat = d.Words.Features[e.wordIdx]
		}
		posTag, kind, expr := parseKodicFeature(feat)
		out = append(out, KodicMorpheme{
			Surface:  surface,
			Start:    baseOffset + bStart,
			End:      baseOffset + bEnd,
			POS:      posTag,
			Kind:     kind,
			Expr:     expr,
			Features: feat,
		})
	}
	return out
}

func parseKodicFeature(feat string) (pos, kind, expr string) {
	if feat == "" {
		return "*", "*", "*"
	}
	parts := strings.Split(feat, ",")
	pos = parts[0]
	kind = "*"
	expr = "*"
	if len(parts) > 4 && parts[4] != "" {
		kind = parts[4]
	}
	if len(parts) > 7 && parts[7] != "" {
		expr = parts[7]
	}
	return pos, kind, expr
}

// BuildKodicTrie constructs the sorted flat trie arrays from surface->entry mappings.
type KodicBuildEntry struct {
	Surface  string
	LeftID   uint16
	RightID  uint16
	Cost     int16
	Features string
}

type trieBuildNode struct {
	label    uint32
	children map[uint32]*trieBuildNode
	entries  []KodicBuildEntry
}

// BuildSimpleKodicDictionary builds a KodicDictionary from categories, ranges, matrix, unknowns, and word entries.
func BuildSimpleKodicDictionary(
	label string,
	cats []KodicCategory,
	ranges []KodicCharRange,
	rightSize, leftSize uint32,
	matrix []int16,
	unknownCat []uint16,
	unknown KodicLexicon,
	entries []KodicBuildEntry,
) *KodicDictionary {
	root := &trieBuildNode{children: make(map[uint32]*trieBuildNode)}
	for _, e := range entries {
		cur := root
		for _, r := range e.Surface {
			ch := uint32(r)
			next := cur.children[ch]
			if next == nil {
				next = &trieBuildNode{label: ch, children: make(map[uint32]*trieBuildNode)}
				cur.children[ch] = next
			}
			cur = next
		}
		cur.entries = append(cur.entries, e)
	}

	// BFS flatten so each node's children occupy a contiguous sorted range.
	queue := []*trieBuildNode{root}
	labels := make([]uint32, 0, 1024)
	childStarts := make([]uint32, 0, 1025)
	entryStarts := make([]uint32, 0, 1025)
	var words KodicLexicon

	childCursor := uint32(1)
	for len(queue) > 0 {
		node := queue[0]
		queue = queue[1:]
		labels = append(labels, node.label)
		childStarts = append(childStarts, childCursor)
		entryStarts = append(entryStarts, uint32(len(words.LeftID)))

		for _, e := range node.entries {
			words.LeftID = append(words.LeftID, e.LeftID)
			words.RightID = append(words.RightID, e.RightID)
			words.Cost = append(words.Cost, e.Cost)
			words.Features = append(words.Features, e.Features)
		}

		keys := make([]uint32, 0, len(node.children))
		for k := range node.children {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
		for _, k := range keys {
			queue = append(queue, node.children[k])
		}
		childCursor += uint32(len(keys))
	}
	childStarts = append(childStarts, childCursor)
	entryStarts = append(entryStarts, uint32(len(words.LeftID)))

	d := &KodicDictionary{
		Label:        label,
		Categories:   cats,
		Ranges:       ranges,
		RightSize:    rightSize,
		LeftSize:     leftSize,
		Matrix:       matrix,
		UnknownCat:   unknownCat,
		Unknown:      unknown,
		TrieLabels:   labels,
		TrieChildren: childStarts,
		TrieEntries:  entryStarts,
		Words:        words,
	}
	d.initDerived()
	return d
}

// LoadUserDictCSV parses a mecab-ko-dic user dictionary CSV (surface,left_id,right_id,cost,features...).
func LoadUserDictCSV(path string) ([]KodicBuildEntry, error) {
	return parseKodicCSV(path)
}

// MergeUserEntries returns a new KodicDictionary containing d's entries plus user entries.
func MergeUserEntries(d *KodicDictionary, user []KodicBuildEntry) *KodicDictionary {
	if d == nil || len(user) == 0 {
		return d
	}
	existing := extractTrieEntries(d)
	combined := make([]KodicBuildEntry, 0, len(existing)+len(user))
	combined = append(combined, existing...)
	combined = append(combined, user...)
	merged := BuildSimpleKodicDictionary(
		d.Label+"+user",
		d.Categories,
		d.Ranges,
		d.RightSize,
		d.LeftSize,
		d.Matrix,
		d.UnknownCat,
		d.Unknown,
		combined,
	)
	merged.Penalties = d.Penalties
	merged.checksum = d.checksum
	for _, e := range user {
		merged.checksum = crc32.Update(merged.checksum, crc32.IEEETable, fmt.Appendf(nil, "%s\t%d\t%d\t%d\t%s\n", e.Surface, e.LeftID, e.RightID, e.Cost, e.Features))
	}
	merged.initDerived()
	return merged
}

func extractTrieEntries(d *KodicDictionary) []KodicBuildEntry {
	var out []KodicBuildEntry
	var dfs func(node uint32, prefix []rune)
	dfs = func(node uint32, prefix []rune) {
		eStart, eEnd := d.TrieEntries[node], d.TrieEntries[node+1]
		if eStart < eEnd {
			surface := string(prefix)
			for ei := eStart; ei < eEnd && int(ei) < len(d.Words.LeftID); ei++ {
				out = append(out, KodicBuildEntry{
					Surface:  surface,
					LeftID:   d.Words.LeftID[ei],
					RightID:  d.Words.RightID[ei],
					Cost:     d.Words.Cost[ei],
					Features: d.Words.Features[ei],
				})
			}
		}
		cStart, cEnd := d.TrieChildren[node], d.TrieChildren[node+1]
		for ci := cStart; ci < cEnd && int(ci) < len(d.TrieLabels); ci++ {
			dfs(ci, append(prefix, rune(d.TrieLabels[ci])))
		}
	}
	if len(d.TrieLabels) > 0 {
		dfs(0, nil)
	}
	return out
}

// CompileKodicDir compiles a mecab-ko-dic source directory (char.def, unk.def, matrix.def, *.csv).
func CompileKodicDir(srcDir string) (*KodicDictionary, error) {
	cats, ranges, catMap, err := parseCharDef(filepath.Join(srcDir, "char.def"))
	if err != nil {
		return nil, err
	}
	rightSize, leftSize, matrix, err := parseMatrixDef(filepath.Join(srcDir, "matrix.def"))
	if err != nil {
		return nil, err
	}
	unkCat, unkLex, err := parseUnkDef(filepath.Join(srcDir, "unk.def"), catMap)
	if err != nil {
		return nil, err
	}
	dirEntries, err := os.ReadDir(srcDir)
	if err != nil {
		return nil, fmt.Errorf("read kodic dir %s: %w", srcDir, err)
	}
	var csvFiles []string
	for _, de := range dirEntries {
		if !de.IsDir() && strings.HasSuffix(strings.ToLower(de.Name()), ".csv") {
			csvFiles = append(csvFiles, filepath.Join(srcDir, de.Name()))
		}
	}
	sort.Strings(csvFiles)
	var wordEntries []KodicBuildEntry
	for _, cf := range csvFiles {
		parsed, err := parseKodicCSV(cf)
		if err != nil {
			return nil, err
		}
		wordEntries = append(wordEntries, parsed...)
	}
	penalties, err := parseSpacePenalties(srcDir)
	if err != nil {
		return nil, err
	}
	label := filepath.Base(srcDir)
	d := BuildSimpleKodicDictionary(label, cats, ranges, rightSize, leftSize, matrix, unkCat, unkLex, wordEntries)
	d.Penalties = penalties
	d.initDerived()
	return d, nil
}

// parseSpacePenalties reads left-space-penalty-factor of dicrc, a list of
// "<pos id>,<cost>" pairs, and finds the tags of the ids in pos-id.def. A
// source without these files has no penalties.
func parseSpacePenalties(srcDir string) ([]KodicPenaltyRule, error) {
	rc, err := os.ReadFile(filepath.Join(srcDir, "dicrc"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read dicrc: %w", err)
	}
	var pairs []string
	for line := range strings.Lines(string(rc)) {
		if key, value, ok := strings.Cut(line, "="); ok && strings.TrimSpace(key) == "left-space-penalty-factor" {
			pairs = strings.Split(strings.TrimSpace(value), ",")
		}
	}
	if len(pairs) == 0 {
		return nil, nil
	}
	ids, err := os.ReadFile(filepath.Join(srcDir, "pos-id.def"))
	if err != nil {
		return nil, fmt.Errorf("read pos-id.def: %w", err)
	}
	tags := make(map[string][]string)
	for line := range strings.Lines(string(ids)) {
		pattern, id, ok := strings.Cut(strings.TrimSpace(line), " ")
		// "*" patterns are for words of several parts; their first part has
		// the same cost as the plain tag.
		if tag, _, _ := strings.Cut(pattern, ","); ok && tag != "*" {
			id = strings.TrimSpace(id)
			tags[id] = append(tags[id], tag)
		}
	}
	var out []KodicPenaltyRule
	for i := 0; i+1 < len(pairs); i += 2 {
		cost, err := strconv.ParseInt(strings.TrimSpace(pairs[i+1]), 10, 32)
		if err != nil {
			return nil, fmt.Errorf("dicrc left-space-penalty-factor: %w", err)
		}
		if t := tags[strings.TrimSpace(pairs[i])]; len(t) > 0 {
			out = append(out, KodicPenaltyRule{Cost: int32(cost), Tags: t})
		}
	}
	return out, nil
}

func parseCharDef(path string) ([]KodicCategory, []KodicCharRange, map[string]uint16, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read char.def: %w", err)
	}
	var cats []KodicCategory
	var ranges []KodicCharRange
	catMap := make(map[string]uint16)
	for _, line := range strings.Split(string(raw), "\n") {
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = line[:idx]
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if strings.HasPrefix(fields[0], "0x") || strings.HasPrefix(fields[0], "0X") {
			loStr, hiStr, hasRange := strings.Cut(fields[0], "..")
			lo, err := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(loStr), "0x"), 16, 32)
			if err != nil {
				continue
			}
			hi := lo
			if hasRange {
				hi, err = strconv.ParseUint(strings.TrimPrefix(strings.ToLower(hiStr), "0x"), 16, 32)
				if err != nil {
					continue
				}
			}
			var ids []uint16
			for _, name := range fields[1:] {
				if id, ok := catMap[name]; ok {
					ids = append(ids, id)
				}
			}
			if len(ids) > 0 {
				ranges = append(ranges, KodicCharRange{Lo: uint32(lo), Hi: uint32(hi), Categories: ids})
			}
		} else if len(fields) >= 4 {
			inv, _ := strconv.Atoi(fields[1])
			grp, _ := strconv.Atoi(fields[2])
			length, _ := strconv.Atoi(fields[3])
			catMap[fields[0]] = uint16(len(cats))
			cats = append(cats, KodicCategory{
				Name:   fields[0],
				Invoke: inv != 0,
				Group:  grp != 0,
				Length: uint32(max(length, 0)),
			})
		}
	}
	return cats, ranges, catMap, nil
}

func parseMatrixDef(path string) (uint32, uint32, []int16, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("read matrix.def: %w", err)
	}
	lines := strings.Split(string(raw), "\n")
	header := strings.Fields(lines[0])
	if len(header) < 2 {
		return 0, 0, nil, errors.New("matrix.def: invalid header")
	}
	rSize, err := strconv.ParseUint(header[0], 10, 32)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("matrix.def right size: %w", err)
	}
	lSize, err := strconv.ParseUint(header[1], 10, 32)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("matrix.def left size: %w", err)
	}
	matrix := make([]int16, rSize*lSize)
	for _, line := range lines[1:] {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		rid, err1 := strconv.ParseUint(f[0], 10, 32)
		lid, err2 := strconv.ParseUint(f[1], 10, 32)
		cost, err3 := strconv.ParseInt(f[2], 10, 16)
		if err1 == nil && err2 == nil && err3 == nil && rid < rSize && lid < lSize {
			matrix[lid*rSize+rid] = int16(cost)
		}
	}
	return uint32(rSize), uint32(lSize), matrix, nil
}

func parseUnkDef(path string, catMap map[string]uint16) ([]uint16, KodicLexicon, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, KodicLexicon{}, fmt.Errorf("open unk.def: %w", err)
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	var cats []uint16
	var lex KodicLexicon
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || len(rec) < 4 {
			continue
		}
		cid, ok := catMap[rec[0]]
		if !ok {
			continue
		}
		lid, _ := strconv.ParseUint(rec[1], 10, 16)
		rid, _ := strconv.ParseUint(rec[2], 10, 16)
		cost, _ := strconv.ParseInt(rec[3], 10, 16)
		cats = append(cats, cid)
		lex.LeftID = append(lex.LeftID, uint16(lid))
		lex.RightID = append(lex.RightID, uint16(rid))
		lex.Cost = append(lex.Cost, int16(cost))
		lex.Features = append(lex.Features, strings.Join(rec[4:], ","))
	}
	return cats, lex, nil
}

func parseKodicCSV(path string) ([]KodicBuildEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	var out []KodicBuildEntry
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || len(rec) < 4 || rec[0] == "" {
			continue
		}
		lid, _ := strconv.ParseUint(rec[1], 10, 16)
		rid, _ := strconv.ParseUint(rec[2], 10, 16)
		cost, _ := strconv.ParseInt(rec[3], 10, 16)
		out = append(out, KodicBuildEntry{
			Surface:  rec[0],
			LeftID:   uint16(lid),
			RightID:  uint16(rid),
			Cost:     int16(cost),
			Features: strings.Join(rec[4:], ","),
		})
	}
	return out, nil
}

type kodicWriter struct {
	buf *bytes.Buffer
}

func (w *kodicWriter) bytes(b []byte) { _, _ = w.buf.Write(b) }
func (w *kodicWriter) u8(v uint8)     { _ = w.buf.WriteByte(v) }
func (w *kodicWriter) u16(v uint16) {
	var b [2]byte
	binary.LittleEndian.PutUint16(b[:], v)
	_, _ = w.buf.Write(b[:])
}
func (w *kodicWriter) i16(v int16) { w.u16(uint16(v)) }
func (w *kodicWriter) u32(v uint32) {
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], v)
	_, _ = w.buf.Write(b[:])
}
func (w *kodicWriter) i32(v int32) { w.u32(uint32(v)) }
func (w *kodicWriter) str(s string) {
	w.u32(uint32(len(s)))
	_, _ = w.buf.WriteString(s)
}
func (w *kodicWriter) u16s(vals []uint16) {
	w.u32(uint32(len(vals)))
	for _, v := range vals {
		w.u16(v)
	}
}
func (w *kodicWriter) i16s(vals []int16) {
	w.u32(uint32(len(vals)))
	for _, v := range vals {
		w.i16(v)
	}
}
func (w *kodicWriter) u32s(vals []uint32) {
	w.u32(uint32(len(vals)))
	for _, v := range vals {
		w.u32(v)
	}
}
func (w *kodicWriter) lexicon(lex *KodicLexicon) {
	w.u16s(lex.LeftID)
	w.u16s(lex.RightID)
	w.i16s(lex.Cost)
	offsets := make([]uint32, len(lex.Features)+1)
	var blob strings.Builder
	for i, f := range lex.Features {
		offsets[i] = uint32(blob.Len())
		blob.WriteString(f)
	}
	offsets[len(lex.Features)] = uint32(blob.Len())
	w.u32s(offsets)
	w.str(blob.String())
}

type kodicReader struct {
	data []byte
	pos  int
}

func (r *kodicReader) rem() int { return len(r.data) - r.pos }

func (r *kodicReader) bytes(n int) ([]byte, error) {
	if n < 0 || n > r.rem() {
		return nil, errors.New("kodic: unexpected EOF")
	}
	out := r.data[r.pos : r.pos+n]
	r.pos += n
	return out, nil
}

func (r *kodicReader) u8() (uint8, error) {
	b, err := r.bytes(1)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}

func (r *kodicReader) u16() (uint16, error) {
	b, err := r.bytes(2)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint16(b), nil
}

func (r *kodicReader) u32() (uint32, error) {
	b, err := r.bytes(4)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(b), nil
}

func (r *kodicReader) i32() (int32, error) {
	v, err := r.u32()
	return int32(v), err
}

func (r *kodicReader) count(minBytesPerItem int) (int, error) {
	n, err := r.u32()
	if err != nil {
		return 0, err
	}
	if int(n) > kodicMaxCount || (minBytesPerItem > 0 && int64(n)*int64(minBytesPerItem) > int64(r.rem())) {
		return 0, errors.New("kodic: count exceeds remaining bytes")
	}
	return int(n), nil
}

func (r *kodicReader) str() (string, error) {
	// A string is bounded by the bytes that are left, not by the item limit: the
	// feature text of the full mecab-ko-dic alone is larger than that limit.
	n, err := r.u32()
	if err != nil {
		return "", err
	}
	if int64(n) > int64(r.rem()) {
		return "", errors.New("kodic: string exceeds remaining bytes")
	}
	b, err := r.bytes(int(n))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (r *kodicReader) u16s() ([]uint16, error) {
	n, err := r.count(2)
	if err != nil {
		return nil, err
	}
	out := make([]uint16, n)
	for i := range n {
		v, err := r.u16()
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (r *kodicReader) i16s() ([]int16, error) {
	n, err := r.count(2)
	if err != nil {
		return nil, err
	}
	out := make([]int16, n)
	for i := range n {
		v, err := r.u16()
		if err != nil {
			return nil, err
		}
		out[i] = int16(v)
	}
	return out, nil
}

func (r *kodicReader) u32s() ([]uint32, error) {
	n, err := r.count(4)
	if err != nil {
		return nil, err
	}
	out := make([]uint32, n)
	for i := range n {
		v, err := r.u32()
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (r *kodicReader) lexicon() (KodicLexicon, error) {
	lids, err := r.u16s()
	if err != nil {
		return KodicLexicon{}, err
	}
	rids, err := r.u16s()
	if err != nil {
		return KodicLexicon{}, err
	}
	costs, err := r.i16s()
	if err != nil {
		return KodicLexicon{}, err
	}
	if len(lids) != len(rids) || len(lids) != len(costs) {
		return KodicLexicon{}, errors.New("kodic: lexicon column mismatch")
	}
	offsets, err := r.u32s()
	if err != nil {
		return KodicLexicon{}, err
	}
	if len(offsets) != len(lids)+1 {
		return KodicLexicon{}, errors.New("kodic: feature offset length mismatch")
	}
	blob, err := r.str()
	if err != nil {
		return KodicLexicon{}, err
	}
	feats := make([]string, len(lids))
	for i := range len(lids) {
		s, e := int(offsets[i]), int(offsets[i+1])
		if s > e || e > len(blob) {
			return KodicLexicon{}, errors.New("kodic: feature offset out of bounds")
		}
		feats[i] = blob[s:e]
	}
	return KodicLexicon{LeftID: lids, RightID: rids, Cost: costs, Features: feats}, nil
}

// isKodicStopPOS checks Korean particles/endings dropped in nori-discard/nori-mixed modes.
func isKodicStopPOS(pos string) bool {
	if pos == "" {
		return false
	}
	if strings.HasPrefix(pos, "J") || strings.HasPrefix(pos, "E") {
		return true
	}
	// Symbols, but not Latin (SL), Chinese (SH) or number (SN) words: queries
	// look for those, and nginx를 has no other term with nginx.
	return strings.HasPrefix(pos, "S") && !strings.HasPrefix(pos, "SL") && !strings.HasPrefix(pos, "SH") && !strings.HasPrefix(pos, "SN")
}

// kodicTerms extracts searchable tokens from morphemes according to profile.
func kodicTerms(morphemes []KodicMorpheme, profile Profile) []string {
	var out []string
	for _, m := range morphemes {
		if profile == ProfileNoriDiscard && isKodicStopPOS(m.POS) {
			continue
		}
		surf := strings.ToLower(strings.TrimSpace(m.Surface))
		if surf != "" && hasAlphaNumRune(surf) {
			out = append(out, surf)
		}
		if (profile == ProfileNoriMixed || profile == ProfileNoriDiscard) &&
			(m.Kind == "Compound" || m.Kind == "Inflect" || m.Kind == "Preanalysis") &&
			m.Expr != "" && m.Expr != "*" {
			for _, part := range strings.Split(m.Expr, "+") {
				tok, pos, _ := strings.Cut(part, "/")
				pos, _, _ = strings.Cut(pos, "/")
				if profile == ProfileNoriDiscard && isKodicStopPOS(pos) {
					continue
				}
				low := strings.ToLower(strings.TrimSpace(tok))
				if low != "" && low != surf && hasAlphaNumRune(low) {
					out = append(out, low)
				}
			}
		}
	}
	return out
}

func hasAlphaNumRune(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return true
		}
	}
	return false
}
