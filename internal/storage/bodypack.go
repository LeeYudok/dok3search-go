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

var bodyPackMagic = [8]byte{'D', 'O', 'K', '3', 'B', 'D', 'Y', 1}

const bodyPackBlockSize = 16

type bodyRef struct {
	blockIdx uint32
	entryIdx uint16
}

type storedBodyEntry struct {
	ID       string
	Body     string
	Markdown *string
	Sections []domain.DocumentSection
}

func encodeBodyBlock(entries []storedBodyEntry) ([]byte, error) {
	c := getFlateCodec()
	defer putFlateCodec(c)
	raw := &c.scratch
	raw.Reset()
	var tmp [binary.MaxVarintLen64]byte
	putUV := func(v uint64) {
		n := binary.PutUvarint(tmp[:], v)
		_, _ = raw.Write(tmp[:n])
	}
	putStr := func(s string) {
		putUV(uint64(len(s)))
		_, _ = raw.WriteString(s)
	}

	putUV(uint64(len(entries)))
	for i := range entries {
		e := &entries[i]
		putStr(e.ID)
		putStr(e.Body)
		if e.Markdown != nil {
			_ = raw.WriteByte(1)
			putStr(*e.Markdown)
		} else {
			_ = raw.WriteByte(0)
		}
		putUV(uint64(len(e.Sections)))
		for _, sec := range e.Sections {
			putStr(sec.SectionID)
			putStr(sec.Heading)
			putStr(sec.Anchor)
			putUV(uint64(sec.Order))
			putUV(uint64(sec.LineStart))
			putUV(uint64(sec.LineEnd))
			putStr(sec.Body)
		}
	}

	comp, err := c.compress(raw.Bytes())
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "compress body block", err)
	}
	return comp, nil
}

func decodeBodyBlock(compressed []byte) ([]storedBodyEntry, error) {
	c := getFlateCodec()
	defer putFlateCodec(c)
	raw, err := c.inflate(compressed)
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "decompress body block", err)
	}

	pos := 0
	readUV := func() (uint64, error) {
		v, n := binary.Uvarint(raw[pos:])
		if n <= 0 {
			return 0, domain.NewError(domain.ErrKindStorage, "corrupt varint in body block")
		}
		pos += n
		return v, nil
	}
	readStr := func() (string, error) {
		l, err := readUV()
		if err != nil {
			return "", err
		}
		if l > uint64(len(raw)-pos) {
			return "", domain.NewError(domain.ErrKindStorage, "string exceeds body block bounds")
		}
		s := string(raw[pos : pos+int(l)])
		pos += int(l)
		return s, nil
	}

	cnt, err := readUV()
	if err != nil || cnt > 1024 {
		return nil, domain.NewError(domain.ErrKindStorage, "invalid entry count in body block")
	}
	out := make([]storedBodyEntry, cnt)
	for i := range int(cnt) {
		var e storedBodyEntry
		if e.ID, err = readStr(); err != nil {
			return nil, err
		}
		if e.Body, err = readStr(); err != nil {
			return nil, err
		}
		if pos >= len(raw) {
			return nil, domain.NewError(domain.ErrKindStorage, "truncated markdown flag in body block")
		}
		hasMD := raw[pos] != 0
		pos++
		if hasMD {
			md, err := readStr()
			if err != nil {
				return nil, err
			}
			e.Markdown = &md
		}
		secCnt, err := readUV()
		if err != nil || secCnt > 100000 {
			return nil, domain.NewError(domain.ErrKindStorage, "invalid section count in body block")
		}
		if secCnt > 0 {
			e.Sections = make([]domain.DocumentSection, secCnt)
			for si := range int(secCnt) {
				if e.Sections[si].SectionID, err = readStr(); err != nil {
					return nil, err
				}
				if e.Sections[si].Heading, err = readStr(); err != nil {
					return nil, err
				}
				if e.Sections[si].Anchor, err = readStr(); err != nil {
					return nil, err
				}
				ord, err := readUV()
				if err != nil {
					return nil, err
				}
				ls, err := readUV()
				if err != nil {
					return nil, err
				}
				le, err := readUV()
				if err != nil {
					return nil, err
				}
				body, err := readStr()
				if err != nil {
					return nil, err
				}
				e.Sections[si].Order = int(ord)
				e.Sections[si].LineStart = int(ls)
				e.Sections[si].LineEnd = int(le)
				e.Sections[si].Body = body
			}
		}
		out[i] = e
	}
	return out, nil
}

