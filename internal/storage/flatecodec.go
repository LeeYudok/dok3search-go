package storage

import (
	"bytes"
	"compress/flate"
	"io"
)

// flateCodec bundles a reusable BestSpeed writer, inflater and scratch buffers.
// Allocating a fresh flate.Writer costs ~1 MiB of internal tables, which used
// to dominate build-time garbage when every 16-document block created one.
type flateCodec struct {
	w       *flate.Writer
	r       io.ReadCloser
	src     bytes.Reader
	scratch bytes.Buffer
	out     bytes.Buffer
}

// maxPooledCodecBuf drops codecs whose buffers grew unusually large, so one
// huge block does not pin memory for the life of the process.
const maxPooledCodecBuf = 1 << 20

// codecFree is a small bounded free list (sync.Pool needs an untyped New func).
// A BestSpeed writer holds ~1 MiB of tables, so idle retention stays at a few MiB.
var codecFree = make(chan *flateCodec, 4)

func getFlateCodec() *flateCodec {
	select {
	case c := <-codecFree:
		return c
	default:
		return &flateCodec{}
	}
}

func putFlateCodec(c *flateCodec) {
	if c.scratch.Cap() > maxPooledCodecBuf || c.out.Cap() > maxPooledCodecBuf {
		return
	}
	select {
	case codecFree <- c:
	default:
	}
}

// compress returns a freshly allocated, exactly sized BestSpeed deflate of raw.
func (c *flateCodec) compress(raw []byte) ([]byte, error) {
	c.out.Reset()
	if c.w == nil {
		w, err := flate.NewWriter(&c.out, flate.BestSpeed)
		if err != nil {
			return nil, err
		}
		c.w = w
	} else {
		c.w.Reset(&c.out)
	}
	if _, err := c.w.Write(raw); err != nil {
		return nil, err
	}
	if err := c.w.Close(); err != nil {
		return nil, err
	}
	return bytes.Clone(c.out.Bytes()), nil
}

// inflate decompresses comp into the codec's scratch buffer. The returned slice
// is only valid until the codec is reused or returned to the free list.
func (c *flateCodec) inflate(comp []byte) ([]byte, error) {
	c.src.Reset(comp)
	if c.r == nil {
		c.r = flate.NewReader(&c.src)
	} else if rs, ok := c.r.(flate.Resetter); ok {
		if err := rs.Reset(&c.src, nil); err != nil {
			return nil, err
		}
	} else {
		c.r = flate.NewReader(&c.src)
	}
	c.out.Reset()
	if _, err := c.out.ReadFrom(c.r); err != nil {
		return nil, err
	}
	return c.out.Bytes(), nil
}
