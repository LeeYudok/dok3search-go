package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/classifier"
	"github.com/LeeYudok/dok3search-go/internal/connectors"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/index"
	"github.com/LeeYudok/dok3search-go/internal/indexmgr"
	"github.com/LeeYudok/dok3search-go/internal/parser"
	"github.com/LeeYudok/dok3search-go/internal/search"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

type cachedFileEntry struct {
	ModTimeNano int64  `json:"mod_time_nano"`
	Size        int64  `json:"size"`
	DocID       string `json:"doc_id"`
	Filename    string `json:"filename"`
	ParserVer   int    `json:"parser_ver,omitempty"`
	// Converter is the nk release that converted the file, as nk --version prints it.
	Converter string `json:"converter,omitempty"`
	Skipped   bool   `json:"skipped,omitempty"`
	// SkipReason without Skipped tells why the index still has the text of an
	// earlier conversion.
	SkipReason string `json:"skip_reason,omitempty"`
	// Retries counts the scans that tried to convert the file again.
	Retries int `json:"retries,omitempty"`
}

// maxConvertRetries limits how often a file that may only be locked or slow is
// converted again after an nk upgrade.
const maxConvertRetries = 3

var reMarkdownImage = regexp.MustCompile(`!\[[^\]]*\]\(([^)\r\n]+)\)`)

func isMarkdownExt(ext string) bool {
	switch ext {
	case "md", "mdx", "markdown", "mdown", "mkd":
		return true
	default:
		return false
	}
}

// ocrCacheVersionOffset marks PDFs parsed with OCR on, so turning OCR on or off
// re-parses them, including PDFs cached as skipped for having no text.
const ocrCacheVersionOffset = 100

func scanCacheVersionForExt(ext, nkBin string, ocrOn bool) int {
	ver := 0
	switch {
	case nkBin != "" && narakConvertible(ext):
		ver = 3
	case isMarkdownExt(ext):
		ver = 2
	}
	if ocrOn && ext == "pdf" {
		ver += ocrCacheVersionOffset
	}
	return ver
}

func readSourceFile(root *os.Root, absPath, relSlash string) ([]byte, error) {
	if root == nil {
		return os.ReadFile(absPath)
	}
	return fs.ReadFile(root.FS(), relSlash)
}

func collectLocalMarkdownAssets(absRoot, docAbsPath, mdText string, root *os.Root) map[string][]byte {
	docDir := filepath.Dir(docAbsPath)
	matches := reMarkdownImage.FindAllStringSubmatch(mdText, -1)
	if len(matches) == 0 {
		return nil
	}
	var assets map[string][]byte
	var totalBytes int64
	for _, m := range matches {
		target := strings.TrimSpace(m[1])
		if target == "" {
			continue
		}
		if strings.HasPrefix(target, "<") {
			if end := strings.IndexByte(target, '>'); end > 1 {
				target = target[1:end]
			}
		} else if idx := strings.IndexAny(target, " \t"); idx >= 0 {
			target = target[:idx]
		}
		lower := strings.ToLower(target)
		if target == "" || strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") ||
			strings.HasPrefix(lower, "data:") || strings.HasPrefix(target, "#") {
			continue
		}
		if hashIdx := strings.IndexByte(target, '#'); hashIdx >= 0 {
			target = target[:hashIdx]
		}
		if qIdx := strings.IndexByte(target, '?'); qIdx >= 0 {
			target = target[:qIdx]
		}
		if unescaped, err := url.PathUnescape(target); err == nil {
			target = unescaped
		}
		target = strings.TrimSpace(target)
		if target == "" || !isAllowedImageExt(target) {
			continue
		}
		var targetAbs string
		if filepath.IsAbs(target) || strings.HasPrefix(target, "/") {
			targetAbs = filepath.Join(absRoot, filepath.FromSlash(strings.TrimLeft(target, "/")))
		} else {
			targetAbs = filepath.Join(docDir, filepath.FromSlash(target))
		}
		targetAbs = filepath.Clean(targetAbs)
		relToRoot, err := filepath.Rel(absRoot, targetAbs)
		if err != nil || relToRoot == ".." || strings.HasPrefix(relToRoot, ".."+string(filepath.Separator)) || filepath.IsAbs(relToRoot) {
			continue
		}
		cleanKey := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(target, "\\", "/")), "/")
		if cleanKey == "" || cleanKey == "." {
			continue
		}
		if assets != nil {
			if _, exists := assets[cleanKey]; exists {
				continue
			}
		}
		var info fs.FileInfo
		if root != nil {
			info, err = root.Stat(relToRoot)
		} else {
			info, err = os.Stat(targetAbs)
		}
		if err != nil || info.IsDir() || info.Size() <= 0 || info.Size() > maxAssetFileBytes {
			continue
		}
		if totalBytes+info.Size() > maxAssetTotalBytes {
			continue
		}
		data, err := readSourceFile(root, targetAbs, filepath.ToSlash(relToRoot))
		if err != nil || int64(len(data)) > maxAssetFileBytes || totalBytes+int64(len(data)) > maxAssetTotalBytes {
			continue
		}
		if assets == nil {
			assets = make(map[string][]byte)
		}
		assets[cleanKey] = data
		totalBytes += int64(len(data))
	}
	return assets
}

type scanResult struct {
	Docs      []domain.Document
	Originals map[string][]byte
	Filenames map[string]string
	Skipped   []string
	NextCache map[string]cachedFileEntry
	Changed   bool
}

