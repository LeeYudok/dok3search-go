package index

import (
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// SchemaVersion matches dok3-index schema v5.
const SchemaVersion uint32 = 5

const (
	fieldTitle = iota
	fieldTitleChosung
	fieldSymbols
	fieldTagsText
	fieldPathText
	fieldSummary
	fieldBody
	fieldBodyNgram
	fieldCount
)

var fieldWeights = [fieldCount]float64{
	fieldTitle:        4.0,
	fieldTitleChosung: 3.0,
	fieldSymbols:      3.0,
	fieldTagsText:     2.5,
	fieldPathText:     2.0,
	fieldSummary:      1.5,
	fieldBody:         1.0,
	fieldBodyNgram:    0.35,
}

// PostingList stores parallel sorted docIDs and term frequencies for one term in one field.
type PostingList struct {
	DocIDs []uint32
	Freqs  []uint32
}

// StoredSection stores bounded section metadata for fast hit section matching.
type StoredSection struct {
	SectionID string
	Heading   string
	LineStart int
	Body      string
}

// StoredDoc holds metadata needed to render SearchHit and LookupFiles without extra I/O.
type StoredDoc struct {
	ID               string
	RevisionID       string
	SourceID         string
	Source           string
	Title            string
	Summary          string
	Category         string
	Topic            string
	HasTopic         bool
	Tag              string
	Tags             []string
	Language         string
	Date             string
	HasDate          bool
	SamplePath       string
	HasSamplePath    bool
	PathExact        string
	Ext              string
	AclScope         domain.AclScope
	SnippetSource    string
	Body             string
	DefaultSectionID string
	HasDefaultSec    bool
	Sections         []StoredSection
	ExactSymbols     map[string]bool
}

// Snapshot is an immutable, lock-free searchable index state.
type Snapshot struct {
	Meta            domain.SearchSnapshotMeta
	AnalyzerVersion uint64
	Docs            []StoredDoc
	DocByID         map[string]uint32
	DocsByScope     map[string][]uint32
	DocsByPathExact map[string][]uint32
	Postings        [fieldCount]map[string]PostingList
	FieldLens       [fieldCount][]uint32
	AvgFieldLen     [fieldCount]float64
	Embeddings      [][analyzer.EmbeddingDim]float32
}

// Index provides lock-free concurrent search over atomic Snapshots and serialized commits.
type Index struct {
	engine  *analyzer.Engine
	snap    atomic.Pointer[Snapshot]
	writeMu sync.Mutex
	staging map[string]domain.Document
	genID   string
	epoch   uint64
	seq     uint64
}

// NewInMemory creates an empty in-memory Index with the given generation ID and analyzer engine.
func NewInMemory(genID string, eng *analyzer.Engine) *Index {
	if eng == nil {
		eng = analyzer.NewBuiltinEngine()
	}
	if genID == "" {
		genID = "gen-inmemory-000001"
	}
	idx := &Index{
		engine:  eng,
		staging: make(map[string]domain.Document),
		genID:   genID,
		epoch:   1,
	}
	empty := BuildSnapshot(genID, 1, 0, eng, nil)
	idx.snap.Store(empty)
	return idx
}

// Engine returns the index's analyzer engine.
func (idx *Index) Engine() *analyzer.Engine {
	return idx.engine
}

// Snapshot returns the current immutable search snapshot lock-free.
func (idx *Index) Snapshot() *Snapshot {
	return idx.snap.Load()
}

// SnapshotMeta returns the metadata of the currently active snapshot.
func (idx *Index) SnapshotMeta() domain.SearchSnapshotMeta {
	return idx.snap.Load().Meta
}

// DocCount returns the number of documents in the active snapshot.
func (idx *Index) DocCount() int {
	return len(idx.snap.Load().Docs)
}

// SwapSnapshot atomically replaces the active search snapshot (used by Blue-Green indexmgr).
func (idx *Index) SwapSnapshot(s *Snapshot) {
	if s != nil {
		idx.snap.Store(s)
	}
}

// UpsertDocument stages a document for the next Commit.
func (idx *Index) UpsertDocument(doc domain.Document) {
	idx.writeMu.Lock()
	defer idx.writeMu.Unlock()
	idx.staging[doc.ID] = doc
}

// DeleteDocument removes a document from staging for the next Commit.
func (idx *Index) DeleteDocument(id string) {
	idx.writeMu.Lock()
	defer idx.writeMu.Unlock()
	delete(idx.staging, id)
}

// Commit builds a new immutable Snapshot from staged documents and swaps it atomically.
func (idx *Index) Commit(seq *uint64) *Snapshot {
	idx.writeMu.Lock()
	defer idx.writeMu.Unlock()
	if seq != nil {
		idx.seq = *seq
	} else {
		idx.seq++
	}
	idx.epoch++
	docs := make([]domain.Document, 0, len(idx.staging))
	for _, d := range idx.staging {
		docs = append(docs, d)
	}
	snap := BuildSnapshot(idx.genID, idx.epoch, idx.seq, idx.engine, docs)
	idx.snap.Store(snap)
	return snap
}

// BuildSnapshot constructs a fresh immutable Snapshot from a slice of documents.
func BuildSnapshot(genID string, epoch, seq uint64, eng *analyzer.Engine, docs []domain.Document) *Snapshot {
	if eng == nil {
		eng = analyzer.NewBuiltinEngine()
	}
	sorted := make([]domain.Document, len(docs))
	copy(sorted, docs)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].ID < sorted[j].ID
	})

	n := len(sorted)
	snap := &Snapshot{
		Meta: domain.SearchSnapshotMeta{
			GenerationID:          genID,
			Epoch:                 epoch,
			SchemaVersion:         SchemaVersion,
			AclPolicyVersion:      1,
			AppliedChangeSequence: seq,
			ReaderState:           domain.ReaderReady,
		},
		AnalyzerVersion: eng.Version(),
		Docs:            make([]StoredDoc, n),
		DocByID:         make(map[string]uint32, n),
		DocsByScope:     make(map[string][]uint32),
		DocsByPathExact: make(map[string][]uint32),
		Embeddings:      make([][analyzer.EmbeddingDim]float32, n),
	}
	for f := range fieldCount {
		snap.Postings[f] = make(map[string]PostingList)
		snap.FieldLens[f] = make([]uint32, n)
	}

	var totalLen [fieldCount]uint64
	optsNoGram := analyzer.AnalyzeOptions{SplitIdentifiers: true, CharNgrams: false}
	optsFull := analyzer.AnalyzeOptions{SplitIdentifiers: true, CharNgrams: true}

	for i := range sorted {
		doc := &sorted[i]
		docID := uint32(i)
		snap.DocByID[doc.ID] = docID
		scopeKey := doc.AclScope.String()
		snap.DocsByScope[scopeKey] = append(snap.DocsByScope[scopeKey], docID)

		pathExact := ""
		if doc.SamplePath != nil && *doc.SamplePath != "" {
			pathExact = normalizePath(*doc.SamplePath)
		} else if doc.SourceURI != "" {
			pathExact = normalizePath(strings.TrimPrefix(doc.SourceURI, "file:///"))
		}
		if pathExact != "" {
			snap.DocsByPathExact[pathExact] = append(snap.DocsByPathExact[pathExact], docID)
			base := filepath.Base(pathExact)
			if base != "" && base != pathExact {
				snap.DocsByPathExact[base] = append(snap.DocsByPathExact[base], docID)
			}
		}

		ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(pathExact), "."))
		storedSections := buildStoredSections(doc.Sections)
		var cands []analyzer.SectionCandidate
		for _, s := range storedSections {
			cands = append(cands, analyzer.SectionCandidate{
				SectionID: s.SectionID,
				Heading:   s.Heading,
				Body:      s.Body,
			})
		}
		defSec, hasDefSec := analyzer.SelectMatchedSectionID(eng, "", cands)

		bodyText := effectiveBody(doc)
		exactSyms := extractExactTokens(bodyText, doc.Sections)

		sd := StoredDoc{
			ID:               doc.ID,
			RevisionID:       doc.RevisionID,
			SourceID:         doc.SourceID,
			Source:           doc.Source,
			Title:            doc.Title,
			Summary:          doc.Summary,
			Category:         doc.Category,
			Tag:              doc.Tag,
			Tags:             cloneStrings(doc.Tags),
			Language:         doc.Language,
			PathExact:        pathExact,
			Ext:              ext,
			AclScope:         doc.AclScope,
			SnippetSource:    buildSnippetSource(doc, bodyText),
			Body:             bodyText,
			DefaultSectionID: defSec,
			HasDefaultSec:    hasDefSec,
			Sections:         storedSections,
			ExactSymbols:     exactSyms,
		}
		if doc.Topic != nil {
			sd.Topic = *doc.Topic
			sd.HasTopic = true
		}
		if doc.Date != nil {
			sd.Date = *doc.Date
			sd.HasDate = true
		}
		if doc.SamplePath != nil {
			sd.SamplePath = *doc.SamplePath
			sd.HasSamplePath = true
		}
		snap.Docs[i] = sd
		snap.Embeddings[i] = eng.EmbedText(doc.Title + " " + doc.Summary + " " + sd.SnippetSource)

		// Index fields.
		indexTerms(snap, fieldTitle, docID, eng.AnalyzeText(doc.Title, optsNoGram).Terms, &totalLen[fieldTitle])
		chosung := analyzer.ExtractChosung(doc.Title)
		if chosung != "" {
			indexTerms(snap, fieldTitleChosung, docID, strings.Fields(chosung), &totalLen[fieldTitleChosung])
		}
		indexTerms(snap, fieldSummary, docID, eng.AnalyzeText(doc.Summary, optsNoGram).Terms, &totalLen[fieldSummary])

		var tagBuf strings.Builder
		if doc.Tag != "" {
			tagBuf.WriteString(doc.Tag)
			tagBuf.WriteByte(' ')
		}
		for _, t := range doc.Tags {
			tagBuf.WriteString(t)
			tagBuf.WriteByte(' ')
		}
		for _, kw := range doc.Keywords {
			tagBuf.WriteString(kw)
			tagBuf.WriteByte(' ')
		}
		indexTerms(snap, fieldTagsText, docID, eng.AnalyzeText(tagBuf.String(), optsNoGram).Terms, &totalLen[fieldTagsText])

		var symBuf strings.Builder
		for _, sec := range doc.Sections {
			symBuf.WriteString(sec.Heading)
			symBuf.WriteByte(' ')
		}
		indexTerms(snap, fieldSymbols, docID, eng.AnalyzeText(symBuf.String(), optsNoGram).Terms, &totalLen[fieldSymbols])

		if pathExact != "" {
			indexTerms(snap, fieldPathText, docID, eng.AnalyzeText(pathExact, optsNoGram).Terms, &totalLen[fieldPathText])
		}

		bodyAnalyzed := eng.AnalyzeText(bodyText, optsFull)
		indexTerms(snap, fieldBody, docID, bodyAnalyzed.Terms, &totalLen[fieldBody])
		// Cap n-grams per document to keep memory/disk compact while preserving recall.
		grams := bodyAnalyzed.CharNgrams
		if len(grams) > 4096 {
			grams = grams[:4096]
		}
		indexTerms(snap, fieldBodyNgram, docID, grams, &totalLen[fieldBodyNgram])
	}

	if n > 0 {
		for f := range fieldCount {
			snap.AvgFieldLen[f] = float64(totalLen[f]) / float64(n)
			if snap.AvgFieldLen[f] < 1.0 {
				snap.AvgFieldLen[f] = 1.0
			}
		}
	}
	return snap
}

