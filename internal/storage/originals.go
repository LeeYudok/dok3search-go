package storage

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// Originals (source files and extracted assets) are content-addressed blobs.
// The blobs of one commit share one immutable pack file, so an index job waits
// for the disk once instead of once per file:
//
//	magic | record... | table | tail
//	record = SHA-256 (32) | size (8) | payload
//	table  = SHA-256 (32) | payload offset (8) | size (8), sorted by hash
//	tail   = table offset (8) | count (4) | CRC32 of the table (4) | magic
//
// The top bit of size marks a deflated payload. Stores written before packs
// keep each blob in originals/<2 hex>/<hash>; those files are still read.

var origPackMagic = [8]byte{'D', 'O', 'K', '3', 'O', 'R', 'G', 1}

const (
	origRecordHead = 40
	origTableEntry = 48
	origTailSize   = 24
	origDeflated   = uint64(1) << 63
	// origMaxDeflate skips compression of big blobs, which are mostly archives
	// and images, so storing one does not need a second large buffer.
	origMaxDeflate = 8 << 20
)

type origHash [32]byte

type origEntry struct {
	hash origHash
	off  uint64
	size uint64 // stored length, plus origDeflated
}

func (e origEntry) length() int64 { return int64(e.size &^ origDeflated) }

type origPack struct {
	path    string
	size    int64
	dataEnd int64
	entries []origEntry // sorted by hash
}

func (p *origPack) find(h origHash) (origEntry, bool) {
	i := sort.Search(len(p.entries), func(i int) bool { return bytes.Compare(p.entries[i].hash[:], h[:]) >= 0 })
	if i < len(p.entries) && p.entries[i].hash == h {
		return p.entries[i], true
	}
	return origEntry{}, false
}

// originalPacks stores blobs for one data directory. Blobs passed to put are
// durable, and visible to read, after the next commit.
type originalPacks struct {
	dir string

	writeMu sync.Mutex // guards the staged pack and serializes commits
	file    *os.File
	end     int64
	staged  map[origHash]origEntry
	nextID  uint64

	mu    sync.RWMutex
	packs []*origPack
}

func openOriginalPacks(dir string) (*originalPacks, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "create originals dir", err)
	}
	CleanupStaleTemps(dir)
	names, err := filepath.Glob(filepath.Join(dir, "pack-*.dok3"))
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "list original packs", err)
	}
	o := &originalPacks{dir: dir, nextID: 1}
	for _, name := range names {
		var id uint64
		if _, err := fmt.Sscanf(filepath.Base(name), "pack-%d.dok3", &id); err != nil {
			continue
		}
		o.nextID = max(o.nextID, id+1)
		p, err := openOrigPack(name)
		if err != nil {
			return nil, err
		}
		o.packs = append(o.packs, p)
	}
	o.dropMergedPacks()
	return o, nil
}

// dropMergedPacks removes packs whose blobs all exist in another pack: a crash,
// or a reader on Windows, can keep a merged pack from being deleted.
func (o *originalPacks) dropMergedPacks() {
	sort.Slice(o.packs, func(i, j int) bool { return len(o.packs[i].entries) < len(o.packs[j].entries) })
	kept := o.packs[:0:0]
	for i, p := range o.packs {
		merged := false
		for _, other := range o.packs[i+1:] {
			merged = len(p.entries) > 0
			for _, e := range p.entries {
				if f, ok := other.find(e.hash); !ok || f.size != e.size {
					merged = false
					break
				}
			}
			if merged {
				break
			}
		}
		if !merged || os.Remove(p.path) != nil {
			kept = append(kept, p)
		}
	}
	o.packs = kept
}

func openOrigPack(path string) (*origPack, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "open original pack", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "stat original pack", err)
	}
	p := &origPack{path: path, size: fi.Size()}
	if p.readTable(f) {
		return p, nil
	}
	// A damaged table must not lose the blobs: find them by their records.
	return p, p.scanRecords(f)
}

func (p *origPack) readTable(f *os.File) bool {
	var tail [origTailSize]byte
	tailAt := p.size - origTailSize
	if tailAt < int64(len(origPackMagic)) {
		return false
	}
	if _, err := f.ReadAt(tail[:], tailAt); err != nil || !bytes.Equal(tail[16:], origPackMagic[:]) {
		return false
	}
	at := binary.LittleEndian.Uint64(tail[0:])
	count := int64(binary.LittleEndian.Uint32(tail[8:]))
	if at > uint64(tailAt) || int64(at)+count*origTableEntry != tailAt {
		return false
	}
	table := make([]byte, count*origTableEntry)
	if _, err := f.ReadAt(table, int64(at)); err != nil || crc32.ChecksumIEEE(table) != binary.LittleEndian.Uint32(tail[12:]) {
		return false
	}
	p.entries = make([]origEntry, count)
	for i := range p.entries {
		b := table[i*origTableEntry:]
		e := &p.entries[i]
		copy(e.hash[:], b)
		e.off = binary.LittleEndian.Uint64(b[32:])
		e.size = binary.LittleEndian.Uint64(b[40:])
	}
	p.dataEnd = int64(at)
	return true
}

