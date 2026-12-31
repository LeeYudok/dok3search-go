package storage

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// JournalEntry records a single durable upsert or delete mutation.
type JournalEntry struct {
	Sequence    uint64 `json:"sequence"`
	Op          string `json:"op"`
	DocumentID  string `json:"document_id"`
	ContentHash string `json:"content_hash,omitempty"`
	TimestampMs uint64 `json:"timestamp_ms"`
}

type persistedMeta struct {
	Sequence  uint64                                   `json:"sequence"`
	Documents []domain.Document                        `json:"documents"`
	Filenames map[string]string                        `json:"filenames,omitempty"`
	ClassMap  map[string]domain.DocumentClassification `json:"classifications,omitempty"`
}

// Store persists document metadata, content-addressed originals, classifications, and a JSONL journal.
// When root is empty, Store operates purely in memory.
type Store struct {
	root            string
	mu              sync.RWMutex
	seq             uint64
	docs            map[string]domain.Document
	filenames       map[string]string
	originalsMem    map[string][]byte
	classifications map[string]domain.DocumentClassification
	bodyIndex       map[string]bodyRef
	bodyOffsets     []uint32
	bodyStart       int64
}

// NewInMemoryStore creates an in-memory document store (no disk I/O).
func NewInMemoryStore(docs []domain.Document) *Store {
	s := &Store{
		docs:            make(map[string]domain.Document, len(docs)),
		filenames:       make(map[string]string),
		originalsMem:    make(map[string][]byte),
		classifications: make(map[string]domain.DocumentClassification),
		bodyIndex:       make(map[string]bodyRef),
	}
	for _, d := range docs {
		s.seq++
		s.docs[d.ID] = d
		if d.Body != "" {
			raw := []byte(d.Body)
			if d.ContentHash == "" {
				d.ContentHash = SHA256Hex(raw)
				s.docs[d.ID] = d
			}
			s.originalsMem[d.ContentHash] = raw
		}
	}
	return s
}

// OpenFileStore opens or initializes a durable Store under root.
func OpenFileStore(root string) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(root, "originals"), 0o755); err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "create storage dir", err)
	}
	CleanupStaleTemps(root)

	s := &Store{
		root:            root,
		docs:            make(map[string]domain.Document),
		filenames:       make(map[string]string),
		classifications: make(map[string]domain.DocumentClassification),
		bodyIndex:       make(map[string]bodyRef),
	}

	gzMetaPath := filepath.Join(root, "documents_meta.json.gz")
	legacyMetaPath := filepath.Join(root, "documents.json")

	if rawGz, err := os.ReadFile(gzMetaPath); err == nil {
		gr, gErr := gzip.NewReader(bytes.NewReader(rawGz))
		if gErr != nil {
			return nil, domain.WrapError(domain.ErrKindStorage, "open documents_meta.json.gz", gErr)
		}
		raw, rErr := io.ReadAll(gr)
		_ = gr.Close()
		if rErr != nil {
			return nil, domain.WrapError(domain.ErrKindStorage, "read documents_meta.json.gz", rErr)
		}
		var pm persistedMeta
		if err := json.Unmarshal(raw, &pm); err != nil {
			return nil, domain.WrapError(domain.ErrKindStorage, "decode documents_meta.json.gz", err)
		}
		s.seq = pm.Sequence
		for _, d := range pm.Documents {
			s.docs[d.ID] = d
		}
		if pm.Filenames != nil {
			s.filenames = pm.Filenames
		}
		if pm.ClassMap != nil {
			s.classifications = pm.ClassMap
		}
		packPath := filepath.Join(root, "documents_bodies.pack")
		if idx, offs, start, pErr := readBodyPackHeader(packPath); pErr == nil {
			s.bodyIndex = idx
			s.bodyOffsets = offs
			s.bodyStart = start
		} else if !errors.Is(pErr, os.ErrNotExist) {
			return nil, pErr
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, domain.WrapError(domain.ErrKindStorage, "read documents_meta.json.gz", err)
	} else if raw, lErr := os.ReadFile(legacyMetaPath); lErr == nil {
		var pm persistedMeta
		if err := json.Unmarshal(raw, &pm); err != nil {
			return nil, domain.WrapError(domain.ErrKindStorage, "decode documents.json", err)
		}
		s.seq = pm.Sequence
		for _, d := range pm.Documents {
			s.docs[d.ID] = d
		}
		if pm.Filenames != nil {
			s.filenames = pm.Filenames
		}
		if pm.ClassMap != nil {
			s.classifications = pm.ClassMap
		}
	} else if !errors.Is(lErr, os.ErrNotExist) {
		return nil, domain.WrapError(domain.ErrKindStorage, "read documents.json", lErr)
	}

	// Recover highest sequence from journal.jsonl if ahead of metadata.
	if jSeq, err := readMaxJournalSeq(filepath.Join(root, "journal.jsonl")); err == nil && jSeq > s.seq {
		s.seq = jSeq
	}
	return s, nil
}