// When putOriginal is non-nil, each file's original bytes are persisted as soon
// as the file is parsed and are not kept in scanResult.Originals, so a scan holds
// at most one file's raw bytes per worker instead of the whole corpus.
func scanDirectory(src domain.RegisteredSource, live bool, reg *parser.Registry, extra map[string]bool, prevCache map[string]cachedFileEntry, full bool, llm *classifier.OfflineLLMClassifier, existingDoc func(docID string) (domain.Document, bool), putOriginal func(raw []byte) (string, error), stash func(*domain.Document) error) (scanResult, error) {
	res := scanResult{
		Originals: make(map[string][]byte),
		Filenames: make(map[string]string),
		NextCache: make(map[string]cachedFileEntry),
	}
	absRoot, err := filepath.Abs(src.Path)
	if err != nil {
		return res, fmt.Errorf("resolve source dir %s: %w", src.Path, err)
	}
	var root *os.Root
	if live {
		info, err := os.Lstat(absRoot)
		if os.IsNotExist(err) || (err == nil && !info.IsDir()) {
			res.Changed = true
			return res, nil
		}
		if err != nil {
			return res, err
		}
		root, err = os.OpenRoot(absRoot)
		if err != nil {
			return res, err
		}
		defer root.Close()
	}
	nkBin := resolveNarakBin()
	nkVersion := narakVersion(nkBin)
	var paths []string
	err = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			res.Skipped = append(res.Skipped, fmt.Sprintf("%s: %v", path, walkErr))
			return nil
		}
		if live && d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if excludedDirectory(name) {
				return filepath.SkipDir
			}
			return nil
		}
		ext := filepath.Ext(d.Name())
		if !supportsWithNarak(reg, nkBin, ext) && !extra[strings.ToLower(strings.TrimPrefix(ext, "."))] {
			return nil
		}
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		return res, err
	}
	sort.Strings(paths)

	type fileMeta struct {
		absPath          string
		relSlash         string
		docID            string
		modTimeNano      int64
		size             int64
		hasStat          bool
		cacheHit         bool
		converter        string
		outdated         bool // unchanged, but converted by another nk release
		oldConverter     string
		retries          int
		cachedName       string
		cachedSkipped    bool
		cachedSkipReason string
	}

	metas := make([]fileMeta, len(paths))
	relErrs := make([]error, len(paths))
	// Asking for the state of every file takes most of the time of a scan that
	// finds few changes, so it is shared out.
	eachParallel(len(paths), func(i int) {
		absPath := paths[i]
		rel, err := filepath.Rel(absRoot, absPath)
		if err != nil {
			relErrs[i] = err
			return
		}
		relSlash := filepath.ToSlash(rel)
		docID := src.SourceID + ":" + relSlash
		ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(relSlash), "."))
		wantVer := scanCacheVersionForExt(ext, nkBin, reg.OCREnabled())
		fm := fileMeta{
			absPath:  absPath,
			relSlash: relSlash,
			docID:    docID,
		}
		if narakConvertible(ext) {
			fm.converter = nkVersion
		}
		var info fs.FileInfo
		if root != nil {
			info, err = root.Lstat(rel)
		} else {
			info, err = os.Stat(absPath)
		}
		if err == nil {
			fm.hasStat = true
			fm.modTimeNano = info.ModTime().UnixNano()
			fm.size = info.Size()
			if !full && prevCache != nil {
				if cached, ok := prevCache[relSlash]; ok && cached.ModTimeNano == fm.modTimeNano && cached.Size == fm.size && cached.ParserVer == wantVer {
					fm.cacheHit = fm.converter == "" || cached.Converter == fm.converter
					fm.outdated = !fm.cacheHit && !cached.Skipped
					fm.oldConverter = cached.Converter
					fm.retries = cached.Retries
					if fm.cacheHit {
						fm.converter = cached.Converter
					}
					fm.cachedName = cached.Filename
					fm.cachedSkipped = cached.Skipped
					fm.cachedSkipReason = cached.SkipReason
				}
			}
		}
		metas[i] = fm
	})
	anyChanged := prevCache == nil
	known := metas[:0]
	for i := range metas {
		if relErrs[i] != nil {
			res.Skipped = append(res.Skipped, fmt.Sprintf("%s: %v", paths[i], relErrs[i]))
			continue
		}
		anyChanged = anyChanged || !metas[i].cacheHit
		known = append(known, metas[i])
	}
	metas = known
	if prevCache != nil && len(metas) != len(prevCache) {
		anyChanged = true
	}

	// Fast no-op path: every file matches mtime+size and count is identical.
	if !anyChanged && !full && prevCache != nil {
		for _, fm := range metas {
			ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(fm.relSlash), "."))
			res.NextCache[fm.relSlash] = cachedFileEntry{
				ModTimeNano: fm.modTimeNano,
				Size:        fm.size,
				DocID:       fm.docID,
				Filename:    fm.cachedName,
				ParserVer:   scanCacheVersionForExt(ext, nkBin, reg.OCREnabled()),
				Converter:   fm.converter,
				Skipped:     fm.cachedSkipped,
				SkipReason:  fm.cachedSkipReason,
			}
			if fm.cachedSkipReason != "" {
				res.Skipped = append(res.Skipped, fm.cachedSkipReason)
			}
		}
		res.Changed = false
		return res, nil
	}

	res.Changed = true

	type parseSlot struct {
		ok       bool
		failed   error
		skipped  string
		note     string // reported, but the document stays
		raw      []byte
		filename string
		cache    cachedFileEntry
		hasCache bool
	}

	slots := make([]parseSlot, len(metas))
	docs := make([]domain.Document, len(metas)) // of the slots that are ok
	workers := runtime.GOMAXPROCS(0)
	if putOriginal != nil {
		// Workers also wait for the disk; oversubscribe so parsing continues.
		workers *= 2
	}
	if workers > len(metas) {
		workers = len(metas)
	}
	if workers < 1 {
		workers = 1
	}

	var wg sync.WaitGroup
	jobs := make(chan int, len(metas))
	for i := range metas {
		jobs <- i
	}
	close(jobs)

	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				fm := metas[idx]
				fmExt := strings.ToLower(strings.TrimPrefix(filepath.Ext(fm.relSlash), "."))
				wantVer := scanCacheVersionForExt(fmExt, nkBin, reg.OCREnabled())
				if fm.cacheHit && fm.cachedSkipped {
					reason := fm.cachedSkipReason
					if reason == "" {
						reason = fmt.Sprintf("%s: skipped (cached)", fm.relSlash)
					}
					slots[idx] = parseSlot{
						skipped:  reason,
						hasCache: fm.hasStat,
						cache: cachedFileEntry{
							ModTimeNano: fm.modTimeNano,
							Size:        fm.size,
							DocID:       fm.docID,
							ParserVer:   wantVer,
							Converter:   fm.converter,
							Skipped:     true,
							SkipReason:  reason,
						},
					}
					continue
				}
				if fm.cacheHit && existingDoc != nil {
					if doc, ok := existingDoc(fm.docID); ok {
						docs[idx] = doc
						slots[idx] = parseSlot{
							ok:       true,
							note:     fm.cachedSkipReason,
							filename: fm.cachedName,
							hasCache: fm.hasStat,
							cache: cachedFileEntry{
								ModTimeNano: fm.modTimeNano,
								Size:        fm.size,
								DocID:       fm.docID,
								Filename:    fm.cachedName,
								ParserVer:   wantVer,
								Converter:   fm.converter,
								SkipReason:  fm.cachedSkipReason,
							},
						}
						continue
					}
				}

				// keepIndexed leaves a file the index already has as it is when the
				// new nk release cannot convert it or the file cannot be read now.
				// It is reported, and tried again when nk or the file changes. With
				// retry, the next scans try it again too.
				keepIndexed := func(cause error, retry bool) bool {
					if !fm.outdated || existingDoc == nil {
						return false
					}
					doc, ok := existingDoc(fm.docID)
					if !ok {
						return false
					}
					reason := fmt.Sprintf("%s: kept the text of an earlier conversion: %v", fm.relSlash, cause)
					converter, retries := fm.converter, 0
					if retry && fm.retries < maxConvertRetries {
						converter, retries = fm.oldConverter, fm.retries+1
					}
					docs[idx] = doc
					slots[idx] = parseSlot{
						ok:       true,
						note:     reason,
						filename: fm.cachedName,
						hasCache: fm.hasStat,
						cache: cachedFileEntry{
							ModTimeNano: fm.modTimeNano,
							Size:        fm.size,
							DocID:       fm.docID,
							Filename:    fm.cachedName,
							ParserVer:   wantVer,
							Converter:   converter,
							SkipReason:  reason,
							Retries:     retries,
						},
					}
					return true
				}

				raw, err := readSourceFile(root, fm.absPath, fm.relSlash)
				if err != nil {
					if keepIndexed(err, true) {
						continue
					}
					reason := fmt.Sprintf("%s: %v", fm.relSlash, err)
					slots[idx] = parseSlot{
						skipped:  reason,
						hasCache: fm.hasStat,
						cache: cachedFileEntry{
							ModTimeNano: fm.modTimeNano,
							Size:        fm.size,
							DocID:       fm.docID,
							ParserVer:   wantVer,
							Converter:   fm.converter,
							Skipped:     true,
							SkipReason:  reason,
						},
					}
					continue
				}
				var parsed domain.ParsedDocument
				if fm.outdated {
					parsed, err = convertWithNarak(reg, nkBin, fm.relSlash, raw)
					if err != nil && keepIndexed(err, errors.Is(err, context.DeadlineExceeded)) {
						continue
					}
				}
				if !fm.outdated || err != nil {
					parsed, err = parseDocumentWithNarak(reg, nkBin, fm.relSlash, raw)
				}
				if err != nil {
					reason := fmt.Sprintf("%s: %v", fm.relSlash, err)
					slots[idx] = parseSlot{
						skipped:  reason,
						hasCache: fm.hasStat,
						cache: cachedFileEntry{
							ModTimeNano: fm.modTimeNano,
							Size:        fm.size,
							DocID:       fm.docID,
							ParserVer:   wantVer,
							Converter:   fm.converter,
							Skipped:     true,
							SkipReason:  reason,
						},
					}
					continue
				}

				ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(fm.relSlash), "."))
				cat, topic := classifyByPath(fm.relSlash, ext, src.DefaultCategory)
				tag, tags := localTags(fm.relSlash, cat, src.DefaultTag, topic)
				var hash string
				if putOriginal != nil {
					h, err := putOriginal(raw)
					if err != nil {
						slots[idx] = parseSlot{failed: fmt.Errorf("store original %s: %w", fm.relSlash, err)}
						continue
					}
					hash = h
				} else {
					hash = storage.SHA256Hex(raw)
				}
				sp := fm.relSlash
				var mdPtr *string
				rawAssets := parsed.Assets
				if isMarkdownExt(ext) {
					s := string(raw)
					mdPtr = &s
					if localAssets := collectLocalMarkdownAssets(absRoot, fm.absPath, s, root); len(localAssets) > 0 {
						if rawAssets == nil {
							rawAssets = localAssets
						} else {
							for k, v := range localAssets {
								rawAssets[k] = v
							}
						}
					}
				} else if parsed.Markdown != "" {
					s := parsed.Markdown
					mdPtr = &s
				}

				var assetsMap map[string]string
				if len(rawAssets) > 0 {
					assetsMap = make(map[string]string, len(rawAssets))
					var assetErr error
					for relPath, imgBytes := range rawAssets {
						var assetHash string
						if putOriginal != nil {
							h, err := putOriginal(imgBytes)
							if err != nil {
								assetErr = fmt.Errorf("store asset %s (%s): %w", fm.relSlash, relPath, err)
								break
							}
							assetHash = h
						} else {
							assetHash = storage.SHA256Hex(imgBytes)
						}
						assetsMap[relPath] = assetHash
					}
					if assetErr != nil {
						slots[idx] = parseSlot{failed: assetErr}
						continue
					}
				}

				doc := domain.Document{
					ID:          fm.docID,
					RevisionID:  "sha256:" + hash,
					SourceID:    src.SourceID,
					Source:      src.Label,
					Title:       parsed.Title,
					Summary:     parsed.Summary,
					Category:    cat,
					Topic:       topic,
					Tag:         tag,
					Tags:        tags,
					Keywords:    parsed.Symbols,
					Language:    parser.LanguageForExtension(ext),
					Version:     "v1",
					SourceURI:   "file:///" + fm.relSlash,
					SamplePath:  &sp,
					AclScope:    localScope(src),
					ContentHash: hash,
					Body:        parsed.NormalizedText,
					Markdown:    mdPtr,
					Sections:    parsed.Sections,
					Assets:      assetsMap,
				}
				if llm != nil {
					if clsRes, clsErr := llm.Classify(doc); clsErr == nil {
						doc.Category = clsRes.Category
						if clsRes.Summary != "" {
							doc.Summary = clsRes.Summary
						}
						if len(clsRes.Tags) > 0 {
							doc.Tags = clsRes.Tags
							doc.Tag = clsRes.Tags[0]
						}
						if len(clsRes.Keywords) > 0 {
							doc.Keywords = clsRes.Keywords
						}
					}
				}

				if stash != nil {
					if err := stash(&doc); err != nil {
						slots[idx] = parseSlot{failed: fmt.Errorf("store text of %s: %w", fm.relSlash, err)}
						continue
					}
				}

				fname := filepath.Base(fm.relSlash)
				keepRaw := raw
				if putOriginal != nil {
					keepRaw = nil // already persisted; let the bytes go now
				}
				docs[idx] = doc
				slots[idx] = parseSlot{
					ok:       true,
					raw:      keepRaw,
					filename: fname,
					hasCache: fm.hasStat,
					cache: cachedFileEntry{
						ModTimeNano: fm.modTimeNano,
						Size:        fm.size,
						DocID:       fm.docID,
						Filename:    fname,
						ParserVer:   wantVer,
						Converter:   fm.converter,
					},
				}
			}
		}()
	}
	wg.Wait()

	res.Docs = docs[:0] // at most the i-th document is kept in place i
	for i := range slots {
		sl := &slots[i]
		if sl.failed != nil {
			return res, sl.failed
		}
		if sl.skipped != "" {
			res.Skipped = append(res.Skipped, sl.skipped)
			if sl.hasCache {
				res.NextCache[metas[i].relSlash] = sl.cache
			}
			continue
		}
		if !sl.ok {
			continue
		}
		if sl.note != "" {
			res.Skipped = append(res.Skipped, sl.note)
		}
		id := docs[i].ID
		res.Docs = append(res.Docs, docs[i])
		if sl.raw != nil {
			res.Originals[id] = sl.raw
		}
		res.Filenames[id] = sl.filename
		if sl.hasCache {
			res.NextCache[metas[i].relSlash] = sl.cache
		}
	}
	return res, nil
}

