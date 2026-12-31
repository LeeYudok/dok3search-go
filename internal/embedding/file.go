package embedding

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"hash/crc32"
	"math"
	"os"
	"path/filepath"

	"github.com/LeeYudok/dok3search-go/internal/index"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

// key identifies a vector by the text it was made from, so a changed document
// can never be ranked by its old vector.
type key [sha256.Size]byte

// vector is an int8-quantized embedding; norm is the length of vals.
type vector struct {
	vals []int8
	norm float64
}

func quantize(v []float32) vector {
	peak := 0.0
	for _, x := range v {
		peak = max(peak, math.Abs(float64(x)))
	}
	vals := make([]int8, len(v))
	for i, x := range v {
		vals[i] = int8(math.Round(float64(x) / peak * 127))
	}
	return newVector(vals)
}

func newVector(vals []int8) vector {
	sum := 0.0
	for _, x := range vals {
		sum += float64(x) * float64(x)
	}
	return vector{vals, math.Sqrt(sum)}
}

func (v vector) cosine(q []float32) float64 {
	var sum float32
	for i, x := range v.vals {
		sum += float32(x) * q[i]
	}
	return float64(sum) / v.norm
}

// vectorFile is an append-only cache: a header line naming the model, the
// dimensions and the chunk policy, then fixed-size records
// (key, int8 values, CRC-32). Damaged records are skipped and made again.
type vectorFile struct {
	path    string
	header  []byte
	dims    int
	records int
	f       *os.File
}

func newVectorFile(dir string, cfg Config) (*vectorFile, error) {
	id, err := json.Marshal(struct {
		Format string `json:"format"`
		Model  string `json:"model"`
		Dims   int    `json:"dimensions"`
		Chunk  string `json:"chunk"`
	}{"dok3-vectors-1", cfg.Model, cfg.Dimensions, index.EmbeddingChunk})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(id)
	return &vectorFile{
		path:   filepath.Join(dir, "vectors", hex.EncodeToString(sum[:8])+".vec"),
		header: append(id, '\n'), dims: cfg.Dimensions,
	}, nil
}

func (v *vectorFile) recordSize() int { return sha256.Size + v.dims + 4 }

func (v *vectorFile) encode(k key, vec vector) []byte {
	rec := make([]byte, 0, v.recordSize())
	rec = append(rec, k[:]...)
	for _, x := range vec.vals {
		rec = append(rec, byte(x))
	}
	return binary.LittleEndian.AppendUint32(rec, crc32.ChecksumIEEE(rec))
}

// load returns the stored vectors. A file with another header is replaced.
func (v *vectorFile) load() (map[key]vector, error) {
	out := make(map[key]vector)
	raw, err := os.ReadFile(v.path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	body, ok := bytes.CutPrefix(raw, v.header)
	if !ok {
		if err := os.MkdirAll(filepath.Dir(v.path), 0o755); err != nil {
			return nil, err
		}
		if err := storage.AtomicWrite(v.path, v.header); err != nil {
			return nil, err
		}
		return out, v.open()
	}
	size := v.recordSize()
	whole := len(body) / size
	for i := range whole {
		rec := body[i*size : (i+1)*size]
		data, sum := rec[:size-4], binary.LittleEndian.Uint32(rec[size-4:])
		if crc32.ChecksumIEEE(data) != sum {
			continue
		}
		vals := make([]int8, v.dims)
		for j, b := range data[sha256.Size:] {
			vals[j] = int8(b)
		}
		out[key(data[:sha256.Size])] = newVector(vals)
	}
	v.records = whole
	if whole*size != len(body) { // a write was cut short
		if err := os.Truncate(v.path, int64(len(v.header)+whole*size)); err != nil {
			return nil, err
		}
	}
	return out, v.open()
}

func (v *vectorFile) open() (err error) {
	v.f, err = os.OpenFile(v.path, os.O_WRONLY|os.O_APPEND, 0)
	return err
}

func (v *vectorFile) add(vecs map[key]vector) error {
	if v.f == nil {
		return os.ErrClosed
	}
	var buf []byte
	for k, vec := range vecs {
		buf = append(buf, v.encode(k, vec)...)
	}
	if _, err := v.f.Write(buf); err != nil {
		return err
	}
	v.records += len(vecs)
	return v.f.Sync()
}

// compact rewrites the file with the live vectors only.
func (v *vectorFile) compact(live map[key]vector) error {
	if v.f == nil {
		return os.ErrClosed
	}
	buf := bytes.Clone(v.header)
	for k, vec := range live {
		buf = append(buf, v.encode(k, vec)...)
	}
	// Windows cannot replace an open file.
	_ = v.f.Close()
	v.f = nil
	err := storage.AtomicWrite(v.path, buf)
	if err == nil {
		v.records = len(live)
	}
	if openErr := v.open(); err == nil {
		err = openErr
	}
	return err
}

func (v *vectorFile) close() {
	if v.f != nil {
		_ = v.f.Close()
		v.f = nil
	}
}