// CurrentSequence returns the latest applied mutation sequence number.
func (s *Store) CurrentSequence() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.seq
}

// DocumentCount returns the number of stored documents.
func (s *Store) DocumentCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.docs)
}

// ListDocumentMetas returns a deterministic sorted snapshot of document metadata without inflating bodies.
func (s *Store) ListDocumentMetas() []domain.Document {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]domain.Document, 0, len(s.docs))
	for _, d := range s.docs {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out
}

// ListDocuments returns a deterministic sorted snapshot of all documents with full bodies and sections.
func (s *Store) ListDocuments() []domain.Document {
	s.mu.RLock()
	out := make([]domain.Document, 0, len(s.docs))
	for _, d := range s.docs {
		out = append(out, d)
	}
	root := s.root
	hasPack := root != "" && len(s.bodyIndex) > 0 && len(s.bodyOffsets) > 1
	bodyStart := s.bodyStart
	bodyOffsets := s.bodyOffsets
	s.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})

	if hasPack {
		packPath := filepath.Join(root, "documents_bodies.pack")
		if bodies, err := readAllBodyPack(packPath, bodyStart, bodyOffsets); err == nil {
			for i := range out {
				if e, ok := bodies[out[i].ID]; ok {
					out[i].Body = e.Body
					out[i].Markdown = e.Markdown
					out[i].Sections = e.Sections
				}
			}
		}
	}
	return out
}

// SelectDocuments returns the documents accepted by keep with full bodies and
// sections, sorted by ID, plus their stored original file names. Unlike
// ListDocuments it reports a body pack read failure instead of returning
// documents with empty bodies, and it reads only the pack blocks that hold
// accepted documents, one block at a time.
func (s *Store) SelectDocuments(keep func(domain.Document) bool) ([]domain.Document, map[string]string, error) {
	s.mu.RLock()
	out := make([]domain.Document, 0)
	names := make(map[string]string)
	refs := make(map[string]bodyRef)
	for id, d := range s.docs {
		if !keep(d) {
			continue
		}
		out = append(out, d)
		if n := s.filenames[id]; n != "" {
			names[id] = n
		}
		if ref, ok := s.bodyIndex[id]; ok && d.Body == "" {
			refs[id] = ref
		}
	}
	root := s.root
	bodyStart := s.bodyStart
	bodyOffsets := s.bodyOffsets
	s.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	if root == "" || len(refs) == 0 || len(bodyOffsets) < 2 {
		return out, names, nil
	}
	pos := make(map[string]int, len(out))
	for i := range out {
		pos[out[i].ID] = i
	}
	byBlock := make(map[uint32][]string)
	for id, ref := range refs {
		byBlock[ref.blockIdx] = append(byBlock[ref.blockIdx], id)
	}
	blocks := make([]uint32, 0, len(byBlock))
	for b := range byBlock {
		blocks = append(blocks, b)
	}
	sort.Slice(blocks, func(i, j int) bool { return blocks[i] < blocks[j] })
	packPath := filepath.Join(root, "documents_bodies.pack")
	for _, b := range blocks {
		entries, err := readBodyPackBlock(packPath, bodyStart, bodyOffsets, b)
		if err != nil {
			return nil, nil, err
		}
		found := make(map[string]storedBodyEntry, len(entries))
		for _, e := range entries {
			found[e.ID] = e
		}
		for _, id := range byBlock[b] {
			e, ok := found[id]
			if !ok {
				return nil, nil, domain.NewError(domain.ErrKindStorage, "body pack is missing document "+id)
			}
			d := &out[pos[id]]
			d.Body = e.Body
			d.Markdown = e.Markdown
			d.Sections = e.Sections
		}
	}
	return out, names, nil
}