// eachParallel calls fn for 0 to n-1 from several goroutines.
func eachParallel(n int, fn func(i int)) {
	const chunk = 256
	var next atomic.Int64
	var wg sync.WaitGroup
	// Most of the time is spent waiting for the file system.
	for range min(runtime.GOMAXPROCS(0)*2, (n+chunk-1)/chunk) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				from := int(next.Add(chunk)) - chunk
				if from >= n {
					return
				}
				for i := from; i < min(from+chunk, n); i++ {
					fn(i)
				}
			}
		}()
	}
	wg.Wait()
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
	if sub := inferSubdirTag(relSlash); sub != "" {
		return sub
	}
	return cat
}

func inferSubdirTag(relSlash string) string {
	trimmed := strings.TrimPrefix(relSlash, "samples/")
	seg, _, ok := strings.Cut(trimmed, "/")
	if ok && seg != "" {
		return seg
	}
	return ""
}

func appendUniqueTag(tags []string, candidate string) []string {
	if candidate == "" {
		return tags
	}
	for _, existing := range tags {
		if strings.EqualFold(existing, candidate) {
			return tags
		}
	}
	return append(tags, candidate)
}

// adminRuntime implements api.AdminPorts for persistent mode with durable sources/jobs/cursors.
type adminRuntime struct {
	svc             *search.Service
	mgr             *indexmgr.Manager
	reg             *parser.Registry
	dataDir         string
	llm             *classifier.OfflineLLMClassifier
	refreshInterval *uint64
	mu              sync.Mutex
	jobs            []domain.IndexJobRecord
	sources         map[string]domain.RegisteredSource
	cursors         map[string]connectors.CursorValue
	scanCache       map[string]map[string]cachedFileEntry
	jobSeq          atomic.Uint64
	// syncMu serializes index jobs (startup, periodic, manual, source
	// register/delete) so two rebuilds never race on the store.
	syncMu sync.Mutex
}

