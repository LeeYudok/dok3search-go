package index

import (
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// scratch holds the intermediate output of one build: compressed bodies,
// sections, posting runs and merged fields. It is a temporary file for a build
// that goes to disk, so the build's memory does not grow with the corpus, and a
// byte slice for a purely in-memory index. Appends may run concurrently; a read
// starts after the appends it depends on.
type scratch struct {
	mu   sync.Mutex
	size int64
	mem  []byte
	file *os.File
}

func newFileScratch(dir string) (*scratch, error) {
	f, err := os.Create(filepath.Join(dir, "build.tmp"))
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindIndex, "create index build file", err)
	}
	return &scratch{file: f}, nil
}

// close releases the scratch data; a file is closed before it is removed
// (required on Windows).
func (s *scratch) close() {
	s.mem = nil
	if s.file != nil {
		_ = s.file.Close()
		_ = os.Remove(s.file.Name())
	}
}

type span struct{ off, n int64 }

func (s *scratch) append(p []byte) (span, error) {
	s.mu.Lock()
	at := span{off: s.size, n: int64(len(p))}
	s.size += at.n
	if s.file == nil {
		s.mem = append(s.mem, p...)
		s.mu.Unlock()
		return at, nil
	}
	s.mu.Unlock()
	if _, err := s.file.WriteAt(p, at.off); err != nil {
		return span{}, domain.WrapError(domain.ErrKindIndex, "write index build file", err)
	}
	return at, nil
}

func (s *scratch) readAt(p []byte, off int64) error {
	if s.file == nil {
		s.mu.Lock() // a concurrent append may move the slice
		copy(p, s.mem[off:])
		s.mu.Unlock()
		return nil
	}
	if _, err := s.file.ReadAt(p, off); err != nil {
		return domain.WrapError(domain.ErrKindIndex, "read index build file", err)
	}
	return nil
}

// pieces is one logical byte stream stored as scratch spans.
type pieces struct {
	spans []span
	size  int64
}

// pieceWriter buffers a stream and appends it to the scratch in pieces, so many
// streams can be written at the same time.
type pieceWriter struct {
	s   *scratch
	buf []byte
	out pieces
}

const pieceSize = 64 << 10

func newPieceWriter(s *scratch) *pieceWriter {
	return &pieceWriter{s: s}
}

func (w *pieceWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	w.out.size += int64(len(p))
	if len(w.buf) >= pieceSize {
		return len(p), w.flush()
	}
	return len(p), nil
}

func (w *pieceWriter) flush() error {
	if len(w.buf) == 0 {
		return nil
	}
	at, err := w.s.append(w.buf)
	w.buf = w.buf[:0]
	if err != nil {
		return err
	}
	w.out.spans = append(w.out.spans, at)
	return nil
}

// finish flushes the stream and returns where it is stored.
func (w *pieceWriter) finish() (pieces, error) {
	err := w.flush()
	w.buf = nil
	return w.out, err
}

// spanReader reads scratch spans back in order.
type spanReader struct {
	s     *scratch
	spans []span
	pos   int64 // bytes already read of spans[0]
}

func (r *spanReader) Read(p []byte) (int, error) {
	for len(r.spans) > 0 && r.pos == r.spans[0].n {
		r.spans, r.pos = r.spans[1:], 0
	}
	if len(r.spans) == 0 {
		return 0, io.EOF
	}
	n := min(int64(len(p)), r.spans[0].n-r.pos)
	if err := r.s.readAt(p[:n], r.spans[0].off+r.pos); err != nil {
		return 0, err
	}
	r.pos += n
	return int(n), nil
}