func (p *origPack) scanRecords(f *os.File) error {
	p.entries = nil
	seen := make(map[origHash]bool)
	at := int64(len(origPackMagic))
	var head [origRecordHead]byte
	for at+origRecordHead <= p.size {
		if _, err := f.ReadAt(head[:], at); err != nil {
			return domain.WrapError(domain.ErrKindStorage, "scan original pack", err)
		}
		e := origEntry{off: uint64(at + origRecordHead), size: binary.LittleEndian.Uint64(head[32:])}
		copy(e.hash[:], head[:])
		if e.length() > p.size-int64(e.off) {
			break
		}
		// The table follows the records and repeats their hashes, so the first
		// occurrence is the real one. Every read checks the SHA-256 anyway.
		if !seen[e.hash] {
			seen[e.hash] = true
			p.entries = append(p.entries, e)
		}
		at = int64(e.off) + e.length()
	}
	p.dataEnd = at
	sortOrigEntries(p.entries)
	return nil
}

func sortOrigEntries(entries []origEntry) {
	sort.Slice(entries, func(i, j int) bool { return bytes.Compare(entries[i].hash[:], entries[j].hash[:]) < 0 })
}

func parseOrigHash(s string) (origHash, bool) {
	var h origHash
	if len(s) != 2*len(h) || strings.ToLower(s) != s {
		return h, false
	}
	_, err := hex.Decode(h[:], []byte(s))
	return h, err == nil
}

func (h origHash) String() string { return hex.EncodeToString(h[:]) }

func (o *originalPacks) lookup(h origHash) (*origPack, origEntry, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	for _, p := range o.packs {
		if e, ok := p.find(h); ok {
			return p, e, true
		}
	}
	return nil, origEntry{}, false
}

// has reports whether the blob is stored or staged.
func (o *originalPacks) has(hash string) bool {
	if h, ok := parseOrigHash(hash); ok {
		if _, _, found := o.lookup(h); found {
			return true
		}
		o.writeMu.Lock()
		_, found := o.staged[h]
		o.writeMu.Unlock()
		if found {
			return true
		}
	}
	_, err := os.Stat(o.loosePath(hash))
	return err == nil
}

// loosePath is where stores written before packs keep a blob.
func (o *originalPacks) loosePath(hash string) string {
	prefix := "00"
	if len(hash) >= 2 {
		prefix = hash[:2]
	}
	return filepath.Join(o.dir, prefix, hash)
}

// read returns a committed blob. Callers verify its SHA-256.
func (o *originalPacks) read(hash string) ([]byte, error) {
	if h, ok := parseOrigHash(hash); ok {
		for {
			p, e, found := o.lookup(h)
			if !found {
				break
			}
			raw, err := p.read(e)
			if errors.Is(err, os.ErrNotExist) {
				// Merged into a newer pack since the lookup?
				if now, _, still := o.lookup(h); still && now != p {
					continue
				}
			}
			return raw, err
		}
	}
	return os.ReadFile(o.loosePath(hash))
}