func newAdminRuntime(svc *search.Service, mgr *indexmgr.Manager, reg *parser.Registry, dataDir, rootSourceDir string, refreshSecs uint64, llm *classifier.OfflineLLMClassifier) *adminRuntime {
	var refPtr *uint64
	if refreshSecs > 0 {
		v := refreshSecs
		refPtr = &v
	}
	a := &adminRuntime{
		svc:             svc,
		mgr:             mgr,
		reg:             reg,
		dataDir:         dataDir,
		llm:             llm,
		refreshInterval: refPtr,
		sources:         make(map[string]domain.RegisteredSource),
		cursors:         make(map[string]connectors.CursorValue),
		scanCache:       make(map[string]map[string]cachedFileEntry),
	}
	a.loadPersistedState()
	if rootSourceDir != "" {
		if existing, ok := a.sources["local-markdown"]; ok {
			existing.Path = rootSourceDir
			existing.ManagedByEnv = true
			a.sources["local-markdown"] = existing
		} else {
			a.sources["local-markdown"] = domain.RegisteredSource{
				SourceID:        "local-markdown",
				Label:           "Local Documents",
				Path:            rootSourceDir,
				Kind:            domain.SourceLocalDir,
				DefaultCategory: "guide",
				DefaultTag:      "local",
				ManagedByEnv:    true,
				CreatedAtMs:     uint64(time.Now().UnixMilli()),
			}
		}
	}
	return a
}

func (a *adminRuntime) loadPersistedState() {
	if a.dataDir == "" {
		return
	}
	if raw, err := os.ReadFile(filepath.Join(a.dataDir, "sources.json")); err == nil {
		var srcs []domain.RegisteredSource
		if json.Unmarshal(raw, &srcs) == nil {
			for _, s := range srcs {
				a.sources[s.SourceID] = s
			}
		}
	}
	if raw, err := os.ReadFile(filepath.Join(a.dataDir, "index_jobs.json")); err == nil {
		var jobs []domain.IndexJobRecord
		if json.Unmarshal(raw, &jobs) == nil {
			a.jobs = jobs
		}
	}
	if raw, err := os.ReadFile(filepath.Join(a.dataDir, "source_cursors.json")); err == nil {
		var cursors map[string]connectors.CursorValue
		if json.Unmarshal(raw, &cursors) == nil && cursors != nil {
			a.cursors = cursors
		}
	}
	if raw, err := os.ReadFile(filepath.Join(a.dataDir, "scan_state.json")); err == nil {
		var sc map[string]map[string]cachedFileEntry
		if json.Unmarshal(raw, &sc) == nil && sc != nil {
			a.scanCache = sc
		}
	}
}

// writeRegistryFile writes one registry file; tests replace it to inject
// write failures.
var writeRegistryFile = storage.AtomicWrite

// persistSourcesLocked, persistCursorsLocked and persistScanCacheLocked write
// the registry files; callers that change the registry report their errors.
func (a *adminRuntime) persistSourcesLocked() error {
	if a.dataDir == "" {
		return nil
	}
	srcs := make([]domain.RegisteredSource, 0, len(a.sources))
	for _, s := range a.sources {
		srcs = append(srcs, s)
	}
	sort.Slice(srcs, func(i, j int) bool { return srcs[i].SourceID < srcs[j].SourceID })
	raw, err := json.MarshalIndent(srcs, "", "  ")
	if err != nil {
		return err
	}
	return writeRegistryFile(filepath.Join(a.dataDir, "sources.json"), raw)
}

func (a *adminRuntime) persistJobsLocked() {
	if a.dataDir == "" {
		return
	}
	if raw, err := json.MarshalIndent(a.jobs, "", "  "); err == nil {
		_ = storage.AtomicWrite(filepath.Join(a.dataDir, "index_jobs.json"), raw)
	}
}

func (a *adminRuntime) persistCursorsLocked() error {
	if a.dataDir == "" {
		return nil
	}
	raw, err := json.MarshalIndent(a.cursors, "", "  ")
	if err != nil {
		return err
	}
	return writeRegistryFile(filepath.Join(a.dataDir, "source_cursors.json"), raw)
}

func (a *adminRuntime) persistScanCacheLocked() error {
	if a.dataDir == "" {
		return nil
	}
	raw, err := json.Marshal(a.scanCache)
	if err != nil {
		return err
	}
	return writeRegistryFile(filepath.Join(a.dataDir, "scan_state.json"), raw)
}

// SyncAll rescans every registered source.
func (a *adminRuntime) SyncAll(trigger string, mode domain.IndexJobMode) (domain.IndexJobRecord, error) {
	return a.syncSources(trigger, mode, nil, func(domain.RegisteredSource) bool { return true })
}

// syncSources takes syncMu and runs syncSourcesLocked.
func (a *adminRuntime) syncSources(trigger string, mode domain.IndexJobMode, jobSource *string, want func(domain.RegisteredSource) bool) (domain.IndexJobRecord, error) {
	a.syncMu.Lock()
	defer a.syncMu.Unlock()
	damaged := a.svc.Store().BodiesDamaged()
	rec, err := a.syncSourcesLocked(trigger, mode, jobSource, want)
	if err != nil && !damaged && a.svc.Store().BodiesDamaged() {
		// The job met a stored body it cannot read. The next run checks all
		// of them and parses the files of the damaged ones again.
		return a.syncSourcesLocked(trigger, mode, jobSource, want)
	}
	return rec, err
}

