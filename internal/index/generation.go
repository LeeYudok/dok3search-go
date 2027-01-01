package index

import (
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// A generation is a directory with the segments written for it and
// segments.json, which lists every segment the generation consists of. Most of
// them usually belong to the directories of earlier generations. A directory
// without the list (0.4.1 and earlier) is one segment.
const manifestFileName = "segments.json"

type manifest struct {
	GenerationID    string            `json:"generation_id"`
	Epoch           uint64            `json:"epoch"`
	Sequence        uint64            `json:"sequence"`
	AnalyzerVersion uint64            `json:"analyzer_version"`
	Segments        []manifestSegment `json:"segments"`
}

type manifestSegment struct {
	File string `json:"file"`           // "<generation>/<name>"
	Docs int    `json:"docs"`           // including dead ones
	Dead []byte `json:"dead,omitempty"` // bit i: document i is deleted or replaced
}

type manifestEnvelope struct {
	Checksum uint32          `json:"crc32"`
	Manifest json.RawMessage `json:"manifest"`
}

func writeManifest(dir string, m manifest) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return domain.WrapError(domain.ErrKindIndex, "encode segment list", err)
	}
	out, err := json.Marshal(manifestEnvelope{Checksum: crc32.ChecksumIEEE(raw), Manifest: raw})
	if err != nil {
		return domain.WrapError(domain.ErrKindIndex, "encode segment list", err)
	}
	return atomicWriteIndexFile(filepath.Join(dir, manifestFileName), func(w io.Writer) error {
		_, err := w.Write(out)
		return err
	})
}

// readManifest returns false when the generation has no segment list.
func readManifest(dir string) (manifest, bool, error) {
	var m manifest
	raw, err := os.ReadFile(filepath.Join(dir, manifestFileName))
	if errors.Is(err, os.ErrNotExist) {
		return m, false, nil
	}
	if err != nil {
		return m, false, domain.WrapError(domain.ErrKindIndex, "read segment list", err)
	}
	var env manifestEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return m, false, domain.WrapError(domain.ErrKindIndex, "decode segment list", err)
	}
	if crc32.ChecksumIEEE(env.Manifest) != env.Checksum {
		return m, false, domain.NewError(domain.ErrKindIndex, "segment list checksum mismatch")
	}
	if err := json.Unmarshal(env.Manifest, &m); err != nil {
		return m, false, domain.WrapError(domain.ErrKindIndex, "decode segment list", err)
	}
	for _, s := range m.Segments {
		gen, name, ok := strings.Cut(s.File, "/")
		if !ok || gen == "" || name == "" || gen != filepath.Base(gen) || name != filepath.Base(name) || gen == ".." || name == ".." {
			return m, false, domain.NewError(domain.ErrKindIndex, fmt.Sprintf("invalid segment file %q", s.File))
		}
	}
	return m, true, nil
}

// GenerationDirs names the generation directories under root whose files the
// generation uses, itself included.
func GenerationDirs(root, genID string) ([]string, error) {
	m, _, err := readManifest(filepath.Join(root, genID))
	if err != nil {
		return nil, err
	}
	out := []string{genID}
	for _, s := range m.Segments {
		gen, _, _ := strings.Cut(s.File, "/")
		out = append(out, gen)
	}
	return out, nil
}

// LoadFromDir opens the generation in dir, memory-mapping its segments (read
// into memory where mapping is not available).
func LoadFromDir(dir string, eng *analyzer.Engine) (*Snapshot, error) {
	if eng == nil {
		eng = analyzer.NewBuiltinEngine()
	}
	root, genID := filepath.Dir(dir), filepath.Base(dir)
	m, listed, err := readManifest(dir)
	if err != nil {
		return nil, err
	}
	if !listed {
		g, err := openSegmentFile(root, genID+"/"+segmentFileName, eng)
		if err != nil {
			return nil, err
		}
		return snapshotOf(snapshotMeta(g.genID, g.epoch, g.seq), eng, []partSpec{{seg: g}}, []*segment{g})
	}
	if m.AnalyzerVersion != eng.Version() {
		return nil, domain.NewError(domain.ErrKindIndex, fmt.Sprintf("incompatible analyzer version %d (expected %d)", m.AnalyzerVersion, eng.Version()))
	}
	var parts []partSpec
	var opened []*segment
	for _, s := range m.Segments {
		g, err := openSegmentFile(root, s.File, eng)
		if err != nil {
			closeSegments(opened)
			return nil, err
		}
		opened = append(opened, g)
		if len(g.docs) != s.Docs || s.Dead != nil && len(s.Dead) != len(newBitmap(s.Docs)) {
			closeSegments(opened)
			return nil, domain.NewError(domain.ErrKindIndex, fmt.Sprintf("segment %s does not match the segment list", s.File))
		}
		parts = append(parts, partSpec{seg: g, dead: s.Dead})
	}
	return snapshotOf(snapshotMeta(m.GenerationID, m.Epoch, m.Sequence), eng, parts, opened)
}

// snapshotOf is newSnapshot that closes opened when it fails.
func snapshotOf(meta domain.SearchSnapshotMeta, eng *analyzer.Engine, parts []partSpec, opened []*segment) (*Snapshot, error) {
	s, err := newSnapshot(meta, eng.Version(), parts)
	if err != nil {
		closeSegments(opened)
	}
	return s, err
}

