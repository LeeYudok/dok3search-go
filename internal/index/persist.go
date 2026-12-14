package index

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

var indexMagic = [8]byte{'D', 'O', 'K', '3', 'I', 'D', 'X', 1}

const segmentFileName = "index.dok3"

// SaveToDir serializes the Snapshot with delta+varint postings and CRC32 footer into dir/index.dok3.
func (s *Snapshot) SaveToDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return domain.WrapError(domain.ErrKindIndex, "create index dir", err)
	}
	payload := encodeSnapshot(s)
	checksum := crc32.ChecksumIEEE(payload)
	var footer [4]byte
	binary.LittleEndian.PutUint32(footer[:], checksum)
	payload = append(payload, footer[:]...)

	dst := filepath.Join(dir, segmentFileName)
	return atomicWriteIndexFile(dst, payload)
}

// LoadFromDir loads and validates dir/index.dok3 into an immutable Snapshot.
func LoadFromDir(dir string, eng *analyzer.Engine) (*Snapshot, error) {
	if eng == nil {
		eng = analyzer.NewBuiltinEngine()
	}
	src := filepath.Join(dir, segmentFileName)
	raw, err := os.ReadFile(src)
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindIndex, "read index segment", err)
	}
	if len(raw) < len(indexMagic)+4 {
		return nil, domain.NewError(domain.ErrKindIndex, "index segment truncated")
	}
	body := raw[:len(raw)-4]
	wantCRC := binary.LittleEndian.Uint32(raw[len(raw)-4:])
	if crc32.ChecksumIEEE(body) != wantCRC {
		return nil, domain.NewError(domain.ErrKindIndex, "index segment CRC32 checksum mismatch")
	}
	snap, err := decodeSnapshot(body)
	if err != nil {
		return nil, err
	}
	if snap.Meta.SchemaVersion != SchemaVersion {
		return nil, domain.NewError(domain.ErrKindIndex, fmt.Sprintf("incompatible index schema version %d (expected %d)", snap.Meta.SchemaVersion, SchemaVersion))
	}
	if snap.AnalyzerVersion != eng.Version() {
		return nil, domain.NewError(domain.ErrKindIndex, fmt.Sprintf("incompatible analyzer version %d (expected %d)", snap.AnalyzerVersion, eng.Version()))
	}
	snap.Embeddings = make([][analyzer.EmbeddingDim]float32, len(snap.Docs))
	for i := range snap.Docs {
		d := &snap.Docs[i]
		snap.Embeddings[i] = eng.EmbedText(d.Title + " " + d.Summary + " " + d.SnippetSource)
	}
	return snap, nil
}

func atomicWriteIndexFile(dst string, data []byte) error {
	tmp := dst + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return domain.WrapError(domain.ErrKindIndex, "create temp index file", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return domain.WrapError(domain.ErrKindIndex, "write temp index file", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return domain.WrapError(domain.ErrKindIndex, "sync temp index file", err)
	}
	// Always close file handle before rename (required on Windows).
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return domain.WrapError(domain.ErrKindIndex, "close temp index file", err)
	}
	delays := []time.Duration{5 * time.Millisecond, 10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond}
	var lastErr error
	for i := 0; i <= len(delays); i++ {
		if err := os.Rename(tmp, dst); err == nil {
			return nil
		} else {
			lastErr = err
			if !errors.Is(err, os.ErrPermission) || i == len(delays) {
				break
			}
			time.Sleep(delays[i])
		}
	}
	_ = os.Remove(tmp)
	return domain.WrapError(domain.ErrKindIndex, "rename temp index file", lastErr)
}

type segWriter struct {
	buf bytes.Buffer
}