// syncSourcesLocked rescans the sources accepted by want and builds the next
// generation. The caller holds syncMu, which also serializes source
// registration and document writes, so the store cannot change underneath.
//
// Documents that were not re-read in this run are carried over from the
// store: API documents (source_uri api://) always, and documents of
// registered sources that were skipped or unchanged. Documents of sources
// that are no longer registered are dropped. A scanned document wins over a
// carried one with the same ID.
//
// Scan caches and source sync state are committed only after the new
// generation is active, so a failed job leaves the next incremental scan
// seeing the changes again.
func (a *adminRuntime) syncSourcesLocked(trigger string, mode domain.IndexJobMode, jobSource *string, want func(domain.RegisteredSource) bool) (domain.IndexJobRecord, error) {
	a.mu.Lock()
	registered := make(map[string]bool, len(a.sources))
	sources := make([]domain.RegisteredSource, 0, len(a.sources))
	for _, s := range a.sources {
		registered[s.SourceID] = true
		if want(s) {
			sources = append(sources, s)
		}
	}
	a.mu.Unlock()
	sort.Slice(sources, func(i, j int) bool { return sources[i].SourceID < sources[j].SourceID })

	jobID := fmt.Sprintf("job-%d-%d", time.Now().UnixMilli(), a.jobSeq.Add(1))
	rec := domain.IndexJobRecord{
		JobID:        jobID,
		SourceID:     jobSource,
		Trigger:      trigger,
		Mode:         mode,
		State:        domain.IndexJobRunning,
		StartedAtMs:  uint64(time.Now().UnixMilli()),
		SkippedFiles: []string{},
	}
	fail := func(err error) (domain.IndexJobRecord, error) {
		msg := err.Error()
		nowMs := uint64(time.Now().UnixMilli())
		rec.State = domain.IndexJobFailed
		rec.Error = &msg
		rec.FinishedAtMs = &nowMs
		a.appendJob(rec)
		return rec, err
	}

	// Collected documents keep only metadata in memory; their text waits in the
	// stash until the index and the body pack are written.
	store := a.svc.Store()
	stash, err := store.NewBodyStash()
	if err != nil {
		return fail(err)
	}
	// Kept bodies are not read unless one turned out to be damaged.
	checkBodies := store.BodiesDamaged()
	existingDoc := store.GetDocument
	var stashDoc, loadBody func(*domain.Document) error
	if stash != nil {
		defer stash.Close()
		stashDoc, loadBody = stash.Put, stash.Load
		// An unchanged document whose stored text cannot be read is parsed again.
		existingDoc = func(id string) (domain.Document, bool) {
			d, _, ok := store.GetDocumentMeta(id)
			if !ok || !stash.Stored(id) || checkBodies && !stash.Readable(d) {
				return domain.Document{}, false
			}
			stash.Keep(&d)
			return d, true
		}
	}

	var allDocs []domain.Document
	allOriginals := make(map[string][]byte)
	allFilenames := make(map[string]string)
	// rescanned holds the sources whose documents this run produced; every
	// other document is carried over or dropped below.
	rescanned := make(map[string]bool, len(sources))
	scannedIDs := make(map[string]bool)
	nextCache := make(map[string]map[string]cachedFileEntry, len(sources))
	nextCursor := make(map[string]connectors.CursorValue)
	dropIDs := make(map[string]bool)
	syncedAt := make(map[string]uint64, len(sources))
	anyChanged := mode == domain.IndexJobFull || a.svc.Index().DocCount() == 0
	// stored marks the sources that still have documents in the store.
	stored := make(map[string]bool)
	store.EachDocumentMeta(func(d *domain.Document) bool {
		stored[d.SourceID] = true
		return true
	})

	for _, src := range sources {
		syncedAt[src.SourceID] = uint64(time.Now().UnixMilli())
		if src.Kind == domain.SourceSqlite || src.Kind == domain.SourcePostgres || src.Kind == domain.SourceMysql {
			// A cursor without any stored document means the documents were
			// lost (for example a delete whose registry write failed): collect
			// the source again from the start. A table whose rows are all
			// tombstoned is also re-read in full, which is correct but slower.
			full := mode == domain.IndexJobFull || !stored[src.SourceID]
			res, dbErr := a.syncRelationalSource(src, full, stashDoc)
			if dbErr != nil {
				return fail(dbErr)
			}
			allDocs = append(allDocs, res.docs...)
			// A full collection replaces the source; an incremental one only
			// upserts changed rows and drops tombstoned IDs, so the source's
			// other documents are carried over.
			if full {
				rescanned[src.SourceID] = true
			}
			for _, id := range res.deleted {
				dropIDs[id] = true
			}
			if len(res.docs) > 0 || len(res.deleted) > 0 {
				anyChanged = true
			}
			if res.full || res.cursor.HasCursor {
				nextCursor[src.SourceID] = res.cursor
			}
			continue
		}

		a.mu.Lock()
		prevCache := a.scanCache[src.SourceID]
		a.mu.Unlock()
		if len(prevCache) > 0 && !stored[src.SourceID] {
			// Same recovery as for DB sources: the cache only lists files
			// that produced documents, so a cache without any of them would
			// make every file a cache hit and keep the source empty.
			prevCache = nil
		}

		sr, err := scanDirectory(src, a.svc.LiveEnabled(), a.reg, extensionSet(src.ExtraExtensions), prevCache, mode == domain.IndexJobFull, a.llm, existingDoc, store.PutOriginal, stashDoc)
		if err != nil {
			return fail(err)
		}
		if sr.Changed {
			anyChanged = true
			rescanned[src.SourceID] = true
			if len(allDocs) == 0 {
				allDocs = sr.Docs // usually the only source; no second copy
			} else {
				allDocs = append(allDocs, sr.Docs...)
			}
			for k, v := range sr.Originals {
				allOriginals[k] = v
			}
			if len(allFilenames) == 0 {
				allFilenames = sr.Filenames
			} else {
				for k, v := range sr.Filenames {
					allFilenames[k] = v
				}
			}
		}
		nextCache[src.SourceID] = sr.NextCache
		rec.SkippedFiles = append(rec.SkippedFiles, sr.Skipped...)
	}
	for i := range allDocs {
		scannedIDs[allDocs[i].ID] = true
	}

	// keep reports whether a stored document survives into the next generation
	// without being re-read.
	keep := func(d domain.Document) bool {
		if scannedIDs[d.ID] || dropIDs[d.ID] {
			return false
		}
		if strings.HasPrefix(d.SourceURI, "api://") {
			return true
		}
		return registered[d.SourceID] && !rescanned[d.SourceID]
	}
	if !anyChanged {
		if len(dropIDs) > 0 {
			anyChanged = true
		} else {
			// Skip scanning all document metas on periodic no-op refreshes
			// unless a source was removed since the previous sync.
			hasDeletedSource := false
			a.mu.Lock()
			knownCount := 0
			for _, src := range a.sources {
				if registered[src.SourceID] {
					knownCount++
				}
			}
			totalSources := len(a.sources)
			a.mu.Unlock()
			if knownCount != totalSources || len(registered) == 0 {
				hasDeletedSource = true
			}
			if hasDeletedSource || trigger != "periodic" {
				store.EachDocumentMeta(func(d *domain.Document) bool {
					anyChanged = !keep(*d)
					return !anyChanged
				})
			}
		}
	}

	// commit records scan caches, sync times and per-source document counts
	// once the job has succeeded.
	commit := func(counts map[string]int, persist bool) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		for id, at := range syncedAt {
			s, ok := a.sources[id]
			if !ok {
				continue
			}
			t := at
			s.LastSyncedAtMs = &t
			s.LastError = nil
			a.sources[id] = s
			if c, ok := nextCache[id]; ok {
				a.scanCache[id] = c
			}
			if c, ok := nextCursor[id]; ok {
				if c.HasCursor {
					a.cursors[id] = c
				} else {
					delete(a.cursors, id) // full collection found no rows
				}
			}
		}
		if persist {
			a.setDocumentCountsLocked(counts)
		}
		if !persist {
			return nil
		}
		// Cursors and caches first, the source list last: if a later write
		// fails, a restart sees the old source list with fresh (or no) state
		// for its sources, and a source that comes back without documents is
		// read again from the start.
		if err := a.persistCursorsLocked(); err != nil {
			return err
		}
		if err := a.persistScanCacheLocked(); err != nil {
			return err
		}
		return a.persistSourcesLocked()
	}

	if !anyChanged {
		persistNoOp := trigger != "periodic"
		if err := commit(nil, persistNoOp); err != nil {
			return fail(stateNotSaved(err))
		}
		nowMs := uint64(time.Now().UnixMilli())
		meta := a.svc.Index().SnapshotMeta()
		g := meta.GenerationID
		rec.ActiveGeneration = &g
		rec.ActiveEpoch = meta.Epoch
		rec.IndexedDocuments = a.svc.Index().DocCount()
		rec.Rebuilt = false
		rec.State = domain.IndexJobSucceeded
		rec.FinishedAtMs = &nowMs
		if persistNoOp {
			a.appendJob(rec)
		}
		return rec, nil
	}

	carried, carriedNames := store.SelectDocuments(keep)
	if stash != nil {
		for i := range carried {
			stash.Keep(&carried[i])
		}
	}
	allDocs = append(allDocs, carried...)
	for id, name := range carriedNames {
		allFilenames[id] = name
	}

	if a.mgr != nil {
		// Build and save the generation first, then atomically replace the
		// store and activate it inside the commit hook: if either the store
		// write or generation activation fails, the store, journal, served
		// generation, and in-memory state all stay on the previous generation.
		// ReplaceAllLoaded bumps the store sequence by one.
		store.ApplyLocked(allDocs)
		base := store.CurrentSequence()
		var changed map[string]bool // nil: everything is new
		var prep *indexmgr.PreparedGeneration
		if mode != domain.IndexJobFull && stash != nil {
			changed = stash.Changed()
			prep, err = a.mgr.PrepareUpdate(allDocs, changed, loadBody, base, base+1)
		} else {
			prep, err = a.mgr.PrepareGeneration(allDocs, loadBody, base+1)
		}
		if err != nil {
			return fail(err)
		}
		var gen indexmgr.GenerationRecord
		activateCalled := false
		if _, err := store.ReplaceChanged(allDocs, changed, loadBody, allOriginals, allFilenames, func() error {
			activateCalled = true
			var actErr error
			gen, actErr = a.mgr.Activate(prep)
			return actErr
		}); err != nil {
			if !activateCalled {
				a.mgr.Discard(prep)
			}
			return fail(err)
		}
		if checkBodies {
			store.ClearBodiesDamaged()
		}
		g := gen.GenerationID
		rec.ActiveGeneration = &g
		rec.ActiveEpoch = gen.Epoch
		rec.Rebuilt = true
	} else {
		if _, err := store.ReplaceAllLoaded(allDocs, loadBody, allOriginals, allFilenames, nil); err != nil {
			return fail(err)
		}
		idx := a.svc.Index()
		live := make(map[string]bool, len(allDocs))
		for _, d := range allDocs {
			live[d.ID] = true
		}
		var stale []string
		idx.EachDoc(func(d *index.StoredDoc) {
			if !live[d.ID] {
				stale = append(stale, d.ID)
			}
		})
		for _, id := range stale {
			idx.DeleteDocument(id)
		}
		for _, d := range store.ListDocuments() {
			idx.UpsertDocument(d)
		}
		snap := idx.Commit(nil)
		g := snap.Meta.GenerationID
		rec.ActiveGeneration = &g
		rec.ActiveEpoch = snap.Meta.Epoch
		rec.Rebuilt = true
	}

	if err := commit(nil, true); err != nil {
		// The new generation is served and the in-memory registry matches
		// it; only the registry files are behind.
		return fail(stateNotSaved(err))
	}

	nowMs := uint64(time.Now().UnixMilli())
	rec.IndexedDocuments = len(allDocs)
	rec.State = domain.IndexJobSucceeded
	rec.FinishedAtMs = &nowMs
	a.appendJob(rec)
	return rec, nil
}

