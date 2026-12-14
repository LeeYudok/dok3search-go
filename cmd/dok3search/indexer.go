package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/indexmgr"
	"github.com/LeeYudok/dok3search-go/internal/parser"
	"github.com/LeeYudok/dok3search-go/internal/search"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

type scanResult struct {
	Docs      []domain.Document
	Originals map[string][]byte
	Filenames map[string]string
	Skipped   []string
}

func scanDirectory(sourceID, sourceLabel, rootDir, defaultCategory, defaultTag string, reg *parser.Registry) (scanResult, error) {
	res := scanResult{
		Originals: make(map[string][]byte),
		Filenames: make(map[string]string),
	}
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return res, fmt.Errorf("resolve source dir %s: %w", rootDir, err)
	}
	var paths []string
	err = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			res.Skipped = append(res.Skipped, fmt.Sprintf("%s: %v", path, walkErr))
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if strings.HasPrefix(name, ".") || name == "node_modules" || name == "target" || name == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		ext := filepath.Ext(d.Name())
		if !reg.SupportsExtension(ext) {
			return nil
		}
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		return res, err
	}
	sort.Strings(paths)

	for _, absPath := range paths {
		rel, err := filepath.Rel(absRoot, absPath)
		if err != nil {
			res.Skipped = append(res.Skipped, fmt.Sprintf("%s: %v", absPath, err))
			continue
		}
		relSlash := filepath.ToSlash(rel)
		raw, err := os.ReadFile(absPath)
		if err != nil {
			res.Skipped = append(res.Skipped, fmt.Sprintf("%s: %v", relSlash, err))
			continue
		}
		parsed, err := reg.Parse(relSlash, raw)
		if err != nil {
			res.Skipped = append(res.Skipped, fmt.Sprintf("%s: %v", relSlash, err))
			continue
		}

		ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(relSlash), "."))
		cat, topic := classifyByPath(relSlash, ext, defaultCategory)
		tag := defaultTag
		if tag == "" {
			tag = inferTagFromPath(relSlash, cat)
		}
		tags := []string{tag}
		if topic != nil && *topic != "" && *topic != tag {
			tags = append(tags, *topic)
		}

		docID := sourceID + ":" + relSlash
		hash := storage.SHA256Hex(raw)
		sp := relSlash
		var mdPtr *string
		if ext == "md" || ext == "markdown" || ext == "mdown" || ext == "mkd" {
			s := string(raw)
			mdPtr = &s
		}

		doc := domain.Document{
			ID:          docID,
			RevisionID:  "sha256:" + hash,
			SourceID:    sourceID,
			Source:      sourceLabel,
			Title:       parsed.Title,
			Summary:     parsed.Summary,
			Category:    cat,
			Topic:       topic,
			Tag:         tag,
			Tags:        tags,
			Keywords:    parsed.Symbols,
			Language:    parser.LanguageForExtension(ext),
			Version:     "v1",
			SourceURI:   "file:///" + relSlash,
			SamplePath:  &sp,
			AclScope:    domain.PublicScope(),
			ContentHash: hash,
			Body:        parsed.NormalizedText,
			Markdown:    mdPtr,
			Sections:    parsed.Sections,
		}
		res.Docs = append(res.Docs, doc)
		res.Originals[docID] = raw
		res.Filenames[docID] = filepath.Base(relSlash)
	}
	return res, nil
}

func classifyByPath(relSlash, ext, fallback string) (string, *string) {
	lower := strings.ToLower(relSlash)
	var topic *string
	setTopic := func(t string) {
		v := t
		topic = &v
	}

	if strings.Contains(lower, "dok3search-manual") || strings.Contains(lower, "/manual/") || strings.HasPrefix(lower, "manual/") {
		return "manual", nil
	}
	if strings.Contains(lower, "/design/") || strings.HasPrefix(lower, "design/") {
		return "design", nil
	}
	if strings.Contains(lower, "policy") {
		return "policy", nil
	}
	switch ext {
	case "rs", "go", "java", "jsp", "ts", "tsx", "mts", "cts", "js", "jsx", "mjs", "cjs", "py", "sql":
		if ext == "rs" {
			setTopic("rust")
		} else if ext == "go" {
			setTopic("go")
		}
		return "code", topic
	}
	if strings.Contains(lower, "rust-std") || strings.Contains(lower, "rust-crates") || strings.Contains(lower, "rustc-error-codes") || strings.Contains(lower, "kordoc") || strings.Contains(lower, "polyglot") {
		if strings.Contains(lower, "rust") {
			setTopic("rust")
		}
		return "code", topic
	}
	if strings.Contains(lower, "rust") || strings.Contains(lower, "cargo-book") {
		setTopic("rust")
		return "guide", topic
	}
	if strings.Contains(lower, "go-reference") || strings.Contains(lower, "/go/") {
		setTopic("go")
		return "guide", topic
	}
	if fallback != "" {
		return fallback, topic
	}
	return "guide", topic
}

