package storage

import (
	"bytes"
	"encoding/binary"
	"io"
	"math"
	"os"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// The last byte of the magic is the format version. Packs of version 1 hold every
// text in full; they are still read, and replaced at the next write.
var bodyPackMagic = [8]byte{'D', 'O', 'K', '3', 'B', 'D', 'Y', bodyPackV2}

const (
	bodyPackV1 = 1
	bodyPackV2 = 2

	bodyPackBlockSize = 16
)

var errPackTooLarge = domain.NewError(domain.ErrKindStorage, "body pack would exceed the 4 GiB format limit")

type bodyRef struct {
	blockIdx uint32
	entryIdx uint16
}

// stageBodyPack writes the body pack for docs (sorted by ID) to a temp file for
// path. load, when not nil, fills in bodies the caller kept out of memory; only
// a few blocks are held at a time. Texts that are part of a document's committed
// original, read through original, are not stored again.
func stageBodyPack(path string, docs []domain.Document, load func(*domain.Document) error, original readOriginal) (string, map[string]bodyRef, []uint32, int64, error) {
	n := len(docs)
	blockCount := (n + bodyPackBlockSize - 1) / bodyPackBlockSize
	index := make(map[string]bodyRef, n)
	var idxBytes []byte
	for i := range docs {
		ref := bodyRef{blockIdx: uint32(i / bodyPackBlockSize), entryIdx: uint16(i % bodyPackBlockSize)}
		index[docs[i].ID] = ref
		idxBytes = binary.AppendUvarint(idxBytes, uint64(len(docs[i].ID)))
		idxBytes = append(idxBytes, docs[i].ID...)
		idxBytes = binary.AppendUvarint(idxBytes, uint64(ref.blockIdx))
		idxBytes = binary.AppendUvarint(idxBytes, uint64(ref.entryIdx))
	}
	offsets := make([]uint32, blockCount+1)
	tblStart := int64(20 + len(idxBytes))
	blocksStart := tblStart + int64(len(offsets)*4)

	encode := func(b int) ([]byte, error) {
		lo := b * bodyPackBlockSize
		hi := min(lo+bodyPackBlockSize, n)
		entries := make([]storedBodyEntry, 0, hi-lo)
		for _, d := range docs[lo:hi] {
			if load != nil {
				if err := load(&d); err != nil {
					return nil, err
				}
			}
			entries = append(entries, storedBodyEntry{ID: d.ID, Body: d.Body, Markdown: d.Markdown, Sections: d.Sections, hash: d.ContentHash})
		}
		return encodeBodyBlock(entries, original)
	}

	tmp, err := stageTemp(path, func(f *os.File) error {
		hdr := append(make([]byte, 0, tblStart), bodyPackMagic[:]...)
		hdr = binary.LittleEndian.AppendUint32(hdr, uint32(n))
		hdr = binary.LittleEndian.AppendUint32(hdr, uint32(blockCount))
		hdr = binary.LittleEndian.AppendUint32(hdr, uint32(len(idxBytes)))
		if _, err := f.WriteAt(append(hdr, idxBytes...), 0); err != nil {
			return err
		}
		// Compress a window of blocks in parallel, then write it in order.
		window := 4 * runtime.GOMAXPROCS(0)
		comp := make([][]byte, window)
		errs := make([]error, window)
		var at int64
		for lo := 0; lo < blockCount; lo += window {
			hi := min(lo+window, blockCount)
			var next atomic.Int64
			var wg sync.WaitGroup
			for range min(runtime.GOMAXPROCS(0), hi-lo) {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for {
						i := int(next.Add(1)) - 1
						if i >= hi-lo {
							return
						}
						comp[i], errs[i] = encode(lo + i)
					}
				}()
			}
			wg.Wait()
			for i := range hi - lo {
				if errs[i] != nil {
					return errs[i]
				}
				if _, err := f.WriteAt(comp[i], blocksStart+at); err != nil {
					return err
				}
				at += int64(len(comp[i]))
				if at > math.MaxUint32 {
					return errPackTooLarge
				}
				offsets[lo+i+1] = uint32(at)
			}
		}
		tbl := make([]byte, 0, len(offsets)*4)
		for _, off := range offsets {
			tbl = binary.LittleEndian.AppendUint32(tbl, off)
		}
		_, err := f.WriteAt(tbl, tblStart)
		return err
	})
	if err != nil {
		return "", nil, nil, 0, err
	}
	return tmp, index, offsets, blocksStart, nil
}