// setDocumentCountsLocked sets every source's document_count from the store
// (API documents with a source's ID count toward it). counts may be passed
// when already known. Caller holds a.mu.
func (a *adminRuntime) setDocumentCountsLocked(counts map[string]int) {
	if counts == nil {
		counts = make(map[string]int)
		a.svc.Store().EachDocumentMeta(func(d *domain.Document) bool {
			counts[d.SourceID]++
			return true
		})
	}
	for id, s := range a.sources {
		s.DocumentCount = counts[id]
		a.sources[id] = s
	}
}

// extensionSet turns a source's extra_extensions into a lookup set.
func extensionSet(exts []string) map[string]bool {
	if len(exts) == 0 {
		return nil
	}
	out := make(map[string]bool, len(exts))
	for _, e := range exts {
		out[e] = true
	}
	return out
}

func (a *adminRuntime) syncRelationalSource(src domain.RegisteredSource, full bool, stash func(*domain.Document) error) (relationalResult, error) {
	if src.Relational == nil {
		return relationalResult{}, domain.NewError(domain.ErrKindInvalidInput, "relational options required for DB source")
	}
	var reader connectors.DbRowReader
	var dialect connectors.Dialect
	var err error
	switch src.Kind {
	case domain.SourceSqlite:
		dialect = connectors.DialectSQLite
		reader = connectors.NewSQLiteCLIRowReader(src.Path, nil)
	case domain.SourcePostgres:
		dialect = connectors.DialectPostgreSQL
		dsn := os.Getenv(src.Relational.DsnEnv)
		reader, err = connectors.NewPostgresRowReader(dsn)
		if err != nil {
			return relationalResult{}, err
		}
	case domain.SourceMysql:
		dialect = connectors.DialectMySQL
		dsn := os.Getenv(src.Relational.DsnEnv)
		reader, err = connectors.NewMySQLRowReader(dsn)
		if err != nil {
			return relationalResult{}, err
		}
	default:
		return relationalResult{}, domain.NewError(domain.ErrKindInvalidInput, "unsupported DB source kind")
	}

	adp, err := connectors.NewRelationalSourceAdapter(connectors.RelationalSourceConfig{
		Dialect:         dialect,
		SourceID:        src.SourceID,
		SourceLabel:     src.Label,
		ConnectionLabel: src.Relational.ConnectionLabel,
		SelectQuery:     src.Relational.SelectQuery,
		Columns: connectors.ColumnMapping{
			IDColumn:      src.Relational.IDColumn,
			TitleColumn:   src.Relational.TitleColumn,
			BodyColumn:    src.Relational.BodyColumn,
			SummaryColumn: src.Relational.SummaryColumn,
		},
		CursorMode:      connectors.CursorMode(src.Relational.CursorMode),
		CursorColumn:    src.Relational.CursorColumn,
		TombstoneMode:   connectors.TombstoneMode(src.Relational.TombstoneMode),
		TombstoneColumn: src.Relational.TombstoneColumn,
		Category:        src.DefaultCategory,
		DefaultTag:      src.DefaultTag,
		AclScope:        domain.PublicScope(),
		BatchLimit:      src.Relational.BatchLimit,
	}, reader)
	if err != nil {
		return relationalResult{}, err
	}
	// A full job starts from no cursor; an incremental one resumes. Collect
	// every batch the adapter reports (HasMore) and stop if the cursor stops
	// advancing. The new cursor is committed by the caller after the job.
	var curPtr *connectors.CursorValue
	if !full {
		a.mu.Lock()
		cur := a.cursors[src.SourceID]
		a.mu.Unlock()
		if cur.HasCursor {
			curPtr = &cur
		}
	}
	var docs []domain.Document
	var deleted []string
	var next connectors.CursorValue
	if curPtr != nil {
		next = *curPtr
	}
	// A collection that stops while the adapter still reports more rows is a
	// failure, never a partial success: a full job would otherwise drop the
	// rows it did not reach.
	for range maxRelationalBatches {
		batch, err := adp.Collect(curPtr)
		if err != nil {
			return relationalResult{}, err
		}
		if stash != nil {
			for i := range batch.Documents {
				if err := stash(&batch.Documents[i]); err != nil {
					return relationalResult{}, err
				}
			}
		}
		docs = append(docs, batch.Documents...)
		deleted = append(deleted, batch.DeletedIDs...)
		advanced := batch.NextCursor.HasCursor && (curPtr == nil || batch.NextCursor != *curPtr)
		if batch.NextCursor.HasCursor {
			next = batch.NextCursor
		}
		if !batch.HasMore {
			return relationalResult{docs: docs, deleted: deleted, cursor: next, full: full}, nil
		}
		if !advanced {
			return relationalResult{}, domain.NewError(domain.ErrKindStorage, fmt.Sprintf("source %q: more rows remain but the cursor did not advance", src.SourceID))
		}
		c := batch.NextCursor
		curPtr = &c
	}
	return relationalResult{}, domain.NewError(domain.ErrKindStorage, fmt.Sprintf("source %q: more than %d batches in one job", src.SourceID, maxRelationalBatches))
}

