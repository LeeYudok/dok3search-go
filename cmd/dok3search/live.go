package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/index"
	"github.com/LeeYudok/dok3search-go/internal/parser"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

const (
	liveFileLimit  = 2 << 20
	liveInputLimit = 16 << 20
	liveListLimit  = 2 << 20
	liveTimeout    = 3 * time.Second
)

type liveSearch struct {
	runtime *adminRuntime
	fd, rg  string
}

func (a *adminRuntime) configureLive(cfg ServerConfig) {
	for _, bin := range []string{cfg.LiveFD, cfg.LiveRG} {
		if !filepath.IsAbs(bin) {
			return
		}
		if _, err := exec.LookPath(bin); err != nil {
			return
		}
	}
	a.svc.SetLiveSearch(&liveSearch{a, cfg.LiveFD, cfg.LiveRG})
}

func excludedDirectory(name string) bool {
	return strings.HasPrefix(name, ".") || name == "node_modules" || name == "target" || name == "vendor"
}

type boundedOutput struct {
	buf      bytes.Buffer
	overflow bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > liveListLimit-b.buf.Len() {
		b.overflow = true
		return 0, io.ErrShortWrite
	}
	return b.buf.Write(p)
}

// Neither tool's diagnostics nor absolute paths enter the API.
func liveCommand(ctx context.Context, dir, bin string, input []byte, args ...string) ([]byte, string) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = []string{"LC_ALL=C"}
	cmd.WaitDelay = 100 * time.Millisecond
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	var out boundedOutput
	cmd.Stdout = &out
	err := cmd.Run()
	switch {
	case ctx.Err() != nil:
		return nil, "timeout"
	case out.overflow:
		return nil, "limit"
	case errors.Is(err, os.ErrNotExist) || errors.Is(err, exec.ErrNotFound):
		return nil, "missing_tool"
	case input != nil && cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 1:
		return nil, "no_match"
	case err != nil:
		return nil, "tool_error"
	}
	return out.buf.Bytes(), ""
}

type liveScan struct {
	*liveSearch
	index.Changes
	query         string
	remaining     int64
	files         int
	listRemaining int
	seen          map[string]bool
}

func (l *liveSearch) Changes(p domain.Principal, r domain.SearchRequest, lookup index.ScopeLookup) index.Changes {
	ctx, cancel := context.WithTimeout(context.Background(), liveTimeout)
	defer cancel()
	ops := domain.ParseQueryOperators(r.Query)
	scan := liveScan{
		liveSearch: l,
		Changes:    index.Changes{Sources: make(map[string]bool), States: make(map[string]string), Status: "ok"},
		query:      ops.FreeQuery, listRemaining: liveListLimit, remaining: liveInputLimit, seen: make(map[string]bool),
	}
	if strings.ContainsAny(r.Query, "\x00\r\n") || len(ops.SymbolTerms) > 0 || r.SearchMode != domain.ModeKeyword {
		scan.Status = "unsupported_query"
		return scan.Changes
	}
	for _, src := range l.runtime.ListSources() {
		if src.Kind != domain.SourceLocalDir || (r.Filters.SourceID != nil && *r.Filters.SourceID != "" && *r.Filters.SourceID != src.SourceID) {
			continue
		}
		scope := localScope(src)
		if !p.Allows(scope) {
			continue
		}
		if status := scan.folder(ctx, src, scope, p, lookup); status != "" {
			scan.Status = status
			break
		}
	}
	return scan.Changes
}