// GetDocumentStrict is GetDocument for rebuilds: it reports a body pack read
// failure or a missing body entry instead of returning the document with an
// empty body.
func (s *Store) GetDocumentStrict(id string) (domain.Document, bool, error) {
	s.mu.RLock()
	d, ok := s.docs[id]
	if !ok {
		s.mu.RUnlock()
		return domain.Document{}, false, nil
	}
	root := s.root
	ref, hasRef := s.bodyIndex[id]
	bodyStart := s.bodyStart
	bodyOffsets := s.bodyOffsets
	s.mu.RUnlock()
	if root == "" || !hasRef || d.Body != "" || len(bodyOffsets) < 2 {
		return d, true, nil
	}
	entries, err := readBodyPackBlock(filepath.Join(root, "documents_bodies.pack"), bodyStart, bodyOffsets, ref.blockIdx)
	if err != nil {
		return domain.Document{}, true, err
	}
	for _, e := range entries {
		if e.ID == id {
			d.Body = e.Body
			d.Markdown = e.Markdown
			d.Sections = e.Sections
			return d, true, nil
		}
	}
	return domain.Document{}, true, domain.NewError(domain.ErrKindStorage, "body pack is missing document "+id)
}

// GetDocumentMeta returns a document's metadata without reading its body,
// Markdown or sections from the body pack (they are empty for a persistent
// store), plus the store's mutation sequence at the time of the read.
func (s *Store) GetDocumentMeta(id string) (domain.Document, uint64, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.docs[id]
	return d, s.seq, ok
}

// GetDocument fetches a document by ID without ACL filtering (callers enforce ACL).
func (s *Store) GetDocument(id string) (domain.Document, bool) {
	s.mu.RLock()
	d, ok := s.docs[id]
	if !ok {
		s.mu.RUnlock()
		return domain.Document{}, false
	}
	root := s.root
	ref, hasRef := s.bodyIndex[id]
	bodyStart := s.bodyStart
	bodyOffsets := s.bodyOffsets
	s.mu.RUnlock()

	if root != "" && hasRef && d.Body == "" && len(bodyOffsets) > 1 {
		packPath := filepath.Join(root, "documents_bodies.pack")
		if entries, err := readBodyPackBlock(packPath, bodyStart, bodyOffsets, ref.blockIdx); err == nil {
			if int(ref.entryIdx) < len(entries) && entries[ref.entryIdx].ID == id {
				e := entries[ref.entryIdx]
				d.Body = e.Body
				d.Markdown = e.Markdown
				d.Sections = e.Sections
			} else {
				for _, e := range entries {
					if e.ID == id {
						d.Body = e.Body
						d.Markdown = e.Markdown
						d.Sections = e.Sections
						break
					}
				}
			}
		}
	}
	return d, true
}

// UpsertDocument stores document metadata, original bytes (content-addressed), and appends a journal entry.
func (s *Store) UpsertDocument(doc domain.Document, originalBytes []byte, filename string) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if originalBytes == nil {
		originalBytes = []byte(doc.Body)
	}
	hash := SHA256Hex(originalBytes)
	doc.ContentHash = hash
	if doc.RevisionID == "" {
		doc.RevisionID = "sha256:" + hash
	}
	if filename == "" {
		if doc.SamplePath != nil && *doc.SamplePath != "" {
			filename = filepath.Base(*doc.SamplePath)
		} else {
			filename = doc.ID + ".txt"
		}
	}

	if s.root != "" {
		if err := s.writeOriginalLocked(hash, originalBytes); err != nil {
			return 0, err
		}
	} else {
		s.originalsMem[hash] = append([]byte(nil), originalBytes...)
	}

	s.seq++
	s.filenames[doc.ID] = filename

	if s.root != "" {
		fullDocs := s.loadAllFullDocsLocked()
		fullDocs[doc.ID] = doc
		s.docs[doc.ID] = stripHeavyFields(doc)
		if err := s.persistAllLocked(fullDocs); err != nil {
			return 0, err
		}
		if err := s.appendJournalLocked(JournalEntry{
			Sequence:    s.seq,
			Op:          "upsert",
			DocumentID:  doc.ID,
			ContentHash: hash,
			TimestampMs: uint64(time.Now().UnixMilli()),
		}); err != nil {
			return 0, err
		}
	} else {
		s.docs[doc.ID] = doc
	}
	return s.seq, nil
}