// stageBodyPack writes the body pack for docs (sorted by ID) to a temp file for
// path. load, when not nil, fills in bodies the caller kept out of memory; only
// a few blocks are held at a time.
func stageBodyPack(path string, docs []domain.Document, load func(*domain.Document) error) (string, map[string]bodyRef, []uint32, int64, error) {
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
			entries = append(entries, storedBodyEntry{ID: d.ID, Body: d.Body, Markdown: d.Markdown, Sections: d.Sections})
		}
		return encodeBodyBlock(entries)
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
					return domain.NewError(domain.ErrKindStorage, "body pack would exceed the 4 GiB format limit")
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

func readBodyPackHeader(path string) (map[string]bodyRef, []uint32, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, 0, err
	}
	defer f.Close()

	var hdr [20]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return nil, nil, 0, domain.WrapError(domain.ErrKindStorage, "read body pack header", err)
	}
	if !bytes.Equal(hdr[0:8], bodyPackMagic[:]) {
		return nil, nil, 0, domain.NewError(domain.ErrKindStorage, "invalid body pack magic")
	}
	docCount := binary.LittleEndian.Uint32(hdr[8:12])
	blockCount := binary.LittleEndian.Uint32(hdr[12:16])
	idxLen := binary.LittleEndian.Uint32(hdr[16:20])

	idxBytes := make([]byte, idxLen)
	if _, err := io.ReadFull(f, idxBytes); err != nil {
		return nil, nil, 0, domain.WrapError(domain.ErrKindStorage, "read body pack index", err)
	}

	tblBytes := make([]byte, (blockCount+1)*4)
	if _, err := io.ReadFull(f, tblBytes); err != nil {
		return nil, nil, 0, domain.WrapError(domain.ErrKindStorage, "read body pack offsets", err)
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
			return nil, nil, 0, domain.NewError(domain.ErrKindStorage, "corrupt body pack index id")
		}
		pos += n
		id := string(idxBytes[pos : pos+int(idLen)])
		pos += int(idLen)

		bIdx, n := binary.Uvarint(idxBytes[pos:])
		if n <= 0 {
			return nil, nil, 0, domain.NewError(domain.ErrKindStorage, "corrupt body pack block index")
		}
		pos += n
		eIdx, n := binary.Uvarint(idxBytes[pos:])
		if n <= 0 {
			return nil, nil, 0, domain.NewError(domain.ErrKindStorage, "corrupt body pack entry index")
		}
		pos += n
		index[id] = bodyRef{blockIdx: uint32(bIdx), entryIdx: uint16(eIdx)}
	}

	blocksStart := int64(20) + int64(idxLen) + int64(len(tblBytes))
	return index, offsets, blocksStart, nil
}

func readBodyPackBlock(path string, blocksStart int64, offsets []uint32, blockIdx uint32) ([]storedBodyEntry, error) {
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
	return decodeBodyBlock(comp)
}

func readAllBodyPack(path string, blocksStart int64, offsets []uint32) (map[string]storedBodyEntry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "read body pack file", err)
	}
	blockCount := len(offsets) - 1
	if blockCount <= 0 {
		return map[string]storedBodyEntry{}, nil
	}
	decoded := make([][]storedBodyEntry, blockCount)
	workers := runtime.NumCPU()
	if workers > blockCount {
		workers = blockCount
	}
	if workers < 1 {
		workers = 1
	}
	var firstErr error
	var errMu sync.Mutex
	var wg sync.WaitGroup
	jobs := make(chan int, blockCount)
	for b := range blockCount {
		jobs <- b
	}
	close(jobs)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for b := range jobs {
				lo := blocksStart + int64(offsets[b])
				hi := blocksStart + int64(offsets[b+1])
				if hi > int64(len(raw)) || lo < 0 || lo > hi {
					errMu.Lock()
					if firstErr == nil {
						firstErr = domain.NewError(domain.ErrKindStorage, "body pack block bounds invalid")
					}
					errMu.Unlock()
					return
				}
				entries, err := decodeBodyBlock(raw[lo:hi])
				if err != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					errMu.Unlock()
					return
				}
				decoded[b] = entries
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}

	out := make(map[string]storedBodyEntry, blockCount*bodyPackBlockSize)
	for _, entries := range decoded {
		for _, e := range entries {
			out[e.ID] = e
		}
	}
	return out, nil
}