func (w *segWriter) uvarint(v uint64) {
	var tmp [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(tmp[:], v)
	_, _ = w.buf.Write(tmp[:n])
}

func (w *segWriter) str(s string) {
	w.uvarint(uint64(len(s)))
	_, _ = w.buf.WriteString(s)
}

func (w *segWriter) boolVal(v bool) {
	if v {
		_ = w.buf.WriteByte(1)
	} else {
		_ = w.buf.WriteByte(0)
	}
}

func encodeSnapshot(s *Snapshot) []byte {
	var w segWriter
	_, _ = w.buf.Write(indexMagic[:])
	w.uvarint(uint64(s.Meta.SchemaVersion))
	w.uvarint(s.AnalyzerVersion)
	w.str(s.Meta.GenerationID)
	w.uvarint(s.Meta.Epoch)
	w.uvarint(s.Meta.AppliedChangeSequence)
	w.uvarint(uint64(s.Meta.AclPolicyVersion))

	// Stored docs.
	w.uvarint(uint64(len(s.Docs)))
	for i := range s.Docs {
		d := &s.Docs[i]
		w.str(d.ID)
		w.str(d.RevisionID)
		w.str(d.SourceID)
		w.str(d.Source)
		w.str(d.Title)
		w.str(d.Summary)
		w.str(d.Category)
		w.boolVal(d.HasTopic)
		if d.HasTopic {
			w.str(d.Topic)
		}
		w.str(d.Tag)
		w.uvarint(uint64(len(d.Tags)))
		for _, t := range d.Tags {
			w.str(t)
		}
		w.str(d.Language)
		w.boolVal(d.HasDate)
		if d.HasDate {
			w.str(d.Date)
		}
		w.boolVal(d.HasSamplePath)
		if d.HasSamplePath {
			w.str(d.SamplePath)
		}
		w.str(d.PathExact)
		w.str(d.Ext)
		w.str(d.AclScope.String())
		w.str(d.SnippetSource)
		w.str(d.Body)
		w.boolVal(d.HasDefaultSec)
		if d.HasDefaultSec {
			w.str(d.DefaultSectionID)
		}
		w.uvarint(uint64(len(d.Sections)))
		for _, sec := range d.Sections {
			w.str(sec.SectionID)
			w.str(sec.Heading)
			w.uvarint(uint64(sec.LineStart))
			w.str(sec.Body)
		}
	}

	// Field lengths & postings (delta + varint).
	for f := range fieldCount {
		lens := s.FieldLens[f]
		w.uvarint(uint64(len(lens)))
		for _, l := range lens {
			w.uvarint(uint64(l))
		}
		postings := s.Postings[f]
		terms := make([]string, 0, len(postings))
		for t := range postings {
			terms = append(terms, t)
		}
		sort.Strings(terms)
		w.uvarint(uint64(len(terms)))
		for _, term := range terms {
			pl := postings[term]
			w.str(term)
			w.uvarint(uint64(len(pl.DocIDs)))
			var prev uint32
			for i, docID := range pl.DocIDs {
				delta := docID - prev
				prev = docID
				w.uvarint(uint64(delta))
				w.uvarint(uint64(pl.Freqs[i]))
			}
		}
	}

	return w.buf.Bytes()
}

type segReader struct {
	data []byte
	pos  int
}

func (r *segReader) uvarint() (uint64, error) {
	v, n := binary.Uvarint(r.data[r.pos:])
	if n <= 0 {
		return 0, domain.NewError(domain.ErrKindIndex, "corrupt varint in index segment")
	}
	r.pos += n
	return v, nil
}

func (r *segReader) str() (string, error) {
	n, err := r.uvarint()
	if err != nil {
		return "", err
	}
	if n > uint64(len(r.data)-r.pos) {
		return "", domain.NewError(domain.ErrKindIndex, "string exceeds index segment bounds")
	}
	out := string(r.data[r.pos : r.pos+int(n)])
	r.pos += int(n)
	return out, nil
}

func (r *segReader) boolVal() (bool, error) {
	if r.pos >= len(r.data) {
		return false, domain.NewError(domain.ErrKindIndex, "unexpected EOF reading bool")
	}
	b := r.data[r.pos]
	r.pos++
	return b != 0, nil
}

func decodeSnapshot(data []byte) (*Snapshot, error) {
	if len(data) < len(indexMagic) || !bytes.Equal(data[:len(indexMagic)], indexMagic[:]) {
		return nil, domain.NewError(domain.ErrKindIndex, "invalid index segment magic")
	}
	r := &segReader{data: data, pos: len(indexMagic)}
	schemaVer, err := r.uvarint()
	if err != nil {
		return nil, err
	}
	analyzerVer, err := r.uvarint()
	if err != nil {
		return nil, err
	}
	genID, err := r.str()
	if err != nil {
		return nil, err
	}
	epoch, err := r.uvarint()
	if err != nil {
		return nil, err
	}
	seq, err := r.uvarint()
	if err != nil {
		return nil, err
	}
	aclVer, err := r.uvarint()
	if err != nil {
		return nil, err
	}

	docCount, err := r.uvarint()
	if err != nil || docCount > 5_000_000 {
		return nil, domain.NewError(domain.ErrKindIndex, "invalid doc count in index segment")
	}
	n := int(docCount)
	snap := &Snapshot{
		Meta: domain.SearchSnapshotMeta{
			GenerationID:          genID,
			Epoch:                 epoch,
			SchemaVersion:         uint32(schemaVer),
			AclPolicyVersion:      uint32(aclVer),
			AppliedChangeSequence: seq,
			ReaderState:           domain.ReaderReady,
		},
		AnalyzerVersion: analyzerVer,
		Docs:            make([]StoredDoc, n),
		DocByID:         make(map[string]uint32, n),
		DocsByScope:     make(map[string][]uint32),
		DocsByPathExact: make(map[string][]uint32),
	}

	for i := range n {
		var d StoredDoc
		if d.ID, err = r.str(); err != nil {
			return nil, err
		}
		if d.RevisionID, err = r.str(); err != nil {
			return nil, err
		}
		if d.SourceID, err = r.str(); err != nil {
			return nil, err
		}
		if d.Source, err = r.str(); err != nil {
			return nil, err
		}
		if d.Title, err = r.str(); err != nil {
			return nil, err
		}
		if d.Summary, err = r.str(); err != nil {
			return nil, err
		}
		if d.Category, err = r.str(); err != nil {
			return nil, err
		}
		if d.HasTopic, err = r.boolVal(); err != nil {
			return nil, err
		}
		if d.HasTopic {
			if d.Topic, err = r.str(); err != nil {
				return nil, err
			}
		}
		if d.Tag, err = r.str(); err != nil {
			return nil, err
		}
		tagLen, err := r.uvarint()
		if err != nil {
			return nil, err
		}
		d.Tags = make([]string, tagLen)
		for ti := range int(tagLen) {
			if d.Tags[ti], err = r.str(); err != nil {
				return nil, err
			}
		}
		if d.Language, err = r.str(); err != nil {
			return nil, err
		}
		if d.HasDate, err = r.boolVal(); err != nil {
			return nil, err
		}
		if d.HasDate {
			if d.Date, err = r.str(); err != nil {
				return nil, err
			}
		}
		if d.HasSamplePath, err = r.boolVal(); err != nil {
			return nil, err
		}
		if d.HasSamplePath {
			if d.SamplePath, err = r.str(); err != nil {
				return nil, err
			}
		}
		if d.PathExact, err = r.str(); err != nil {
			return nil, err
		}
		if d.Ext, err = r.str(); err != nil {
			return nil, err
		}
		scopeStr, err := r.str()
		if err != nil {
			return nil, err
		}
		scope, err := domain.ParseAclScope(scopeStr)
		if err != nil {
			return nil, err
		}
		d.AclScope = scope
		if d.SnippetSource, err = r.str(); err != nil {
			return nil, err
		}
		if d.Body, err = r.str(); err != nil {
			return nil, err
		}
		if d.HasDefaultSec, err = r.boolVal(); err != nil {
			return nil, err
		}
		if d.HasDefaultSec {
			if d.DefaultSectionID, err = r.str(); err != nil {
				return nil, err
			}
		}
		secLen, err := r.uvarint()
		if err != nil {
			return nil, err
		}
		d.Sections = make([]StoredSection, secLen)
		for si := range int(secLen) {
			if d.Sections[si].SectionID, err = r.str(); err != nil {
				return nil, err
			}
			if d.Sections[si].Heading, err = r.str(); err != nil {
				return nil, err
			}
			ls, err := r.uvarint()
			if err != nil {
				return nil, err
			}
			d.Sections[si].LineStart = int(ls)
			if d.Sections[si].Body, err = r.str(); err != nil {
				return nil, err
			}
		}
		d.ExactSymbols = make(map[string]bool)
		for _, w := range analyzer.Words(d.Body) {
			if len(w) <= 128 {
				d.ExactSymbols[strings.ToLower(w)] = true
			}
		}
		for _, sec := range d.Sections {
			for _, w := range analyzer.Words(sec.Heading) {
				if len(w) <= 128 {
					d.ExactSymbols[strings.ToLower(w)] = true
				}
			}
		}

		docID := uint32(i)
		snap.Docs[i] = d
		snap.DocByID[d.ID] = docID
		snap.DocsByScope[scope.String()] = append(snap.DocsByScope[scope.String()], docID)
		if d.PathExact != "" {
			snap.DocsByPathExact[d.PathExact] = append(snap.DocsByPathExact[d.PathExact], docID)
			base := filepath.Base(d.PathExact)
			if base != "" && base != d.PathExact {
				snap.DocsByPathExact[base] = append(snap.DocsByPathExact[base], docID)
			}
		}
	}

	for f := range fieldCount {
		lenCount, err := r.uvarint()
		if err != nil || int(lenCount) != n {
			return nil, domain.NewError(domain.ErrKindIndex, "field length mismatch in index segment")
		}
		lens := make([]uint32, n)
		var total uint64
		for i := range n {
			v, err := r.uvarint()
			if err != nil {
				return nil, err
			}
			lens[i] = uint32(v)
			total += v
		}
		snap.FieldLens[f] = lens
		if n > 0 {
			snap.AvgFieldLen[f] = float64(total) / float64(n)
			if snap.AvgFieldLen[f] < 1.0 {
				snap.AvgFieldLen[f] = 1.0
			}
		}

		termCount, err := r.uvarint()
		if err != nil {
			return nil, err
		}
		postings := make(map[string]PostingList, termCount)
		for range int(termCount) {
			term, err := r.str()
			if err != nil {
				return nil, err
			}
			plLen, err := r.uvarint()
			if err != nil {
				return nil, err
			}
			docIDs := make([]uint32, plLen)
			freqs := make([]uint32, plLen)
			var prev uint32
			for i := range int(plLen) {
				delta, err := r.uvarint()
				if err != nil {
					return nil, err
				}
				freq, err := r.uvarint()
				if err != nil {
					return nil, err
				}
				prev += uint32(delta)
				docIDs[i] = prev
				freqs[i] = uint32(freq)
			}
			postings[term] = PostingList{DocIDs: docIDs, Freqs: freqs}
		}
		snap.Postings[f] = postings
	}

	return snap, nil
}