// ReplaceAllBatch stores a full batch of documents efficiently with parallel original writes and block compression.
func (s *Store) ReplaceAllBatch(docs []domain.Document, originals map[string][]byte, filenames map[string]string) (uint64, error) {
	return s.ReplaceAllBatchWithHook(docs, originals, filenames, nil)
}

// ReplaceAllBatchWithHook behaves like ReplaceAllBatch and runs afterCommit
// after the new pack, metadata, and journal entry are written to disk, before
// in-memory state is updated. If afterCommit returns an error, the on-disk
// pack, metadata, and journal are rolled back and in-memory state stays intact.
func (s *Store) ReplaceAllBatchWithHook(docs []domain.Document, originals map[string][]byte, filenames map[string]string, afterCommit func() error) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	type origTask struct {
		hash string
		data []byte
	}
	var origTasks []origTask
	seenHash := make(map[string]bool, len(docs))

	sortedDocs := make([]domain.Document, len(docs))
	copy(sortedDocs, docs)
	sort.Slice(sortedDocs, func(i, j int) bool { return sortedDocs[i].ID < sortedDocs[j].ID })

	nextDocs := make(map[string]domain.Document, len(sortedDocs))
	nextNames := make(map[string]string, len(sortedDocs))

	for i := range sortedDocs {
		doc := &sortedDocs[i]
		raw, hasRaw := originals[doc.ID]
		if !hasRaw && doc.ContentHash != "" && s.hasOriginalLocked(doc.ContentHash) {
			// The original was already stored (PutOriginal during a scan, or an
			// unchanged document carried over by an incremental rescan): keep
			// pointing at it instead of re-deriving an "original" from the body.
			if doc.RevisionID == "" {
				doc.RevisionID = "sha256:" + doc.ContentHash
			}
		} else {
			if raw == nil {
				raw = []byte(doc.Body)
			}
			hash := SHA256Hex(raw)
			doc.ContentHash = hash
			if doc.RevisionID == "" {
				doc.RevisionID = "sha256:" + hash
			}
			if s.root != "" {
				if !seenHash[hash] {
					seenHash[hash] = true
					origTasks = append(origTasks, origTask{hash: hash, data: raw})
				}
			} else {
				s.originalsMem[hash] = append([]byte(nil), raw...)
			}
		}
		// Preserve manual-locked classifications across re-scans.
		if cls, ok := s.classifications[doc.ID]; ok && cls.ManualLocked {
			doc.Summary = cls.Summary
			doc.Category = cls.Category
			doc.Tags = append([]string(nil), cls.Tags...)
			doc.Keywords = append([]string(nil), cls.Keywords...)
			if len(cls.Tags) > 0 {
				doc.Tag = cls.Tags[0]
			}
		}
		if s.root != "" {
			nextDocs[doc.ID] = stripHeavyFields(*doc)
		} else {
			nextDocs[doc.ID] = *doc
		}
		name := filenames[doc.ID]
		if name == "" {
			name = doc.ID + ".txt"
		}
		nextNames[doc.ID] = name
	}

	if s.root != "" && len(origTasks) > 0 {
		// Each blob is written, fsynced and renamed: the cost is I/O latency, not CPU,
		// so overlap more writes than there are cores.
		workers := max(runtime.NumCPU()*4, 16)
		if workers > len(origTasks) {
			workers = len(origTasks)
		}
		if workers < 1 {
			workers = 1
		}
		jobs := make(chan origTask, len(origTasks))
		for _, t := range origTasks {
			jobs <- t
		}
		close(jobs)
		var firstErr error
		var errMu sync.Mutex
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for t := range jobs {
					if err := s.writeOriginalLocked(t.hash, t.data); err != nil {
						errMu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						errMu.Unlock()
						return
					}
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			return 0, firstErr
		}
	}

	nextSeq := s.seq + 1
	if s.root != "" {
		packPath := filepath.Join(s.root, "documents_bodies.pack")
		metaPath := filepath.Join(s.root, "documents_meta.json.gz")

		packBytes, idx, offs, start, err := encodeBodyPack(sortedDocs)
		if err != nil {
			return 0, err
		}
		metaBytes, err := encodeMetaBytes(nextSeq, nextDocs, nextNames, s.classifications)
		if err != nil {
			return 0, err
		}

		packTmp, err := stageTempFile(packPath, packBytes)
		if err != nil {
			return 0, err
		}
		metaTmp, err := stageTempFile(metaPath, metaBytes)
		if err != nil {
			_ = os.Remove(packTmp)
			return 0, err
		}

		packBackup := ""
		if oldPack, err := os.ReadFile(packPath); err == nil {
			if bak, bErr := stageTempFile(packPath, oldPack); bErr == nil {
				packBackup = bak
			} else {
				_ = os.Remove(packTmp)
				_ = os.Remove(metaTmp)
				return 0, bErr
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			_ = os.Remove(packTmp)
			_ = os.Remove(metaTmp)
			return 0, domain.WrapError(domain.ErrKindStorage, "backup documents_bodies.pack", err)
		}

		metaBackup := ""
		if oldMeta, err := os.ReadFile(metaPath); err == nil {
			if bak, bErr := stageTempFile(metaPath, oldMeta); bErr == nil {
				metaBackup = bak
			} else {
				_ = os.Remove(packTmp)
				_ = os.Remove(metaTmp)
				if packBackup != "" {
					_ = os.Remove(packBackup)
				}
				return 0, bErr
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			_ = os.Remove(packTmp)
			_ = os.Remove(metaTmp)
			if packBackup != "" {
				_ = os.Remove(packBackup)
			}
			return 0, domain.WrapError(domain.ErrKindStorage, "backup documents_meta.json.gz", err)
		}

		journalPath := filepath.Join(s.root, "journal.jsonl")
		journalExisted := false
		var origJournalSize int64
		if fi, err := os.Stat(journalPath); err == nil {
			journalExisted = true
			origJournalSize = fi.Size()
		} else if !errors.Is(err, os.ErrNotExist) {
			_ = os.Remove(packTmp)
			_ = os.Remove(metaTmp)
			if packBackup != "" {
				_ = os.Remove(packBackup)
			}
			if metaBackup != "" {
				_ = os.Remove(metaBackup)
			}
			return 0, domain.WrapError(domain.ErrKindStorage, "stat journal.jsonl", err)
		}

		restore := func(restoreMeta, restoreJournal bool) {
			if packBackup != "" {
				_ = renameWithRetry(packBackup, packPath)
			} else {
				_ = os.Remove(packPath)
			}
			if restoreMeta {
				if metaBackup != "" {
					_ = renameWithRetry(metaBackup, metaPath)
				} else {
					_ = os.Remove(metaPath)
				}
			} else if metaBackup != "" {
				_ = os.Remove(metaBackup)
			}
			if restoreJournal {
				if journalExisted {
					_ = os.Truncate(journalPath, origJournalSize)
				} else {
					_ = os.Remove(journalPath)
				}
			}
		}

		if err := renameWithRetry(packTmp, packPath); err != nil {
			_ = os.Remove(packTmp)
			_ = os.Remove(metaTmp)
			if packBackup != "" {
				_ = os.Remove(packBackup)
			}
			if metaBackup != "" {
				_ = os.Remove(metaBackup)
			}
			return 0, domain.WrapError(domain.ErrKindStorage, "commit documents_bodies.pack", err)
		}
		if err := renameWithRetry(metaTmp, metaPath); err != nil {
			_ = os.Remove(metaTmp)
			restore(false, false)
			return 0, domain.WrapError(domain.ErrKindStorage, "commit documents_meta.json.gz", err)
		}
		if err := s.appendJournalLocked(JournalEntry{
			Sequence:    nextSeq,
			Op:          "batch_sync",
			DocumentID:  fmt.Sprintf("count:%d", len(sortedDocs)),
			TimestampMs: uint64(time.Now().UnixMilli()),
		}); err != nil {
			restore(true, false)
			return 0, err
		}
		if afterCommit != nil {
			if err := afterCommit(); err != nil {
				restore(true, true)
				return 0, err
			}
		}

		if packBackup != "" {
			_ = os.Remove(packBackup)
		}
		if metaBackup != "" {
			_ = os.Remove(metaBackup)
		}
		_ = os.Remove(filepath.Join(s.root, "documents.json"))

		s.seq = nextSeq
		s.docs = nextDocs
		s.filenames = nextNames
		s.bodyIndex = idx
		s.bodyOffsets = offs
		s.bodyStart = start
		return s.seq, nil
	}

	if afterCommit != nil {
		if err := afterCommit(); err != nil {
			return 0, err
		}
	}
	s.seq = nextSeq
	s.docs = nextDocs
	s.filenames = nextNames
	return s.seq, nil
}

// DeleteDocument removes a document by ID and appends a delete journal entry.
func (s *Store) DeleteDocument(id string) (bool, uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.docs[id]; !ok {
		return false, s.seq, nil
	}
	var fullDocs map[string]domain.Document
	if s.root != "" {
		fullDocs = s.loadAllFullDocsLocked()
		delete(fullDocs, id)
	}
	delete(s.docs, id)
	delete(s.filenames, id)
	delete(s.classifications, id)
	s.seq++

	if s.root != "" {
		if err := s.persistAllLocked(fullDocs); err != nil {
			return false, 0, err
		}
		if err := s.appendJournalLocked(JournalEntry{
			Sequence:    s.seq,
			Op:          "delete",
			DocumentID:  id,
			TimestampMs: uint64(time.Now().UnixMilli()),
		}); err != nil {
			return false, 0, err
		}
	}
	return true, s.seq, nil
}

// GetOriginal reads the original bytes for doc ID and verifies SHA-256 integrity.
func (s *Store) GetOriginal(id string) (domain.OriginalPayload, error) {
	s.mu.RLock()
	doc, ok := s.docs[id]
	filename := s.filenames[id]
	root := s.root
	memBytes := s.originalsMem[doc.ContentHash]
	s.mu.RUnlock()

	if !ok {
		return domain.OriginalPayload{}, domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("document %q not found", id))
	}
	if filename == "" {
		filename = doc.ID + ".txt"
	}

	var raw []byte
	if root != "" {
		origPath := originalBlobPath(root, doc.ContentHash)
		var err error
		raw, err = os.ReadFile(origPath)
		if err != nil {
			return domain.OriginalPayload{}, domain.WrapError(domain.ErrKindStorage, "read original blob", err)
		}
	} else {
		raw = memBytes
		if raw == nil {
			raw = []byte(doc.Body)
		}
	}

	if doc.ContentHash != "" && SHA256Hex(raw) != doc.ContentHash {
		return domain.OriginalPayload{}, domain.NewError(domain.ErrKindStorage, "original blob SHA-256 integrity check failed")
	}
	return domain.OriginalPayload{Filename: filename, Bytes: raw}, nil
}

