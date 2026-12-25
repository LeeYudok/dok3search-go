package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/parser"
)

// narakExtensions lists document extensions converted to Markdown via narak-go's nk CLI.
var narakExtensions = map[string]bool{
	"hwp": true, "hwpx": true, "hml": true,
	"docx": true, "docm": true, "doc": true,
	"xlsx": true, "xlsm": true, "xls": true,
	"pptx": true, "pptm": true, "ppt": true,
	"odp": true, "odt": true, "ods": true,
	"pdf": true, "rtf": true,
}

const narakConvertTimeout = 60 * time.Second

func narakConvertible(ext string) bool {
	clean := strings.ToLower(strings.TrimPrefix(ext, "."))
	return narakExtensions[clean]
}

// resolveNarakBin locates the narak-go CLI (nk).
// Priority: DOK3_NARAK_BIN env var -> sibling nk(.exe) beside dok3search -> PATH.
// Setting DOK3_NARAK_BIN to "off" or "none" explicitly disables narak conversion.
func resolveNarakBin() string {
	if raw := strings.TrimSpace(os.Getenv("DOK3_NARAK_BIN")); raw != "" {
		switch strings.ToLower(raw) {
		case "off", "none", "false", "0":
			return ""
		}
		if fi, err := os.Stat(raw); err == nil && !fi.IsDir() {
			return raw
		}
		return ""
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		for _, name := range []string{"nk.exe", "nk"} {
			candidate := filepath.Join(dir, name)
			if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
				return candidate
			}
		}
	}
	if p, err := exec.LookPath("nk"); err == nil {
		return p
	}
	return ""
}

func supportsWithNarak(reg *parser.Registry, nkBin, ext string) bool {
	if reg.SupportsExtension(ext) {
		return true
	}
	return nkBin != "" && narakConvertible(ext)
}

func parseDocumentWithNarak(reg *parser.Registry, nkBin, filename string, raw []byte) (domain.ParsedDocument, error) {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(filename), "."))
	if nkBin != "" && narakConvertible(ext) {
		parsed, err := parseWithNarak(nkBin, filename, raw)
		if err == nil {
			return parsed, nil
		}
		if !reg.CanParse(ext) {
			return domain.ParsedDocument{}, err
		}
		// Fall back to the built-in pure-Go parser for formats it handles.
	}
	return reg.Parse(filename, raw)
}

func parseWithNarak(nkBin, filename string, raw []byte) (domain.ParsedDocument, error) {
	tmpDir, err := os.MkdirTemp("", "dok3-narak-*")
	if err != nil {
		return domain.ParsedDocument{}, domain.WrapError(domain.ErrKindParse, "create narak temp dir", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	base := filepath.Base(filename)
	if base == "" || base == "." || base == "/" {
		base = "document.bin"
	}
	inPath := filepath.Join(tmpDir, base)
	if err := os.WriteFile(inPath, raw, 0o600); err != nil {
		return domain.ParsedDocument{}, domain.WrapError(domain.ErrKindParse, "write narak temp input", err)
	}
	outDir := filepath.Join(tmpDir, "out")
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return domain.ParsedDocument{}, domain.WrapError(domain.ErrKindParse, "create narak output dir", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), narakConvertTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, nkBin, "convert", "-o", outDir, inPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return domain.ParsedDocument{}, domain.WrapError(domain.ErrKindParse, fmt.Sprintf("nk convert %s: %s", base, msg), err)
		}
		return domain.ParsedDocument{}, domain.WrapError(domain.ErrKindParse, fmt.Sprintf("nk convert %s", base), err)
	}

	entries, err := os.ReadDir(outDir)
	if err != nil {
		return domain.ParsedDocument{}, domain.WrapError(domain.ErrKindParse, "read narak output dir", err)
	}
	var mdPath string
	for _, e := range entries {
		if !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), ".md") {
			mdPath = filepath.Join(outDir, e.Name())
			break
		}
	}
	if mdPath == "" {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, "nk convert produced no markdown output for "+base)
	}
	mdBytes, err := os.ReadFile(mdPath)
	if err != nil {
		return domain.ParsedDocument{}, domain.WrapError(domain.ErrKindParse, "read narak markdown output", err)
	}
	if len(bytes.TrimSpace(mdBytes)) == 0 {
		return domain.ParsedDocument{}, domain.NewError(domain.ErrKindParse, "nk convert produced empty markdown for "+base)
	}
	return parser.ParseMarkdown(filename, mdBytes)
}
