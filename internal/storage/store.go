package storage

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
}

// NewInMemoryStore creates an in-memory document store (no disk I/O).
func NewInMemoryStore(docs []domain.Document) *Store {
	s := &Store{
		docs:            make(map[string]domain.Document, len(docs)),
		filenames:       make(map[string]string),
		originalsMem:    make(map[string][]byte),
		classifications: make(map[string]domain.DocumentClassification),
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
	}

	metaPath := filepath.Join(root, "documents.json")
	if raw, err := os.ReadFile(metaPath); err == nil {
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
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, domain.WrapError(domain.ErrKindStorage, "read documents.json", err)
	}

	// Recover highest sequence from journal.jsonl if ahead of documents.json.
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

// ListDocuments returns a deterministic sorted snapshot of all documents.
func (s *Store) ListDocuments() []domain.Document {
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

// GetDocument fetches a document by ID without ACL filtering (callers enforce ACL).
func (s *Store) GetDocument(id string) (domain.Document, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.docs[id]
	return d, ok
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
	s.docs[doc.ID] = doc
	s.filenames[doc.ID] = filename

	if s.root != "" {
		if err := s.appendJournalLocked(JournalEntry{
			Sequence:    s.seq,
			Op:          "upsert",
			DocumentID:  doc.ID,
			ContentHash: hash,
			TimestampMs: uint64(time.Now().UnixMilli()),
		}); err != nil {
			return 0, err
		}
		if err := s.saveMetaLocked(); err != nil {
			return 0, err
		}
	}
	return s.seq, nil
}

// ReplaceAllBatch stores a full batch of documents efficiently with a single metadata flush.
func (s *Store) ReplaceAllBatch(docs []domain.Document, originals map[string][]byte, filenames map[string]string) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	nextDocs := make(map[string]domain.Document, len(docs))
	nextNames := make(map[string]string, len(docs))
	for _, doc := range docs {
		raw := originals[doc.ID]
		if raw == nil {
			raw = []byte(doc.Body)
		}
		hash := SHA256Hex(raw)
		doc.ContentHash = hash
		if doc.RevisionID == "" {
			doc.RevisionID = "sha256:" + hash
		}
		if s.root != "" {
			if err := s.writeOriginalLocked(hash, raw); err != nil {
				return 0, err
			}
		} else {
			s.originalsMem[hash] = append([]byte(nil), raw...)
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
		nextDocs[doc.ID] = doc
		name := filenames[doc.ID]
		if name == "" {
			name = doc.ID + ".txt"
		}
		nextNames[doc.ID] = name
	}

	s.seq++
	s.docs = nextDocs
	s.filenames = nextNames

	if s.root != "" {
		if err := s.appendJournalLocked(JournalEntry{
			Sequence:    s.seq,
			Op:          "batch_sync",
			DocumentID:  fmt.Sprintf("count:%d", len(docs)),
			TimestampMs: uint64(time.Now().UnixMilli()),
		}); err != nil {
			return 0, err
		}
		if err := s.saveMetaLocked(); err != nil {
			return 0, err
		}
	}
	return s.seq, nil
}

// DeleteDocument removes a document by ID and appends a delete journal entry.
func (s *Store) DeleteDocument(id string) (bool, uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.docs[id]; !ok {
		return false, s.seq, nil
	}
	delete(s.docs, id)
	delete(s.filenames, id)
	delete(s.classifications, id)
	s.seq++

	if s.root != "" {
		if err := s.appendJournalLocked(JournalEntry{
			Sequence:    s.seq,
			Op:          "delete",
			DocumentID:  id,
			TimestampMs: uint64(time.Now().UnixMilli()),
		}); err != nil {
			return false, 0, err
		}
		if err := s.saveMetaLocked(); err != nil {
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

func (s *Store) saveMetaLocked() error {
	docs := make([]domain.Document, 0, len(s.docs))
	for _, d := range s.docs {
		docs = append(docs, d)
	}
	sort.Slice(docs, func(i, j int) bool { return docs[i].ID < docs[j].ID })
	pm := persistedMeta{
		Sequence:  s.seq,
		Documents: docs,
		Filenames: s.filenames,
		ClassMap:  s.classifications,
	}
	raw, err := json.Marshal(pm)
	if err != nil {
		return domain.WrapError(domain.ErrKindStorage, "marshal documents.json", err)
	}
	return AtomicWrite(filepath.Join(s.root, "documents.json"), raw)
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