func inferTagFromPath(relSlash, cat string) string {
	trimmed := strings.TrimPrefix(relSlash, "samples/")
	seg, _, ok := strings.Cut(trimmed, "/")
	if ok && seg != "" {
		return seg
	}
	return cat
}

// adminRuntime implements api.AdminPorts for persistent mode.
type adminRuntime struct {
	svc             *search.Service
	mgr             *indexmgr.Manager
	reg             *parser.Registry
	refreshInterval *uint64
	mu              sync.Mutex
	jobs            []domain.IndexJobRecord
	sources         map[string]domain.RegisteredSource
	jobSeq          atomic.Uint64
}

func newAdminRuntime(svc *search.Service, mgr *indexmgr.Manager, reg *parser.Registry, rootSourceDir string, refreshSecs uint64) *adminRuntime {
	var refPtr *uint64
	if refreshSecs > 0 {
		v := refreshSecs
		refPtr = &v
	}
	now := uint64(time.Now().UnixMilli())
	sources := make(map[string]domain.RegisteredSource)
	if rootSourceDir != "" {
		sources["local-markdown"] = domain.RegisteredSource{
			SourceID:        "local-markdown",
			Label:           "Local Documents",
			Path:            rootSourceDir,
			Kind:            domain.SourceLocalDir,
			DefaultCategory: "guide",
			DefaultTag:      "local",
			ManagedByEnv:    true,
			CreatedAtMs:     now,
		}
	}
	return &adminRuntime{
		svc:             svc,
		mgr:             mgr,
		reg:             reg,
		refreshInterval: refPtr,
		sources:         sources,
	}
}

func (a *adminRuntime) SyncAll(trigger string, mode domain.IndexJobMode) (domain.IndexJobRecord, error) {
	a.mu.Lock()
	sources := make([]domain.RegisteredSource, 0, len(a.sources))
	for _, s := range a.sources {
		sources = append(sources, s)
	}
	a.mu.Unlock()
	sort.Slice(sources, func(i, j int) bool { return sources[i].SourceID < sources[j].SourceID })

	jobID := fmt.Sprintf("job-%d-%d", time.Now().UnixMilli(), a.jobSeq.Add(1))
	rec := domain.IndexJobRecord{
		JobID:        jobID,
		Trigger:      trigger,
		Mode:         mode,
		State:        domain.IndexJobRunning,
		StartedAtMs:  uint64(time.Now().UnixMilli()),
		SkippedFiles: []string{},
	}

	var allDocs []domain.Document
	allOriginals := make(map[string][]byte)
	allFilenames := make(map[string]string)

	for _, src := range sources {
		sr, err := scanDirectory(src.SourceID, src.Label, src.Path, src.DefaultCategory, src.DefaultTag, a.reg)
		nowMs := uint64(time.Now().UnixMilli())
		if err != nil {
			msg := err.Error()
			rec.State = domain.IndexJobFailed
			rec.Error = &msg
			rec.FinishedAtMs = &nowMs
			a.appendJob(rec)
			return rec, err
		}
		allDocs = append(allDocs, sr.Docs...)
		for k, v := range sr.Originals {
			allOriginals[k] = v
		}
		for k, v := range sr.Filenames {
			allFilenames[k] = v
		}
		rec.SkippedFiles = append(rec.SkippedFiles, sr.Skipped...)

		a.mu.Lock()
		s := a.sources[src.SourceID]
		s.LastSyncedAtMs = &nowMs
		s.DocumentCount = len(sr.Docs)
		s.LastError = nil
		a.sources[src.SourceID] = s
		a.mu.Unlock()
	}

	if _, err := a.svc.Store().ReplaceAllBatch(allDocs, allOriginals, allFilenames); err != nil {
		msg := err.Error()
		nowMs := uint64(time.Now().UnixMilli())
		rec.State = domain.IndexJobFailed
		rec.Error = &msg
		rec.FinishedAtMs = &nowMs
		a.appendJob(rec)
		return rec, err
	}

	if a.mgr != nil {
		gen, err := a.mgr.RebuildAndActivate()
		if err != nil {
			msg := err.Error()
			nowMs := uint64(time.Now().UnixMilli())
			rec.State = domain.IndexJobFailed
			rec.Error = &msg
			rec.FinishedAtMs = &nowMs
			a.appendJob(rec)
			return rec, err
		}
		g := gen.GenerationID
		rec.ActiveGeneration = &g
		rec.ActiveEpoch = gen.Epoch
		rec.Rebuilt = true
	} else {
		for _, d := range a.svc.Store().ListDocuments() {
			a.svc.Index().UpsertDocument(d)
		}
		snap := a.svc.Index().Commit(nil)
		g := snap.Meta.GenerationID
		rec.ActiveGeneration = &g
		rec.ActiveEpoch = snap.Meta.Epoch
		rec.Rebuilt = true
	}

	nowMs := uint64(time.Now().UnixMilli())
	rec.IndexedDocuments = len(allDocs)
	rec.State = domain.IndexJobSucceeded
	rec.FinishedAtMs = &nowMs
	a.appendJob(rec)
	return rec, nil
}