func readBodyPackHeader(path string) (byte, map[string]bodyRef, []uint32, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, nil, nil, 0, err
	}
	defer f.Close()

	var hdr [20]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return 0, nil, nil, 0, domain.WrapError(domain.ErrKindStorage, "read body pack header", err)
	}
	version := hdr[7]
	if !bytes.Equal(hdr[:7], bodyPackMagic[:7]) || version < bodyPackV1 || version > bodyPackV2 {
		return 0, nil, nil, 0, domain.NewError(domain.ErrKindStorage, "invalid body pack magic")
	}
	docCount := binary.LittleEndian.Uint32(hdr[8:12])
	blockCount := binary.LittleEndian.Uint32(hdr[12:16])
	idxLen := binary.LittleEndian.Uint32(hdr[16:20])

	idxBytes := make([]byte, idxLen)
	if _, err := io.ReadFull(f, idxBytes); err != nil {
		return 0, nil, nil, 0, domain.WrapError(domain.ErrKindStorage, "read body pack index", err)
	}

	tblBytes := make([]byte, (blockCount+1)*4)
	if _, err := io.ReadFull(f, tblBytes); err != nil {
		return 0, nil, nil, 0, domain.WrapError(domain.ErrKindStorage, "read body pack offsets", err)
	}
	offsets := make([]uint32, blockCount+1)
	for i := range int(blockCount + 1) {
		offsets[i] = binary.LittleEndian.Uint32(tblBytes[i*4 : (i+1)*4])
	}

	index := make(map[string]bodyRef, docCount)
	pos := 0
	for range int(docCount) {
		idLen, n := binary.Uvarint(idxBytes[pos:])
		if n <= 0 || int(idLen) > len(idxBytes)-pos-n {
			return 0, nil, nil, 0, domain.NewError(domain.ErrKindStorage, "corrupt body pack index id")
		}
		pos += n
		id := string(idxBytes[pos : pos+int(idLen)])
		pos += int(idLen)

		bIdx, n := binary.Uvarint(idxBytes[pos:])
		if n <= 0 {
			return 0, nil, nil, 0, domain.NewError(domain.ErrKindStorage, "corrupt body pack block index")
		}
		pos += n
		eIdx, n := binary.Uvarint(idxBytes[pos:])
		if n <= 0 {
			return 0, nil, nil, 0, domain.NewError(domain.ErrKindStorage, "corrupt body pack entry index")
		}
		pos += n
		index[id] = bodyRef{blockIdx: uint32(bIdx), entryIdx: uint16(eIdx)}
	}

	blocksStart := int64(20) + int64(idxLen) + int64(len(tblBytes))
	return version, index, offsets, blocksStart, nil
}

func readBodyPackBlock(path string, version byte, blocksStart int64, offsets []uint32, blockIdx uint32) ([]storedBodyEntry, error) {
	if int(blockIdx)+1 >= len(offsets) {
		return nil, domain.NewError(domain.ErrKindStorage, "body pack block index out of range")
	}
	start := offsets[blockIdx]
	end := offsets[blockIdx+1]
	comp := make([]byte, end-start)
	f, err := os.Open(path)
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "open body pack", err)
	}
	_, rErr := f.ReadAt(comp, blocksStart+int64(start))
	_ = f.Close()
	if rErr != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "read body pack block", rErr)
	}
	return decodeBodyBlock(comp, version)
}