// errStateNotSaved marks a job whose new generation is active and whose
// in-memory registry matches it, but whose registry files could not be
// written. Callers keep the in-memory change instead of rolling it back.
var errStateNotSaved = errors.New("change applied but the source registry could not be saved")

func stateNotSaved(err error) error { return fmt.Errorf("%w: %w", errStateNotSaved, err) }

// maxRelationalBatches bounds one job's DB collection loop.
const maxRelationalBatches = 100_000

// relationalResult is one DB source collection: changed rows, deleted IDs
// (tombstones) and the cursor to commit when the job succeeds. After a full
// collection the cursor replaces the old one even when it is empty.
type relationalResult struct {
	docs    []domain.Document
	deleted []string
	cursor  connectors.CursorValue
	full    bool
}

func (a *adminRuntime) appendJob(rec domain.IndexJobRecord) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.jobs = append(a.jobs, rec)
	if len(a.jobs) > 100 {
		a.jobs = a.jobs[len(a.jobs)-100:]
	}
	a.persistJobsLocked()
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
	if req.SourceID == nil || strings.TrimSpace(*req.SourceID) == "" {
		return a.SyncAll("manual", mode)
	}
	id := strings.TrimSpace(*req.SourceID)
	a.mu.Lock()
	_, ok := a.sources[id]
	a.mu.Unlock()
	if !ok {
		return domain.IndexJobRecord{}, domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("source %q not found", id))
	}
	return a.syncSources("manual", mode, &id, func(s domain.RegisteredSource) bool { return s.SourceID == id })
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
	// Source registry and document writes share syncMu with index jobs so a
	// rebuild never overwrites or resurrects a concurrent change.
	a.syncMu.Lock()
	defer a.syncMu.Unlock()
	id := strings.TrimSpace(req.SourceID)
	if id == "" || len(id) > domain.MaxSourceIDLen {
		return domain.RegisteredSource{}, domain.NewError(domain.ErrKindInvalidInput, "invalid source_id")
	}
	kind := req.Kind
	if kind == "" {
		kind = domain.SourceLocalDir
	}
	if kind != domain.SourceLocalDir && req.AclScope != nil {
		return domain.RegisteredSource{}, domain.NewError(domain.ErrKindInvalidInput, "acl_scope requires local_dir")
	}
	if kind != domain.SourceLocalDir && len(req.ExtraExtensions) > 0 {
		return domain.RegisteredSource{}, domain.NewError(domain.ErrKindInvalidInput, "extra_extensions is only supported for local_dir sources")
	}
	extra, err := a.normalizeExtraExtensions(req.ExtraExtensions)
	if err != nil {
		return domain.RegisteredSource{}, err
	}
	if kind == domain.SourceLocalDir {
		if strings.TrimSpace(req.Path) == "" {
			return domain.RegisteredSource{}, domain.NewError(domain.ErrKindInvalidInput, "source path is required")
		}
		if st, err := os.Stat(req.Path); err != nil || !st.IsDir() {
			return domain.RegisteredSource{}, domain.NewError(domain.ErrKindInvalidInput, "source path must be an existing directory")
		}
	} else if req.Relational == nil {
		return domain.RegisteredSource{}, domain.NewError(domain.ErrKindInvalidInput, "relational options required for database source")
	} else if _, err := connectors.ValidateReadOnlySelect(req.Relational.SelectQuery); err != nil {
		return domain.RegisteredSource{}, err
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
		AclScope:        req.AclScope,
		Path:            req.Path,
		Kind:            kind,
		Relational:      req.Relational,
		DefaultCategory: cat,
		DefaultTag:      tag,
		ExtraExtensions: extra,
		ManagedByEnv:    false,
		CreatedAtMs:     uint64(time.Now().UnixMilli()),
	}
	if kind == domain.SourceLocalDir && overlapsOtherScope(src, a.ListSources()) {
		return domain.RegisteredSource{}, domain.NewError(domain.ErrKindInvalidInput, "local folders with different ACL scopes must be disjoint")
	}
	a.mu.Lock()
	if _, exists := a.sources[id]; exists {
		a.mu.Unlock()
		return domain.RegisteredSource{}, domain.NewError(domain.ErrKindInvalidInput, fmt.Sprintf("source %q already exists", id))
	}
	a.sources[id] = src
	// A new source starts without state left over from an earlier source of
	// the same ID whose removal was not fully saved.
	delete(a.cursors, id)
	delete(a.scanCache, id)
	a.mu.Unlock()

	// Index the new source right away, like dok3search-rs: the call returns
	// once its documents are searchable. The job writes the registry when it
	// succeeds. A failed first sync rolls the registration back so the caller
	// can fix the request and retry.
	if _, err := a.syncSourcesLocked("source_registered", domain.IndexJobIncremental, &id, func(s domain.RegisteredSource) bool { return s.SourceID == id }); err != nil {
		if errors.Is(err, errStateNotSaved) {
			// Its documents are served: keep the registration that matches.
			return domain.RegisteredSource{}, err
		}
		a.mu.Lock()
		delete(a.sources, id)
		delete(a.scanCache, id)
		delete(a.cursors, id)
		perr := errors.Join(a.persistSourcesLocked(), a.persistScanCacheLocked(), a.persistCursorsLocked())
		a.mu.Unlock()
		return domain.RegisteredSource{}, errors.Join(err, perr)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sources[id], nil
}