func (p *origPack) read(e origEntry) ([]byte, error) {
	f, err := os.Open(p.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if n := e.length(); int64(e.off) < 0 || n > p.size || int64(e.off) > p.size-n {
		return nil, domain.NewError(domain.ErrKindStorage, "original pack entry is out of bounds")
	}
	stored := make([]byte, e.length())
	if _, err := f.ReadAt(stored, int64(e.off)); err != nil {
		return nil, err
	}
	if e.size&origDeflated == 0 {
		return stored, nil
	}
	c := getFlateCodec()
	defer putFlateCodec(c)
	raw, err := c.inflate(stored)
	if err != nil {
		return nil, err
	}
	return bytes.Clone(raw), nil
}

// text returns a committed original whose SHA-256 is right. See readOriginal.
func (o *originalPacks) text(hash string, limit int) (string, error) {
	if h, ok := parseOrigHash(hash); ok && limit > 0 {
		if _, e, found := o.lookup(h); !found || e.length() > int64(limit) {
			return "", domain.NewError(domain.ErrKindStorage, "original is not in a pack or too large")
		}
	}
	raw, err := o.read(hash)
	if err != nil {
		// Not wrapped: a missing file is damage here, not a pack merged meanwhile.
		return "", domain.NewError(domain.ErrKindStorage, "read original of a stored body: "+err.Error())
	}
	if SHA256Hex(raw) != hash {
		return "", domain.NewError(domain.ErrKindStorage, "original of a stored body is damaged")
	}
	return string(raw), nil
}

// put stages raw for the next commit unless it is already stored. It is safe
// for concurrent use.
func (o *originalPacks) put(hash string, raw []byte) error {
	h, ok := parseOrigHash(hash)
	if !ok {
		return domain.NewError(domain.ErrKindStorage, "invalid original hash")
	}
	if o.has(hash) {
		return nil
	}
	payload, flag := raw, uint64(0)
	if len(raw) <= origMaxDeflate {
		c := getFlateCodec()
		comp, err := c.compress(raw)
		putFlateCodec(c)
		if err != nil {
			return domain.WrapError(domain.ErrKindStorage, "compress original", err)
		}
		if len(comp) < len(raw) {
			payload, flag = comp, origDeflated
		}
	}

	o.writeMu.Lock()
	defer o.writeMu.Unlock()
	if _, dup := o.staged[h]; dup {
		return nil
	}
	if _, _, dup := o.lookup(h); dup {
		return nil
	}
	if o.file == nil {
		f, err := createTemp(filepath.Join(o.dir, "pack"))
		if err != nil {
			return err
		}
		if _, err := f.Write(origPackMagic[:]); err != nil {
			_ = f.Close()
			_ = os.Remove(f.Name())
			return domain.WrapError(domain.ErrKindStorage, "write original pack", err)
		}
		o.file, o.end, o.staged = f, int64(len(origPackMagic)), make(map[origHash]origEntry)
	}
	e := origEntry{hash: h, off: uint64(o.end + origRecordHead), size: uint64(len(payload)) | flag}
	head := binary.LittleEndian.AppendUint64(append(make([]byte, 0, origRecordHead), h[:]...), e.size)
	if _, err := o.file.WriteAt(head, o.end); err != nil {
		return domain.WrapError(domain.ErrKindStorage, "write original", err)
	}
	if _, err := o.file.WriteAt(payload, int64(e.off)); err != nil {
		return domain.WrapError(domain.ErrKindStorage, "write original", err)
	}
	// Recorded last: a failed write is simply overwritten by the next one.
	o.staged[h] = e
	o.end = int64(e.off) + int64(len(payload))
	return nil
}

// commit makes every staged blob durable in one new pack. Packs no larger than
// the new one are merged into it, so their number grows only logarithmically
// and single-document updates do not pile up files. On failure the staged
// blobs are dropped; the caller's job fails and stores them again.
func (o *originalPacks) commit() error {
	o.writeMu.Lock()
	defer o.writeMu.Unlock()
	if o.file == nil {
		return nil
	}
	f, tmp := o.file, o.file.Name()
	defer func() { o.file, o.staged, o.end = nil, nil, 0 }()

	merged := o.mergeSmallerLocked()

	p := &origPack{dataEnd: o.end, entries: make([]origEntry, 0, len(o.staged))}
	for _, e := range o.staged {
		p.entries = append(p.entries, e)
	}
	sortOrigEntries(p.entries)
	table := make([]byte, 0, len(p.entries)*origTableEntry+origTailSize)
	for _, e := range p.entries {
		table = append(table, e.hash[:]...)
		table = binary.LittleEndian.AppendUint64(table, e.off)
		table = binary.LittleEndian.AppendUint64(table, e.size)
	}
	sum := crc32.ChecksumIEEE(table)
	table = binary.LittleEndian.AppendUint64(table, uint64(o.end))
	table = binary.LittleEndian.AppendUint32(table, uint32(len(p.entries)))
	table = binary.LittleEndian.AppendUint32(table, sum)
	table = append(table, origPackMagic[:]...)
	p.size = o.end + int64(len(table))

	_, err := f.WriteAt(table, o.end)
	if err == nil {
		err = f.Truncate(p.size) // a merge that failed halfway leaves a longer file
	}
	if err == nil {
		err = f.Sync()
	}
	if cErr := f.Close(); err == nil {
		err = cErr
	}
	p.path = filepath.Join(o.dir, fmt.Sprintf("pack-%08d.dok3", o.nextID))
	if err == nil {
		err = renameWithRetry(tmp, p.path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return domain.WrapError(domain.ErrKindStorage, "commit original pack", err)
	}
	o.nextID++

	o.mu.Lock()
	packs := []*origPack{p}
	for _, old := range o.packs {
		if !merged[old] {
			packs = append(packs, old)
		}
	}
	o.packs = packs
	o.mu.Unlock()
	for old := range merged {
		_ = os.Remove(old.path) // a leftover is removed at the next start
	}
	return nil
}

// mergeSmallerLocked copies packs into the staged one, smallest first, while
// they are no larger than it. A pack that cannot be read stays as it is.
func (o *originalPacks) mergeSmallerLocked() map[*origPack]bool {
	o.mu.RLock()
	packs := append([]*origPack(nil), o.packs...)
	o.mu.RUnlock()
	sort.Slice(packs, func(i, j int) bool { return packs[i].size < packs[j].size })
	merged := make(map[*origPack]bool)
	start := int64(len(origPackMagic))
	for _, p := range packs {
		if p.dataEnd > o.end {
			break
		}
		src, err := os.Open(p.path)
		if err != nil {
			continue
		}
		n := p.dataEnd - start
		_, err = io.Copy(io.NewOffsetWriter(o.file, o.end), io.NewSectionReader(src, start, n))
		_ = src.Close()
		if err != nil {
			continue
		}
		for _, e := range p.entries {
			if _, dup := o.staged[e.hash]; !dup {
				e.off += uint64(o.end - start)
				o.staged[e.hash] = e
			}
		}
		o.end += n
		merged[p] = true
	}
	return merged
}
