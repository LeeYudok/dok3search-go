package storage

import (
	"bytes"
	"encoding/binary"
	"strings"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// A body block holds the texts of a few documents. Most of them repeat: the
// body is part of the Markdown, which is the original file, and the sections
// are parts of the body. Such a text is stored as its place in the other one.
//
//	block    = count | (ID | length | entry)...
//	entry    = source | body | section count | section...
//	section  = ID | heading | anchor | order | first line | last line | text
//	source   = kind (1 byte) | Markdown or SHA-256 of the original
//	text     = 0 | string, or offset+1 | length

const (
	sourceNone         = 0 // the document has no Markdown
	sourceMarkdown     = 1 // the Markdown follows
	sourceOriginal     = 2 // the Markdown is the original
	sourceOriginalBody = 3 // no Markdown, the body is part of the original
)

// maxTextMisses ends the search for sections that are not part of the body, so
// that a large document does not take quadratic time.
const maxTextMisses = 16

type storedBodyEntry struct {
	ID       string
	Body     string
	Markdown *string
	Sections []domain.DocumentSection

	hash   string // of an original to refer to, when encoding
	packed []byte // not unpacked yet, when decoding
}

// readOriginal returns an original after checking its hash. It fails for one that
// takes more than limit bytes in the store, if limit is not zero.
type readOriginal func(hash string, limit int) (string, error)

type blockWriter struct{ buf *bytes.Buffer }

func (w blockWriter) uvarint(v uint64) {
	var tmp [binary.MaxVarintLen64]byte
	_, _ = w.buf.Write(tmp[:binary.PutUvarint(tmp[:], v)])
}

func (w blockWriter) str(s string) {
	w.uvarint(uint64(len(s)))
	_, _ = w.buf.WriteString(s)
}

// place writes that a text of n bytes is at offset at of the other text.
func (w blockWriter) place(at, n int) {
	w.uvarint(uint64(at) + 1)
	w.uvarint(uint64(n))
}

func (w blockWriter) inline(s string) {
	w.uvarint(0)
	w.str(s)
}

// encodeBodyBlock compresses entries. original, when not nil, reads the
// originals the entries may refer to; one that cannot be read is not used.
func encodeBodyBlock(entries []storedBodyEntry, original readOriginal) ([]byte, error) {
	c := getFlateCodec()
	defer putFlateCodec(c)
	c.scratch.Reset()
	var entry bytes.Buffer
	block := blockWriter{&c.scratch}
	block.uvarint(uint64(len(entries)))
	for i := range entries {
		entry.Reset()
		packEntry(blockWriter{&entry}, &entries[i], original)
		block.str(entries[i].ID)
		block.uvarint(uint64(entry.Len()))
		_, _ = c.scratch.Write(entry.Bytes())
	}
	comp, err := c.compress(c.scratch.Bytes())
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "compress body block", err)
	}
	return comp, nil
}

func packEntry(w blockWriter, e *storedBodyEntry, original readOriginal) {
	file := ""
	hash, known := parseOrigHash(e.hash)
	if known && original != nil {
		// A much larger original, such as a PDF, is not the text.
		limit := len(e.Body) + 4096
		if e.Markdown != nil {
			limit += len(*e.Markdown)
		}
		if text, err := original(e.hash, limit); err == nil {
			file = text
		}
	}
	source := byte(sourceNone)
	within := "" // the text the body is looked up in
	switch {
	case e.Markdown != nil && file != "" && *e.Markdown == file:
		source, within = sourceOriginal, file
	case e.Markdown != nil:
		source, within = sourceMarkdown, *e.Markdown
	case file != "" && e.Body != "" && strings.Contains(file, e.Body):
		source, within = sourceOriginalBody, file
	}
	_ = w.buf.WriteByte(source)
	switch source {
	case sourceMarkdown:
		w.str(*e.Markdown)
	case sourceOriginal, sourceOriginalBody:
		_, _ = w.buf.Write(hash[:])
	}
	if at := strings.Index(within, e.Body); at >= 0 && e.Body != "" {
		w.place(at, len(e.Body))
	} else {
		w.inline(e.Body)
	}

	w.uvarint(uint64(len(e.Sections)))
	from, misses := 0, 0
	for _, sec := range e.Sections {
		w.str(sec.SectionID)
		w.str(sec.Heading)
		w.str(sec.Anchor)
		w.uvarint(uint64(sec.Order))
		w.uvarint(uint64(sec.LineStart))
		w.uvarint(uint64(sec.LineEnd))
		at := -1
		if sec.Body != "" && misses < maxTextMisses {
			// Sections follow each other, so the next one starts further on.
			if at = strings.Index(e.Body[from:], sec.Body); at >= 0 {
				at += from
				from = at
			} else if at = strings.Index(e.Body, sec.Body); at < 0 {
				misses++
			}
		}
		if at >= 0 {
			w.place(at, len(sec.Body))
		} else {
			w.inline(sec.Body)
		}
	}
}