func indexTerms(snap *Snapshot, field int, docID uint32, terms []string, totalLen *uint64) {
	if len(terms) == 0 {
		return
	}
	snap.FieldLens[field][docID] = uint32(len(terms))
	*totalLen += uint64(len(terms))

	tf := make(map[string]uint32, len(terms)/2+1)
	for _, t := range terms {
		if len(t) == 0 || len(t) > 128 {
			continue
		}
		tf[t]++
	}
	postings := snap.Postings[field]
	for term, freq := range tf {
		pl := postings[term]
		pl.DocIDs = append(pl.DocIDs, docID)
		pl.Freqs = append(pl.Freqs, freq)
		postings[term] = pl
	}
}

func effectiveBody(doc *domain.Document) string {
	if strings.TrimSpace(doc.Body) != "" {
		return doc.Body
	}
	if doc.Markdown != nil {
		return *doc.Markdown
	}
	return ""
}

func buildSnippetSource(doc *domain.Document, body string) string {
	src := strings.TrimSpace(body)
	if src == "" {
		src = strings.TrimSpace(doc.Summary)
	}
	runes := []rune(src)
	if len(runes) > 1200 {
		return string(runes[:1200])
	}
	return src
}

func buildStoredSections(sections []domain.DocumentSection) []StoredSection {
	limit := len(sections)
	if limit > 64 {
		limit = 64
	}
	out := make([]StoredSection, 0, limit)
	for _, s := range sections[:limit] {
		body := s.Body
		runes := []rune(body)
		if len(runes) > 400 {
			body = string(runes[:400])
		}
		out = append(out, StoredSection{
			SectionID: s.SectionID,
			Heading:   s.Heading,
			LineStart: s.LineStart,
			Body:      body,
		})
	}
	return out
}

func extractExactTokens(body string, sections []domain.DocumentSection) map[string]bool {
	set := make(map[string]bool)
	for _, w := range analyzer.Words(body) {
		if len(w) <= 128 {
			set[strings.ToLower(w)] = true
		}
	}
	for _, s := range sections {
		for _, w := range analyzer.Words(s.Heading) {
			if len(w) <= 128 {
				set[strings.ToLower(w)] = true
			}
		}
	}
	return set
}

func normalizePath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimLeft(p, "/")
	return p
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}