// GetAsset reads an extracted asset blob for docID and verifies its SHA-256 integrity.
func (s *Store) GetAsset(docID, assetPath string) (domain.AssetPayload, error) {
	normalized := strings.ReplaceAll(assetPath, "\\", "/")
	cleanPath := strings.TrimPrefix(path.Clean("/"+normalized), "/")
	if cleanPath == "" || cleanPath == "." {
		return domain.AssetPayload{}, domain.NewError(domain.ErrKindInvalidInput, "asset path must not be empty")
	}

	s.mu.RLock()
	doc, ok := s.docs[docID]
	var hash string
	var hasAsset bool
	if ok && doc.Assets != nil {
		hash, hasAsset = doc.Assets[cleanPath]
	}
	root := s.root
	memBytes := s.originalsMem[hash]
	s.mu.RUnlock()

	if !ok {
		return domain.AssetPayload{}, domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("document %q not found", docID))
	}
	if !hasAsset || hash == "" {
		return domain.AssetPayload{}, domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("asset %q not found in document %q", cleanPath, docID))
	}

	var raw []byte
	if root != "" {
		var err error
		raw, err = os.ReadFile(originalBlobPath(root, hash))
		if err != nil {
			return domain.AssetPayload{}, domain.WrapError(domain.ErrKindStorage, "read asset blob", err)
		}
	} else {
		if memBytes == nil {
			return domain.AssetPayload{}, domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("asset blob %q missing", cleanPath))
		}
		raw = append([]byte(nil), memBytes...)
	}

	if SHA256Hex(raw) != hash {
		return domain.AssetPayload{}, domain.NewError(domain.ErrKindStorage, "asset blob SHA-256 integrity check failed")
	}
	return domain.AssetPayload{Filename: path.Base(cleanPath), Bytes: raw}, nil
}

