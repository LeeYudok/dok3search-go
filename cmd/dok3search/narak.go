package main

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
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

// narakConvertTimeout is a variable for the tests.
var narakConvertTimeout = 60 * time.Second

const (
	narakVersionTimeout = 10 * time.Second
	// narakWaitDelay ends the wait for a child of a killed nk wrapper script that
	// still holds the output open.
	narakWaitDelay     = 2 * time.Second
	maxAssetFileBytes  = 16 << 20 // 16 MiB per extracted image
	maxAssetTotalBytes = 64 << 20 // 64 MiB total images per document
)

var allowedImageExtensions = map[string]bool{
	".png":  true,
	".jpg":  true,
	".jpeg": true,
	".gif":  true,
	".webp": true,
	".svg":  true,
	".bmp":  true,
	".avif": true,
}

func isAllowedImageExt(p string) bool {
	return allowedImageExtensions[strings.ToLower(filepath.Ext(p))]
}

func encodeMarkdownImagePath(p string) string {
	r := strings.NewReplacer(
		" ", "%20",
		"\t", "%09",
		"(", "%28",
		")", "%29",
	)
	return r.Replace(p)
}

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

// narakVersion returns what nk --version prints, so files converted by another
// release are converted again. It is empty when nk is absent or does not answer;
// callers then keep what they have instead of converting everything again.
func narakVersion(nkBin string) string {
	if nkBin == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), narakVersionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, nkBin, "--version")
	cmd.WaitDelay = narakWaitDelay
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(line)
}

func supportsWithNarak(reg *parser.Registry, nkBin, ext string) bool {
	if reg.SupportsExtension(ext) {
		return true
	}
	return nkBin != "" && narakConvertible(ext)
}

// convertWithNarak converts a document with nk and adds OCR text to PDFs. It does
// not fall back to the built-in parser.
func convertWithNarak(reg *parser.Registry, nkBin, filename string, raw []byte) (domain.ParsedDocument, error) {
	parsed, err := parseWithNarak(nkBin, filename, raw)
	if err == nil && reg.OCREnabled() && strings.EqualFold(filepath.Ext(filename), ".pdf") {
		return appendOCRPages(reg, filename, raw, parsed)
	}
	return parsed, err
}

func parseDocumentWithNarak(reg *parser.Registry, nkBin, filename string, raw []byte) (domain.ParsedDocument, error) {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(filename), "."))
	if nkBin != "" && narakConvertible(ext) {
		parsed, err := convertWithNarak(reg, nkBin, filename, raw)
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

// appendOCRPages adds the text of image-only pages to a PDF converted by nk,
// which keeps such pages only as image links.
func appendOCRPages(reg *parser.Registry, filename string, raw []byte, parsed domain.ParsedDocument) (domain.ParsedDocument, error) {
	pages, warnings := reg.OCRScannedPDFPages(filename, raw)
	if len(pages) == 0 {
		parsed.ParseWarnings = append(parsed.ParseWarnings, warnings...)
		return parsed, nil
	}
	var md strings.Builder
	md.WriteString(strings.TrimRight(parsed.Markdown, "\n"))
	for _, p := range pages {
		fmt.Fprintf(&md, "\n\n## Page %d (OCR)\n\n%s", p.Number, p.Text)
	}
	md.WriteByte('\n')
	out, err := parser.ParseMarkdown(filename, []byte(md.String()))
	if err != nil {
		return domain.ParsedDocument{}, err
	}
	out.Markdown = md.String()
	out.Assets = parsed.Assets
	out.ParseWarnings = append(out.ParseWarnings, warnings...)
	return out, nil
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
	// Windows rejects directory names ending with spaces or dots, which breaks
	// nk's asset directory creation for stems like "Report .xlsx".
	ext := filepath.Ext(base)
	stem := strings.TrimRight(strings.TrimSuffix(base, ext), " .")
	if stem == "" {
		stem = "document"
	}
	inPath := filepath.Join(tmpDir, stem+ext)
	if err := os.WriteFile(inPath, raw, 0o600); err != nil {
		return domain.ParsedDocument{}, domain.WrapError(domain.ErrKindParse, "write narak temp input", err)
	}
	outDir := filepath.Join(tmpDir, "out")
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return domain.ParsedDocument{}, domain.WrapError(domain.ErrKindParse, "create narak output dir", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), narakConvertTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, nkBin, "convert", "-o", outDir, "-images", inPath)
	cmd.WaitDelay = narakWaitDelay
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err() // not "signal: killed"
		}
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

	mdDir := filepath.Dir(mdPath)
	assets := make(map[string][]byte)
	var totalBytes int64
	_ = filepath.WalkDir(mdDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		if !isAllowedImageExt(d.Name()) {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() <= 0 || info.Size() > maxAssetFileBytes {
			return nil
		}
		if totalBytes+info.Size() > maxAssetTotalBytes {
			return nil
		}
		rel, err := filepath.Rel(mdDir, p)
		if err != nil {
			return nil
		}
		cleanRel := strings.TrimPrefix(path.Clean("/"+filepath.ToSlash(rel)), "/")
		if cleanRel == "" || cleanRel == "." {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil || int64(len(data)) > maxAssetFileBytes || totalBytes+int64(len(data)) > maxAssetTotalBytes {
			return nil
		}
		assets[cleanRel] = data
		totalBytes += int64(len(data))
		return nil
	})

	mdStr := string(mdBytes)
	for relPath := range assets {
		if strings.ContainsAny(relPath, " \t()") {
			mdStr = strings.ReplaceAll(mdStr, "]("+relPath+")", "]("+encodeMarkdownImagePath(relPath)+")")
		}
	}

	parsed, err := parser.ParseMarkdown(filename, []byte(mdStr))
	if err != nil {
		return domain.ParsedDocument{}, err
	}
	parsed.Markdown = mdStr
	if len(assets) > 0 {
		parsed.Assets = assets
	}
	return parsed, nil
}