func openSegmentFile(root, file string, eng *analyzer.Engine) (*segment, error) {
	path := filepath.Join(root, filepath.FromSlash(file))
	if err := checkSegmentFile(path); err != nil {
		return nil, err
	}
	raw, unmap, err := mapFileReadOnly(path)
	if err != nil {
		return nil, err
	}
	g, err := openSegmentBytes(raw, unmap, eng)
	if err != nil {
		if unmap != nil {
			_ = unmap()
		}
		return nil, err
	}
	g.file = file
	return g, nil
}

// BuildSnapshotInDir writes docs as a new generation to dir and returns a
// Snapshot served from its files. load reads the bodies of documents that
// carry only metadata; it may be nil.
func BuildSnapshotInDir(dir, genID string, epoch, seq uint64, eng *analyzer.Engine, docs []domain.Document, load LoadBody) (*Snapshot, error) {
	return writeGeneration(dir, snapshotMeta(genID, epoch, seq), eng, nil, docs, load)
}

// BuildNext writes the generation that follows the active one to dir. docs is
// the complete new document set; changed names the documents whose text or
// metadata differ from the active generation. Only those, and the documents of
// segments small enough to merge with them, are indexed again.
func (idx *Index) BuildNext(dir, genID string, epoch, seq uint64, docs []domain.Document, changed map[string]bool, load LoadBody) (*Snapshot, error) {
	prev := idx.acquire()
	defer prev.release()
	keep, build := planUpdate(prev, docs, changed)
	return writeGeneration(dir, snapshotMeta(genID, epoch, seq), idx.engine, keep, build, load)
}

// maxMergeBytes keeps a merge from producing a segment near the format limit.
const maxMergeBytes = 2 << 30

// planUpdate decides which segments of prev stay, with their dead documents,
// and which documents go into a new segment. A segment is merged into the new
// one when it is not larger, so their number grows only logarithmically, or
// when a third of it is dead.
func planUpdate(prev *Snapshot, docs []domain.Document, changed map[string]bool) ([]partSpec, []domain.Document) {
	wanted := make(map[string]bool, len(docs)) // ID → still served by a kept segment
	for i := range docs {
		wanted[docs[i].ID] = false
	}
	type cand struct {
		spec partSpec
		live int
	}
	var cands []cand
	kept := 0
	for i := range prev.parts {
		p := &prev.parts[i]
		c := cand{spec: partSpec{seg: p.segment, dead: newBitmap(len(p.docs))}}
		for id := range uint32(len(p.docs)) {
			docID := p.docs[id].ID
			_, exists := wanted[docID]
			if p.dead.has(id) || !exists || changed[docID] || p.file == "" {
				c.spec.dead.set(id)
				continue
			}
			wanted[docID] = true
			c.live++
		}
		if c.live == len(p.docs) {
			c.spec.dead = nil
		}
		kept += c.live
		if c.live > 0 {
			cands = append(cands, c)
		}
	}
	count, bytes := len(wanted)-kept, 0
	merged := make([]bool, len(cands))
	order := make([]int, len(cands))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return cands[order[a]].live < cands[order[b]].live })
	merge := func(i int) {
		c := cands[i]
		n := len(c.spec.seg.docs)
		size := len(c.spec.seg.segData) / n * c.live
		if merged[i] || count+c.live > maxSegmentDocs || bytes+size > maxMergeBytes {
			return
		}
		merged[i] = true
		count += c.live
		bytes += size
		for id := range uint32(n) {
			if !c.spec.dead.has(id) {
				wanted[c.spec.seg.docs[id].ID] = false
			}
		}
	}
	for _, i := range order {
		if n := len(cands[i].spec.seg.docs); (n-cands[i].live)*3 > n {
			merge(i)
		}
	}
	for _, i := range order {
		if cands[i].live <= count {
			merge(i)
		}
	}
	var keep []partSpec
	for i, c := range cands {
		if !merged[i] {
			keep = append(keep, c.spec)
		}
	}
	build := make([]domain.Document, 0, count)
	for i := range docs {
		if !wanted[docs[i].ID] {
			build = append(build, docs[i])
		}
	}
	return keep, build
}

func writeGeneration(dir string, meta domain.SearchSnapshotMeta, eng *analyzer.Engine, keep []partSpec, docs []domain.Document, load LoadBody) (*Snapshot, error) {
	if eng == nil {
		eng = analyzer.NewBuiltinEngine()
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, domain.WrapError(domain.ErrKindIndex, "create index dir", err)
	}
	built, err := buildSegments(dir, meta, eng, docs, load, runMemory)
	if err != nil {
		return nil, err
	}
	m := manifest{
		GenerationID: meta.GenerationID, Epoch: meta.Epoch, Sequence: meta.AppliedChangeSequence,
		AnalyzerVersion: eng.Version(), Segments: []manifestSegment{},
	}
	parts := append(append([]partSpec(nil), keep...), liveParts(built)...)
	for _, p := range parts {
		m.Segments = append(m.Segments, manifestSegment{File: p.seg.file, Docs: len(p.seg.docs), Dead: p.dead})
	}
	if err := writeManifest(dir, m); err != nil {
		closeSegments(built)
		return nil, err
	}
	return snapshotOf(meta, eng, parts, built)
}
