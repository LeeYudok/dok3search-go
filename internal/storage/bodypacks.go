package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// Document bodies live in immutable pack files. The metadata file lists the
// packs in use, oldest first, and a document's body is the one in the newest
// pack that has it. A write adds one pack with the changed bodies under a name
// never used before, so replacing the metadata file is what commits it.

const (
	// legacyBodyPack is the only pack of stores written by 0.4.1 and earlier.
	legacyBodyPack  = "documents_bodies.pack"
	bodyPackPattern = "documents_bodies-*.pack"
	maxMergeBodies  = int64(2) << 30
)

// maxPackDocs bounds one pack. Tests lower it.
var maxPackDocs = 200_000

type bodyPack struct {
	path    string
	version byte
	start   int64
	offsets []uint32
	index   map[string]bodyRef
}

func (p *bodyPack) size() int64 { return int64(p.offsets[len(p.offsets)-1]) }

func openBodyPack(path string) (*bodyPack, error) {
	version, idx, offs, start, err := readBodyPackHeader(path)
	if err != nil {
		return nil, err
	}
	return &bodyPack{path: path, version: version, start: start, offsets: offs, index: idx}, nil
}

// openBodyPacks opens the packs named by the metadata (nil: written before the
// list existed) and removes the files of writes that were never committed.
func (s *Store) openBodyPacks(names []string) error {
	used := map[string]bool{}
	if names == nil {
		names = []string{legacyBodyPack}
	}
	for _, name := range names {
		if name != filepath.Base(name) {
			return domain.NewError(domain.ErrKindStorage, fmt.Sprintf("invalid body pack name %q", name))
		}
		used[name] = true
		p, err := openBodyPack(filepath.Join(s.root, name))
		if errors.Is(err, os.ErrNotExist) {
			s.bodyDamaged.Store(len(s.docs) > 0)
			continue
		}
		if err != nil {
			return err
		}
		s.packs = append(s.packs, p)
	}
	found, err := filepath.Glob(filepath.Join(s.root, bodyPackPattern))
	if err != nil {
		return domain.WrapError(domain.ErrKindStorage, "list body packs", err)
	}
	for _, path := range append(found, filepath.Join(s.root, legacyBodyPack)) {
		name := filepath.Base(path)
		var id uint64
		if _, err := fmt.Sscanf(name, "documents_bodies-%d.pack", &id); err == nil {
			s.nextPack = max(s.nextPack, id+1)
		}
		if !used[name] {
			_ = os.Remove(path)
		}
	}
	return nil
}

func packNames(packs []*bodyPack) []string {
	out := make([]string, len(packs))
	for i, p := range packs {
		out[i] = filepath.Base(p.path)
	}
	return out
}

func findBody(packs []*bodyPack, id string) (*bodyPack, bodyRef, bool) {
	for i := len(packs) - 1; i >= 0; i-- {
		if ref, ok := packs[i].index[id]; ok {
			return packs[i], ref, true
		}
	}
	return nil, bodyRef{}, false
}

// stagePacksLocked writes the bodies for a new document set (sorted by ID) and
// returns the packs it consists of and, of those, the new ones. changed names
// the documents whose body differs from the current packs; nil means all.
// Packs that are not larger than the new one, a third unused, or of the old
// format are merged
// into it, so their number grows only logarithmically. Nothing refers to the
// new files until the metadata is replaced.
func (s *Store) stagePacksLocked(docs []domain.Document, changed map[string]bool, load func(*domain.Document) error) (packs, added []*bodyPack, err error) {
	live := make(map[*bodyPack]int, len(s.packs))
	from := make([]*bodyPack, len(docs)) // nil: goes to the new pack
	count := len(docs)
	if changed != nil {
		for i := range docs {
			if changed[docs[i].ID] {
				continue
			}
			if p, _, ok := findBody(s.packs, docs[i].ID); ok {
				from[i] = p
				live[p]++
				count--
			}
		}
	}
	order := append([]*bodyPack(nil), s.packs...)
	sort.SliceStable(order, func(i, j int) bool { return live[order[i]] < live[order[j]] })
	merged := make(map[*bodyPack]bool)
	bytes := int64(0)
	merge := func(p *bodyPack) {
		size := p.size() / int64(max(len(p.index), 1)) * int64(live[p])
		if live[p] == 0 || merged[p] || count+live[p] > maxPackDocs || bytes+size > maxMergeBodies {
			return
		}
		merged[p] = true
		count += live[p]
		bytes += size
	}
	for _, p := range order {
		if (len(p.index)-live[p])*3 > len(p.index) || p.version == bodyPackV1 {
			merge(p)
		}
	}
	for _, p := range order {
		if live[p] <= count {
			merge(p)
		}
	}
	write := make([]domain.Document, 0, count)
	for i := range docs {
		if from[i] == nil || merged[from[i]] {
			write = append(write, docs[i])
		}
	}
	for _, p := range s.packs {
		if live[p] > 0 && !merged[p] {
			packs = append(packs, p)
		}
	}
	var build func(docs []domain.Document) error
	build = func(docs []domain.Document) error {
		if len(docs) <= maxPackDocs {
			path := filepath.Join(s.root, fmt.Sprintf("documents_bodies-%08d.pack", s.nextPack))
			tmp, idx, offs, start, err := stageBodyPack(path, docs, load, s.originals.text)
			if err == nil {
				if err := renameWithRetry(tmp, path); err != nil {
					_ = os.Remove(tmp)
					return domain.WrapError(domain.ErrKindStorage, "commit body pack", err)
				}
				s.nextPack++
				added = append(added, &bodyPack{path: path, version: bodyPackV2, start: start, offsets: offs, index: idx})
				return nil
			}
			if !errors.Is(err, errPackTooLarge) || len(docs) < 2 {
				return err
			}
		}
		if err := build(docs[:len(docs)/2]); err != nil {
			return err
		}
		return build(docs[len(docs)/2:])
	}
	if len(write) > 0 {
		if err := build(write); err != nil {
			removePacks(added)
			return nil, nil, err
		}
	}
	return append(packs, added...), added, nil
}

func removePacks(packs []*bodyPack) {
	for _, p := range packs {
		_ = os.Remove(p.path)
	}
}

// adoptPacksLocked switches to packs once the metadata naming them is on disk.
// A file that cannot be deleted now is removed at the next start.
func (s *Store) adoptPacksLocked(packs []*bodyPack) {
	used := make(map[*bodyPack]bool, len(packs))
	for _, p := range packs {
		used[p] = true
	}
	for _, p := range s.packs {
		if !used[p] {
			_ = os.Remove(p.path)
		}
	}
	s.packs = packs
}

// BodiesDamaged reports whether a stored body could not be read since the
// store was opened. The next index job then checks every body it keeps.
func (s *Store) BodiesDamaged() bool { return s.bodyDamaged.Load() }

// ClearBodiesDamaged is called once all kept bodies were checked and replaced.
func (s *Store) ClearBodiesDamaged() { s.bodyDamaged.Store(false) }
