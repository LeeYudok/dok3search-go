package storage

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"io"
	"os"
	"runtime"
	"sync"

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
	var raw bytes.Buffer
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

	var comp bytes.Buffer
	fw, err := flate.NewWriter(&comp, flate.BestSpeed)
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "create flate writer", err)
	}
	if _, err := fw.Write(raw.Bytes()); err != nil {
		_ = fw.Close()
		return nil, domain.WrapError(domain.ErrKindStorage, "compress body block", err)
	}
	if err := fw.Close(); err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "close flate writer", err)
	}
	return comp.Bytes(), nil
}

func decodeBodyBlock(compressed []byte) ([]storedBodyEntry, error) {
	fr := flate.NewReader(bytes.NewReader(compressed))
	raw, err := io.ReadAll(fr)
	_ = fr.Close()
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

func writeBodyPack(path string, docs []domain.Document) (map[string]bodyRef, []uint32, int64, error) {
	n := len(docs)
	blockCount := (n + bodyPackBlockSize - 1) / bodyPackBlockSize
	index := make(map[string]bodyRef, n)
	var idxBuf bytes.Buffer
	var tmp [binary.MaxVarintLen64]byte

	for i := range docs {
		bIdx := uint32(i / bodyPackBlockSize)
		eIdx := uint16(i % bodyPackBlockSize)
		id := docs[i].ID
		index[id] = bodyRef{blockIdx: bIdx, entryIdx: eIdx}

		k := binary.PutUvarint(tmp[:], uint64(len(id)))
		_, _ = idxBuf.Write(tmp[:k])
		_, _ = idxBuf.WriteString(id)
		k = binary.PutUvarint(tmp[:], uint64(bIdx))
		_, _ = idxBuf.Write(tmp[:k])
		k = binary.PutUvarint(tmp[:], uint64(eIdx))
		_, _ = idxBuf.Write(tmp[:k])
	}

	compBlocks := make([][]byte, blockCount)
	if blockCount > 0 {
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
					start := b * bodyPackBlockSize
					end := start + bodyPackBlockSize
					if end > n {
						end = n
					}
					entries := make([]storedBodyEntry, end-start)
					for j := start; j < end; j++ {
						entries[j-start] = storedBodyEntry{
							ID:       docs[j].ID,
							Body:     docs[j].Body,
							Markdown: docs[j].Markdown,
							Sections: docs[j].Sections,
						}
					}
					cb, err := encodeBodyBlock(entries)
					if err != nil {
						errMu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						errMu.Unlock()
						return
					}
					compBlocks[b] = cb
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			return nil, nil, 0, firstErr
		}
	}

	offsets := make([]uint32, blockCount+1)
	var totalBlockBytes uint32
	for b := range blockCount {
		offsets[b] = totalBlockBytes
		totalBlockBytes += uint32(len(compBlocks[b]))
	}
	offsets[blockCount] = totalBlockBytes

	idxBytes := idxBuf.Bytes()
	headerLen := 8 + 4 + 4 + 4
	tblBytesLen := (blockCount + 1) * 4
	blocksStart := int64(headerLen + len(idxBytes) + tblBytesLen)

	var out bytes.Buffer
	out.Grow(int(blocksStart) + int(totalBlockBytes))
	_, _ = out.Write(bodyPackMagic[:])
	var hdr [12]byte
	binary.LittleEndian.PutUint32(hdr[0:4], uint32(n))
	binary.LittleEndian.PutUint32(hdr[4:8], uint32(blockCount))
	binary.LittleEndian.PutUint32(hdr[8:12], uint32(len(idxBytes)))
	_, _ = out.Write(hdr[:])
	_, _ = out.Write(idxBytes)
	var offBuf [4]byte
	for _, off := range offsets {
		binary.LittleEndian.PutUint32(offBuf[:], off)
		_, _ = out.Write(offBuf[:])
	}
	for _, cb := range compBlocks {
		_, _ = out.Write(cb)
	}

	if err := AtomicWrite(path, out.Bytes()); err != nil {
		return nil, nil, 0, err
	}
	return index, offsets, blocksStart, nil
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
