package storage

import (
	"os"
	"path/filepath"
	"sync"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// packCacheBlocks is how many inflated body pack blocks a rebuild keeps. Workers
// read neighbouring documents, so a few blocks avoid inflating each one 16 times.
const packCacheBlocks = 32

type packBlock struct {
	once    sync.Once
	entries []storedBodyEntry
	err     error
}

// packReader loads bodies from the body pack as it was when the reader was
// made. It opens the file per read: Windows cannot replace an open file.
type packReader struct {
	path    string
	start   int64
	offsets []uint32
	index   map[string]bodyRef

	mu     sync.Mutex
	blocks map[uint32]*packBlock
	order  []uint32
}

func (s *Store) packReaderLocked() *packReader {
	return &packReader{
		path:    filepath.Join(s.root, "documents_bodies.pack"),
		start:   s.bodyStart,
		offsets: s.bodyOffsets,
		index:   s.bodyIndex,
		blocks:  make(map[uint32]*packBlock),
	}
}

func (r *packReader) load(d *domain.Document) error {
	ref, ok := r.index[d.ID]
	if !ok || d.Body != "" {
		return nil
	}
	r.mu.Lock()
	b := r.blocks[ref.blockIdx]
	if b == nil {
		if len(r.order) >= packCacheBlocks {
			delete(r.blocks, r.order[0])
			r.order = r.order[1:]
		}
		b = &packBlock{}
		r.blocks[ref.blockIdx] = b
		r.order = append(r.order, ref.blockIdx)
	}
	r.mu.Unlock()
	b.once.Do(func() { b.entries, b.err = readBodyPackBlock(r.path, r.start, r.offsets, ref.blockIdx) })
	if b.err != nil {
		return b.err
	}
	for i := range b.entries {
		if e := &b.entries[i]; e.ID == d.ID {
			d.Body, d.Markdown, d.Sections = e.Body, e.Markdown, e.Sections
			return nil
		}
	}
	return domain.NewError(domain.ErrKindStorage, "body pack is missing document "+d.ID)
}

// BodyLoader returns a function that fills in the stored body, Markdown and
// sections of a document from ListDocumentMetas or SelectDocuments. It reports
// a body it cannot read, is safe for concurrent use, and is valid until the
// next write to the store.
func (s *Store) BodyLoader() func(*domain.Document) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.root == "" {
		return func(*domain.Document) error { return nil }
	}
	return s.packReaderLocked().load
}

type stashRef struct {
	off    int64
	n      int
	stored bool // unchanged document: read it from the current body pack
}

// BodyStash keeps the bodies of the documents collected by one index job in a
// compressed temporary file, so a job holds only metadata in memory.
type BodyStash struct {
	pack *packReader
	file *os.File

	mu   sync.Mutex
	size int64
	refs map[string]stashRef
}

// NewBodyStash returns nil for an in-memory store, which keeps full documents.
func (s *Store) NewBodyStash() (*BodyStash, error) {
	if s.root == "" {
		return nil, nil
	}
	f, err := createTemp(filepath.Join(s.root, "bodies"))
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return &BodyStash{pack: s.packReaderLocked(), file: f, refs: make(map[string]stashRef)}, nil
}

// Put moves d's body, Markdown and sections to the stash.
func (b *BodyStash) Put(d *domain.Document) error {
	comp, err := encodeBodyBlock([]storedBodyEntry{{ID: d.ID, Body: d.Body, Markdown: d.Markdown, Sections: d.Sections}})
	if err != nil {
		return err
	}
	b.mu.Lock()
	off := b.size
	b.size += int64(len(comp))
	b.mu.Unlock()
	if _, err := b.file.WriteAt(comp, off); err != nil {
		return domain.WrapError(domain.ErrKindStorage, "write body stash", err)
	}
	b.mu.Lock()
	b.refs[d.ID] = stashRef{off: off, n: len(comp)}
	b.mu.Unlock()
	*d = stripHeavyFields(*d)
	return nil
}

// Keep marks d as unchanged: Load reads it from the store's current body pack.
func (b *BodyStash) Keep(d *domain.Document) {
	b.mu.Lock()
	b.refs[d.ID] = stashRef{stored: true}
	b.mu.Unlock()
}

// Readable reports whether the stored body of d can still be read.
func (b *BodyStash) Readable(d domain.Document) bool {
	return b.pack.load(&d) == nil
}

// Load fills in what Put or Keep recorded for d.ID and leaves other documents
// as they are. It is safe for concurrent use.
func (b *BodyStash) Load(d *domain.Document) error {
	b.mu.Lock()
	ref, ok := b.refs[d.ID]
	b.mu.Unlock()
	if !ok {
		return nil
	}
	if ref.stored {
		return b.pack.load(d)
	}
	comp := make([]byte, ref.n)
	if _, err := b.file.ReadAt(comp, ref.off); err != nil {
		return domain.WrapError(domain.ErrKindStorage, "read body stash", err)
	}
	entries, err := decodeBodyBlock(comp)
	if err != nil {
		return err
	}
	if len(entries) != 1 || entries[0].ID != d.ID {
		return domain.NewError(domain.ErrKindStorage, "body stash is missing document "+d.ID)
	}
	d.Body, d.Markdown, d.Sections = entries[0].Body, entries[0].Markdown, entries[0].Sections
	return nil
}

// Close removes the temporary file.
func (b *BodyStash) Close() {
	_ = b.file.Close()
	_ = os.Remove(b.file.Name())
}