// GetClassification returns stored or rule-derived classification for a document.
func (s *Store) GetClassification(id string) (domain.DocumentClassification, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	doc, ok := s.docs[id]
	if !ok {
		return domain.DocumentClassification{}, false
	}
	if cls, exists := s.classifications[id]; exists {
		return cls, true
	}
	return domain.DocumentClassification{
		DocumentID:   doc.ID,
		Summary:      doc.Summary,
		Category:     doc.Category,
		Tags:         nonNil(doc.Tags),
		Keywords:     nonNil(doc.Keywords),
		Source:       domain.ClassificationRule,
		ManualLocked: false,
		UpdatedAtMs:  0,
		ContentHash:  doc.ContentHash,
	}, true
}

// UpdateClassification updates classification metadata without modifying original bytes.
func (s *Store) UpdateClassification(id string, req domain.UpdateClassificationRequest) (domain.DocumentClassification, domain.Document, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	doc, ok := s.docs[id]
	if !ok {
		return domain.DocumentClassification{}, domain.Document{}, domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("document %q not found", id))
	}

	if req.ResetToRule {
		delete(s.classifications, id)
		cls := domain.DocumentClassification{
			DocumentID:   doc.ID,
			Summary:      doc.Summary,
			Category:     doc.Category,
			Tags:         nonNil(doc.Tags),
			Keywords:     nonNil(doc.Keywords),
			Source:       domain.ClassificationRule,
			ManualLocked: false,
			UpdatedAtMs:  uint64(time.Now().UnixMilli()),
			ContentHash:  doc.ContentHash,
		}
		if s.root != "" {
			if err := s.saveMetaLocked(); err != nil {
				return domain.DocumentClassification{}, domain.Document{}, err
			}
		}
		return cls, doc, nil
	}

	if req.Summary != nil {
		v, err := domain.ValidateClassificationSummary(*req.Summary)
		if err != nil {
			return domain.DocumentClassification{}, domain.Document{}, err
		}
		doc.Summary = v
	}
	if req.Category != nil {
		v, err := domain.ValidateClassificationCategory(*req.Category)
		if err != nil {
			return domain.DocumentClassification{}, domain.Document{}, err
		}
		doc.Category = v
	}
	if req.Tags != nil {
		v, err := domain.NormalizeClassificationTerms("tags", *req.Tags)
		if err != nil {
			return domain.DocumentClassification{}, domain.Document{}, err
		}
		doc.Tags = v
		if len(v) > 0 {
			doc.Tag = v[0]
		}
	}
	if req.Keywords != nil {
		v, err := domain.NormalizeClassificationTerms("keywords", *req.Keywords)
		if err != nil {
			return domain.DocumentClassification{}, domain.Document{}, err
		}
		doc.Keywords = v
	}

	cls := domain.DocumentClassification{
		DocumentID:   doc.ID,
		Summary:      doc.Summary,
		Category:     doc.Category,
		Tags:         nonNil(doc.Tags),
		Keywords:     nonNil(doc.Keywords),
		Source:       domain.ClassificationManual,
		ManualLocked: true,
		UpdatedAtMs:  uint64(time.Now().UnixMilli()),
		ContentHash:  doc.ContentHash,
	}
	s.docs[id] = doc
	s.classifications[id] = cls
	s.seq++

	if s.root != "" {
		if err := s.saveMetaLocked(); err != nil {
			return domain.DocumentClassification{}, domain.Document{}, err
		}
	}
	return cls, doc, nil
}