func (s *liveScan) folder(ctx context.Context, src domain.RegisteredSource, scope domain.AclScope, p domain.Principal, lookup index.ScopeLookup) string {
	a := s.runtime
	a.mu.Lock()
	cache := a.scanCache[src.SourceID] // immutable, replaced as a unit after refresh
	a.mu.Unlock()
	s.Sources[src.SourceID] = true
	dir, err := filepath.Abs(src.Path)
	if err != nil {
		return "source_error"
	}
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil || !info.IsDir() || excludedDirectory(filepath.Base(dir)) {
		return "source_error"
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "source_error"
	}
	defer root.Close()
	if opened, err := root.Stat("."); err != nil || !os.SameFile(info, opened) {
		return "source_error"
	}
	raw, status := liveCommand(ctx, dir, s.fd, nil, "-HI", "-t", "f", "-0", "-j", "1", "-E", "node_modules", "-E", "target", "-E", "vendor", "-E", ".*/", "--", ".", ".")
	if status != "" {
		return status
	}
	if len(raw) > s.listRemaining {
		return "limit"
	}
	s.listRemaining -= len(raw)
	if len(raw) > 0 && raw[len(raw)-1] != 0 {
		return "tool_error"
	}
	paths := strings.Split(string(raw), "\x00")
	sort.Strings(paths)
	extra := extensionSet(src.ExtraExtensions)
	nk := resolveNarakBin()
	for _, name := range paths {
		if ctx.Err() != nil {
			return "timeout"
		}
		if !filepath.IsLocal(name) || !utf8.ValidString(name) {
			continue
		}
		rel := filepath.ToSlash(filepath.Clean(name))
		parts := strings.Split(rel, "/")
		skip := false
		for _, part := range parts[:len(parts)-1] {
			if excludedDirectory(part) {
				skip = true
				break
			}
		}
		ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(rel), "."))
		if skip || (!supportsWithNarak(a.reg, nk, ext) && !extra[ext]) {
			continue
		}
		id := src.SourceID + ":" + rel
		fileScope := scope
		old, indexed := lookup(id)
		if indexed {
			if !p.Allows(old) {
				continue
			}
			fileScope = old
		}
		path := filepath.Join(dir, name)
		if s.seen[path] {
			continue
		}
		s.seen[path] = true
		info, err := root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		cached, exists := cache[rel]
		if exists && cached.ModTimeNano == info.ModTime().UnixNano() && cached.Size == info.Size() {
			s.States[id] = "current"
			continue
		}
		state := "new"
		if exists || indexed {
			state = "modified"
		}
		s.States[id] = state
		if narakConvertible(ext) || !a.reg.CanParse(ext) {
			s.Status = "unsupported_format"
			continue
		}
		if info.Size() > liveFileLimit || info.Size() > s.remaining || s.files >= 256 {
			return "limit"
		}
		s.files++
		data, err := readLiveFile(root, name, info)
		if err != nil {
			return "source_error"
		}
		s.remaining -= int64(len(data))
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			s.Status = "unsupported_format"
			continue
		}
		_, status := liveCommand(ctx, "", s.rg, data, "-F", "-i", "-q", "--", s.query, "-")
		if status == "no_match" {
			continue
		}
		if status != "" {
			return status
		}
		s.Matches = append(s.Matches, liveDocument(src, fileScope, rel, ext, data))
	}
	return ""
}

func readLiveFile(root *os.Root, name string, info os.FileInfo) ([]byte, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !os.SameFile(info, fi) {
		return nil, os.ErrInvalid
	}
	data, err := io.ReadAll(io.LimitReader(f, info.Size()+1))
	if int64(len(data)) != info.Size() {
		return nil, os.ErrInvalid
	}
	return data, err
}

func liveDocument(src domain.RegisteredSource, scope domain.AclScope, rel, ext string, data []byte) index.StoredDoc {
	cat, topic := classifyByPath(rel, ext, src.DefaultCategory)
	tag, tags := localTags(rel, cat, src.DefaultTag, topic)
	d := index.StoredDoc{
		ID: src.SourceID + ":" + rel, RevisionID: "sha256:" + storage.SHA256Hex(data),
		SourceID: src.SourceID, Source: src.Label, AclScope: scope,
		Title: filepath.Base(rel), Category: cat, Tag: tag, Tags: tags,
		Language: parser.LanguageForExtension(ext), Ext: ext,
		SamplePath: rel, HasSamplePath: true, PathExact: rel, SnippetSource: string(data),
	}
	if topic != nil {
		d.HasTopic = true
		d.Topic = *topic
	}
	return d
}

func localScope(src domain.RegisteredSource) domain.AclScope {
	if src.AclScope != nil {
		return *src.AclScope
	}
	return domain.PublicScope()
}

// Do not let a wider registration expose files in a restricted subtree.
func overlapsOtherScope(src domain.RegisteredSource, others []domain.RegisteredSource) bool {
	canonical := func(path string) (string, error) {
		abs, err := filepath.Abs(path)
		if err != nil {
			return "", err
		}
		return filepath.EvalSymlinks(abs)
	}
	for _, other := range others {
		if other.Kind != domain.SourceLocalDir || localScope(src) == localScope(other) {
			continue
		}
		a, err := canonical(src.Path)
		if err != nil {
			return true
		}
		b, err := canonical(other.Path)
		if err != nil {
			return true
		}
		if rel, err := filepath.Rel(a, b); err == nil && filepath.IsLocal(rel) {
			return true
		}
		if rel, err := filepath.Rel(b, a); err == nil && filepath.IsLocal(rel) {
			return true
		}
	}
	return false
}