func (a *adminRuntime) appendJob(rec domain.IndexJobRecord) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.jobs = append(a.jobs, rec)
	if len(a.jobs) > 100 {
		a.jobs = a.jobs[len(a.jobs)-100:]
	}
}

func (a *adminRuntime) ListIndexJobs() domain.IndexJobListResponse {
	a.mu.Lock()
	jobs := make([]domain.IndexJobRecord, len(a.jobs))
	copy(jobs, a.jobs)
	a.mu.Unlock()

	var activeGen *string
	var activeEpoch uint64
	if a.mgr != nil {
		g, ep := a.mgr.ActiveGeneration()
		if g != "" {
			activeGen = &g
		}
		activeEpoch = ep
	} else {
		meta := a.svc.Index().SnapshotMeta()
		g := meta.GenerationID
		activeGen = &g
		activeEpoch = meta.Epoch
	}
	return domain.IndexJobListResponse{
		Jobs:                jobs,
		ActiveGeneration:    activeGen,
		ActiveEpoch:         activeEpoch,
		RefreshIntervalSecs: a.refreshInterval,
	}
}

func (a *adminRuntime) GetIndexJob(jobID string) (domain.IndexJobRecord, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, j := range a.jobs {
		if j.JobID == jobID {
			return j, nil
		}
	}
	return domain.IndexJobRecord{}, domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("index job %q not found", jobID))
}

func (a *adminRuntime) TriggerIndexJob(req domain.TriggerIndexJobRequest) (domain.IndexJobRecord, error) {
	mode := req.Mode
	if mode == "" {
		mode = domain.IndexJobIncremental
	}
	return a.SyncAll("manual", mode)
}

func (a *adminRuntime) ListSources() []domain.RegisteredSource {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]domain.RegisteredSource, 0, len(a.sources))
	for _, s := range a.sources {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SourceID < out[j].SourceID })
	return out
}