func stripHeavyFields(d domain.Document) domain.Document {
	d.Body = ""
	d.Markdown = nil
	d.Sections = nil
	return d
}

func (s *Store) loadAllFullDocsLocked() map[string]domain.Document {
	full := make(map[string]domain.Document, len(s.docs))
	for id, d := range s.docs {
		full[id] = d
	}
	if s.root != "" && len(s.bodyIndex) > 0 && len(s.bodyOffsets) > 1 {
		packPath := filepath.Join(s.root, "documents_bodies.pack")
		if bodies, err := readAllBodyPack(packPath, s.bodyStart, s.bodyOffsets); err == nil {
			for id, d := range full {
				if e, ok := bodies[id]; ok {
					d.Body = e.Body
					d.Markdown = e.Markdown
					d.Sections = e.Sections
					full[id] = d
				}
			}
		}
	}
	return full
}

func (s *Store) persistAllLocked(fullDocs map[string]domain.Document) error {
	sorted := make([]domain.Document, 0, len(fullDocs))
	for _, d := range fullDocs {
		sorted = append(sorted, d)
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })

	packPath := filepath.Join(s.root, "documents_bodies.pack")
	idx, offs, start, err := writeBodyPack(packPath, sorted)
	if err != nil {
		return err
	}
	s.bodyIndex = idx
	s.bodyOffsets = offs
	s.bodyStart = start
	return s.saveMetaLocked()
}