// maxExtraExtensions caps extra_extensions per source (raw input count).
const maxExtraExtensions = 16

// normalizeExtraExtensions trims, strips a leading dot and lower-cases each
// entry, drops defaults and duplicates, and rejects entries that are not short
// alphanumeric extensions or have no parser.
func (a *adminRuntime) normalizeExtraExtensions(raw []string) ([]string, error) {
	if len(raw) > maxExtraExtensions {
		return nil, domain.NewError(domain.ErrKindInvalidInput, fmt.Sprintf("extra_extensions accepts at most %d entries", maxExtraExtensions))
	}
	nkBin := resolveNarakBin()
	out := []string{}
	seen := make(map[string]bool, len(raw))
	for _, e := range raw {
		ext := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(e), "."))
		if ext == "" || len(ext) > 16 || strings.IndexFunc(ext, func(r rune) bool {
			return !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9')
		}) >= 0 {
			return nil, domain.NewError(domain.ErrKindInvalidInput, fmt.Sprintf("invalid extra extension %q", e))
		}
		if !a.reg.CanParse(ext) && !(nkBin != "" && narakConvertible(ext)) {
			return nil, domain.NewError(domain.ErrKindInvalidInput, fmt.Sprintf("no parser for extra extension %q", e))
		}
		if a.reg.SupportsExtension(ext) || seen[ext] {
			continue
		}
		seen[ext] = true
		out = append(out, ext)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func (a *adminRuntime) DeleteSource(id string) error {
	// Source registry and document writes share syncMu with index jobs so a
	// rebuild never overwrites or resurrects a concurrent change.
	a.syncMu.Lock()
	defer a.syncMu.Unlock()
	if id == "local-markdown" {
		return domain.NewError(domain.ErrKindInvalidInput, "cannot delete env-managed local-markdown source")
	}
	a.mu.Lock()
	src, exists := a.sources[id]
	if !exists {
		a.mu.Unlock()
		return domain.NewError(domain.ErrKindNotFound, fmt.Sprintf("source %q not found", id))
	}
	cursor, hasCursor := a.cursors[id]
	cache, hasCache := a.scanCache[id]
	delete(a.sources, id)
	delete(a.cursors, id)
	delete(a.scanCache, id)
	a.mu.Unlock()

	// Drop the source's documents now, like dok3search-rs. No source is
	// rescanned: the rebuild carries every other document over, and the job
	// writes the registry once the new generation is active.
	//
	// A failure before the new generation is active rolls back the store,
	// journal, and generation atomically, so restoring the registration with
	// its state matches what is served. Once the new generation is active
	// (errStateNotSaved) the deletion stands.
	if _, err := a.syncSourcesLocked("source_deleted", domain.IndexJobIncremental, &id, func(domain.RegisteredSource) bool { return false }); err != nil {
		if errors.Is(err, errStateNotSaved) {
			return err
		}
		a.mu.Lock()
		a.sources[id] = src
		if hasCursor {
			a.cursors[id] = cursor
		}
		if hasCache {
			a.scanCache[id] = cache
		}
		a.mu.Unlock()
		return err
	}
	return nil
}

func (a *adminRuntime) UpdateClassification(id string, req domain.UpdateClassificationRequest) (domain.DocumentClassification, error) {
	// Source registry and document writes share syncMu with index jobs so a
	// rebuild never overwrites or resurrects a concurrent change.
	a.syncMu.Lock()
	defer a.syncMu.Unlock()
	base := a.svc.Store().CurrentSequence()
	cls, _, err := a.svc.Store().UpdateClassification(id, req)
	if err != nil {
		return domain.DocumentClassification{}, err
	}
	if a.mgr != nil {
		if _, err := a.mgr.UpdateAndActivate(map[string]bool{id: true}, base); err != nil {
			return domain.DocumentClassification{}, err
		}
	}
	return cls, nil
}

func (a *adminRuntime) UpsertDocument(id string, req domain.UpsertDocumentRequest) (domain.Document, error) {
	// Source registry and document writes share syncMu with index jobs so a
	// rebuild never overwrites or resurrects a concurrent change.
	a.syncMu.Lock()
	defer a.syncMu.Unlock()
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
	base := a.svc.Store().CurrentSequence()
	if _, err := a.svc.Store().UpsertDocument(doc, raw, id+".md"); err != nil {
		return domain.Document{}, err
	}
	if a.mgr != nil {
		if _, err := a.mgr.UpdateAndActivate(map[string]bool{id: true}, base); err != nil {
			return domain.Document{}, err
		}
	} else {
		a.svc.Index().UpsertDocument(doc)
		a.svc.Index().Commit(nil)
	}
	a.mu.Lock()
	a.setDocumentCountsLocked(nil)
	a.persistSourcesLocked()
	a.mu.Unlock()
	stored, _ := a.svc.Store().GetDocument(id)
	return stored, nil
}

func (a *adminRuntime) DeleteDocument(id string) (bool, error) {
	// Source registry and document writes share syncMu with index jobs so a
	// rebuild never overwrites or resurrects a concurrent change.
	a.syncMu.Lock()
	defer a.syncMu.Unlock()
	base := a.svc.Store().CurrentSequence()
	deleted, _, err := a.svc.Store().DeleteDocument(id)
	if err != nil || !deleted {
		return deleted, err
	}
	if a.mgr != nil {
		if _, err := a.mgr.UpdateAndActivate(map[string]bool{id: true}, base); err != nil {
			return false, err
		}
	} else {
		a.svc.Index().DeleteDocument(id)
		a.svc.Index().Commit(nil)
	}
	a.mu.Lock()
	a.setDocumentCountsLocked(nil)
	a.persistSourcesLocked()
	a.mu.Unlock()
	return true, nil
}

func localTags(rel, cat, defaultTag string, topic *string) (string, []string) {
	subTag := inferSubdirTag(rel)
	tag := defaultTag
	if (tag == "" || tag == "local") && subTag != "" {
		tag = subTag
	} else if tag == "" {
		tag = inferTagFromPath(rel, cat)
	}
	tags := appendUniqueTag(nil, tag)
	if defaultTag != "" {
		tags = appendUniqueTag(tags, defaultTag)
	}
	if subTag != "" {
		tags = appendUniqueTag(tags, subTag)
	}
	if topic != nil && *topic != "" {
		tags = appendUniqueTag(tags, *topic)
	}

	return tag, tags
}