type blockReader struct {
	data []byte
	pos  int
}

func (r *blockReader) uvarint() (uint64, error) {
	v, n := binary.Uvarint(r.data[r.pos:])
	if n <= 0 {
		return 0, domain.NewError(domain.ErrKindStorage, "corrupt varint in body block")
	}
	r.pos += n
	return v, nil
}

func (r *blockReader) bytes(n uint64) ([]byte, error) {
	if n > uint64(len(r.data)-r.pos) {
		return nil, domain.NewError(domain.ErrKindStorage, "string exceeds body block bounds")
	}
	out := r.data[r.pos : r.pos+int(n)]
	r.pos += int(n)
	return out, nil
}

func (r *blockReader) str() (string, error) {
	n, err := r.uvarint()
	if err != nil {
		return "", err
	}
	b, err := r.bytes(n)
	return string(b), err
}

// text reads a text that may be part of within.
func (r *blockReader) text(within string) (string, error) {
	at, err := r.uvarint()
	if err != nil {
		return "", err
	}
	if at == 0 {
		return r.str()
	}
	n, err := r.uvarint()
	if err != nil {
		return "", err
	}
	if size := uint64(len(within)); at-1 > size || n > size-(at-1) {
		return "", domain.NewError(domain.ErrKindStorage, "text reference exceeds its source in body block")
	}
	return within[at-1:][:n], nil
}

func (r *blockReader) sections(text func() (string, error)) ([]domain.DocumentSection, error) {
	count, err := r.uvarint()
	if err != nil || count > 100000 {
		return nil, domain.NewError(domain.ErrKindStorage, "invalid section count in body block")
	}
	if count == 0 {
		return nil, nil
	}
	out := make([]domain.DocumentSection, count)
	for i := range out {
		sec := &out[i]
		for _, dst := range []*string{&sec.SectionID, &sec.Heading, &sec.Anchor} {
			if *dst, err = r.str(); err != nil {
				return nil, err
			}
		}
		for _, dst := range []*int{&sec.Order, &sec.LineStart, &sec.LineEnd} {
			v, err := r.uvarint()
			if err != nil {
				return nil, err
			}
			*dst = int(v)
		}
		if sec.Body, err = text(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// decodeBodyBlock reads a block of a pack with the given format version. The
// entries of the current version still have to be unpacked.
func decodeBodyBlock(compressed []byte, version byte) ([]storedBodyEntry, error) {
	c := getFlateCodec()
	defer putFlateCodec(c)
	raw, err := c.inflate(compressed)
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "decompress body block", err)
	}
	if version != bodyPackV1 {
		raw = bytes.Clone(raw) // the entries keep parts of it
	}
	r := &blockReader{data: raw}
	count, err := r.uvarint()
	if err != nil || count > 1024 {
		return nil, domain.NewError(domain.ErrKindStorage, "invalid entry count in body block")
	}
	out := make([]storedBodyEntry, count)
	for i := range out {
		e := &out[i]
		if e.ID, err = r.str(); err != nil {
			return nil, err
		}
		if version == bodyPackV1 {
			if err := r.entryV1(e); err != nil {
				return nil, err
			}
			continue
		}
		n, err := r.uvarint()
		if err != nil {
			return nil, err
		}
		if e.packed, err = r.bytes(n); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// entryV1 reads an entry of version 1, which holds every text in full.
func (r *blockReader) entryV1(e *storedBodyEntry) error {
	var err error
	if e.Body, err = r.str(); err != nil {
		return err
	}
	flag, err := r.bytes(1)
	if err != nil {
		return err
	}
	if flag[0] != 0 {
		md, err := r.str()
		if err != nil {
			return err
		}
		e.Markdown = &md
	}
	e.Sections, err = r.sections(r.str)
	return err
}

// unpack returns the entry with its texts.
func (e storedBodyEntry) unpack(original readOriginal) (storedBodyEntry, error) {
	if e.packed == nil {
		return e, nil
	}
	r := &blockReader{data: e.packed}
	source, err := r.bytes(1)
	if err != nil {
		return e, err
	}
	within := ""
	switch source[0] {
	case sourceNone:
	case sourceMarkdown:
		if within, err = r.str(); err != nil {
			return e, err
		}
		e.Markdown = &within
	case sourceOriginal, sourceOriginalBody:
		b, err := r.bytes(uint64(len(origHash{})))
		if err != nil {
			return e, err
		}
		if original == nil {
			return e, domain.NewError(domain.ErrKindStorage, "body block refers to an original outside a store")
		}
		if within, err = original(origHash(b).String(), 0); err != nil {
			return e, err
		}
		if source[0] == sourceOriginal {
			e.Markdown = &within
		}
	default:
		return e, domain.NewError(domain.ErrKindStorage, "unknown source kind in body block")
	}
	if e.Body, err = r.text(within); err != nil {
		return e, err
	}
	e.Sections, err = r.sections(func() (string, error) { return r.text(e.Body) })
	e.packed = nil
	return e, err
}