// PutOriginal stores raw under its SHA-256 content address (a no-op when that
// blob already exists) and returns the hash. Callers can persist originals as
// they stream through a scan and drop the bytes, then hand ReplaceAllBatch
// documents whose ContentHash names the stored blob and no originals entry.
// It is safe for concurrent use.
func (s *Store) PutOriginal(raw []byte) (string, error) {
	hash := SHA256Hex(raw)
	if s.root != "" {
		if err := s.writeOriginalLocked(hash, raw); err != nil {
			return "", err
		}
		return hash, nil
	}
	s.mu.Lock()
	if _, ok := s.originalsMem[hash]; !ok {
		s.originalsMem[hash] = append([]byte(nil), raw...)
	}
	s.mu.Unlock()
	return hash, nil
}

// hasOriginalLocked reports whether the content-addressed blob exists.
func (s *Store) hasOriginalLocked(hash string) bool {
	if s.root == "" {
		_, ok := s.originalsMem[hash]
		return ok
	}
	_, err := os.Stat(originalBlobPath(s.root, hash))
	return err == nil
}

func (s *Store) writeOriginalLocked(hash string, data []byte) error {
	p := originalBlobPath(s.root, hash)
	if _, err := os.Stat(p); err == nil {
		return nil // Content-addressed blob already exists.
	}
	return AtomicWrite(p, data)
}

func originalBlobPath(root, hash string) string {
	prefix := "00"
	if len(hash) >= 2 {
		prefix = hash[:2]
	}
	return filepath.Join(root, "originals", prefix, hash)
}

func (s *Store) appendJournalLocked(entry JournalEntry) error {
	line, err := json.Marshal(entry)
	if err != nil {
		return domain.WrapError(domain.ErrKindStorage, "marshal journal entry", err)
	}
	line = append(line, '\n')
	f, err := os.OpenFile(filepath.Join(s.root, "journal.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return domain.WrapError(domain.ErrKindStorage, "open journal.jsonl", err)
	}
	_, wErr := f.Write(line)
	sErr := f.Sync()
	cErr := f.Close()
	if wErr != nil {
		return domain.WrapError(domain.ErrKindStorage, "write journal.jsonl", wErr)
	}
	if sErr != nil {
		return domain.WrapError(domain.ErrKindStorage, "sync journal.jsonl", sErr)
	}
	if cErr != nil {
		return domain.WrapError(domain.ErrKindStorage, "close journal.jsonl", cErr)
	}
	return nil
}

func encodeMetaBytes(seq uint64, docMap map[string]domain.Document, filenames map[string]string, classMap map[string]domain.DocumentClassification) ([]byte, error) {
	docs := make([]domain.Document, 0, len(docMap))
	for _, d := range docMap {
		docs = append(docs, stripHeavyFields(d))
	}
	sort.Slice(docs, func(i, j int) bool { return docs[i].ID < docs[j].ID })
	pm := persistedMeta{
		Sequence:  seq,
		Documents: docs,
		Filenames: filenames,
		ClassMap:  classMap,
	}
	raw, err := json.Marshal(pm)
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "marshal documents_meta.json.gz", err)
	}
	var gzBuf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&gzBuf, gzip.BestSpeed)
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "create gzip writer", err)
	}
	if _, err := gw.Write(raw); err != nil {
		_ = gw.Close()
		return nil, domain.WrapError(domain.ErrKindStorage, "compress documents_meta.json.gz", err)
	}
	if err := gw.Close(); err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "close gzip writer", err)
	}
	return gzBuf.Bytes(), nil
}

func (s *Store) saveMetaLocked() error {
	raw, err := encodeMetaBytes(s.seq, s.docs, s.filenames, s.classifications)
	if err != nil {
		return err
	}
	if err := AtomicWrite(filepath.Join(s.root, "documents_meta.json.gz"), raw); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(s.root, "documents.json"))
	return nil
}

func readMaxJournalSeq(path string) (uint64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var maxSeq uint64
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e JournalEntry
		if json.Unmarshal([]byte(line), &e) == nil && e.Sequence > maxSeq {
			maxSeq = e.Sequence
		}
	}
	return maxSeq, scanner.Err()
}

func nonNil(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}