func (a *adminRuntime) CreateSource(req domain.CreateSourceRequest) (domain.RegisteredSource, error) {
	id := strings.TrimSpace(req.SourceID)
	if id == "" || len(id) > domain.MaxSourceIDLen {
		return domain.RegisteredSource{}, domain.NewError(domain.ErrKindInvalidInput, "invalid source_id")
	}
	if strings.TrimSpace(req.Path) == "" {
		return domain.RegisteredSource{}, domain.NewError(domain.ErrKindInvalidInput, "source path is required")
	}
	if st, err := os.Stat(req.Path); err != nil || !st.IsDir() {
		return domain.RegisteredSource{}, domain.NewError(domain.ErrKindInvalidInput, "source path must be an existing directory")
	}
	cat := req.DefaultCategory
	if cat == "" {
		cat = "guide"
	}
	tag := req.DefaultTag
	if tag == "" {
		tag = id
	}
	label := strings.TrimSpace(req.Label)
	if label == "" {
		label = id
	}
	src := domain.RegisteredSource{
		SourceID:        id,
		Label:           label,
		Path:            req.Path,
		Kind:            domain.SourceLocalDir,
		DefaultCategory: cat,
		DefaultTag:      tag,
		ManagedByEnv:    false,
		CreatedAtMs:     uint64(time.Now().UnixMilli()),
	}
	a.mu.Lock()
	if _, exists := a.sources[id]; exists {
		a.mu.Unlock()
		return domain.RegisteredSource{}, domain.NewError(domain.ErrKindInvalidInput, fmt.Sprintf("source %q already exists", id))
	}
	a.sources[id] = src
	a.mu.Unlock()
	return src, nil
}

func (a *adminRuntime) DeleteSource(id string) error {
	if id == "local-markdown" {
		return domain.NewError(domain.ErrKindInvalidInput, "cannot delete env-managed local-markdown source")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, exists := a.sources[id]; !exists {
		return domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("source %q not found", id))
	}
	delete(a.sources, id)
	return nil
}

func (a *adminRuntime) UpdateClassification(id string, req domain.UpdateClassificationRequest) (domain.DocumentClassification, error) {
	cls, _, err := a.svc.Store().UpdateClassification(id, req)
	if err != nil {
		return domain.DocumentClassification{}, err
	}
	if a.mgr != nil {
		if _, err := a.mgr.RebuildAndActivate(); err != nil {
			return domain.DocumentClassification{}, err
		}
	}
	return cls, nil
}

func (a *adminRuntime) UpsertDocument(id string, req domain.UpsertDocumentRequest) (domain.Document, error) {
	if strings.TrimSpace(id) == "" || strings.TrimSpace(req.Title) == "" {
		return domain.Document{}, domain.NewError(domain.ErrKindInvalidInput, "document id and title are required")
	}
	cat := req.Category
	if cat == "" {
		cat = "guide"
	}
	scope := domain.PublicScope()
	if req.AclScope != nil {
		scope = *req.AclScope
	}
	srcID := req.SourceID
	if srcID == "" {
		srcID = "api"
	}
	src := req.Source
	if src == "" {
		src = srcID
	}
	lang := req.Language
	if lang == "" {
		lang = "markdown"
	}
	ver := req.Version
	if ver == "" {
		ver = "v1"
	}
	raw := []byte(req.Body)
	parsed, _ := parser.ParseMarkdown(id+".md", raw)
	summary := req.Summary
	if summary == "" {
		summary = parsed.Summary
	}
	doc := domain.Document{
		ID:         id,
		SourceID:   srcID,
		Source:     src,
		Title:      req.Title,
		Summary:    summary,
		Category:   cat,
		Topic:      req.Topic,
		Tag:        req.Tag,
		Tags:       req.Tags,
		Keywords:   req.Keywords,
		Language:   lang,
		Version:    ver,
		Date:       req.Date,
		SourceURI:  "api://" + id,
		SamplePath: req.SamplePath,
		AclScope:   scope,
		Body:       req.Body,
		Sections:   parsed.Sections,
	}
	if _, err := a.svc.Store().UpsertDocument(doc, raw, id+".md"); err != nil {
		return domain.Document{}, err
	}
	if a.mgr != nil {
		if _, err := a.mgr.RebuildAndActivate(); err != nil {
			return domain.Document{}, err
		}
	} else {
		a.svc.Index().UpsertDocument(doc)
		a.svc.Index().Commit(nil)
	}
	stored, _ := a.svc.Store().GetDocument(id)
	return stored, nil
}

func (a *adminRuntime) DeleteDocument(id string) (bool, error) {
	deleted, _, err := a.svc.Store().DeleteDocument(id)
	if err != nil || !deleted {
		return deleted, err
	}
	if a.mgr != nil {
		if _, err := a.mgr.RebuildAndActivate(); err != nil {
			return false, err
		}
	} else {
		a.svc.Index().DeleteDocument(id)
		a.svc.Index().Commit(nil)
	}
	return true, nil
}
