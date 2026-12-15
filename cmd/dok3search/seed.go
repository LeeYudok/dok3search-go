package main

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/parser"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

const builtinManualMarkdown = `# dok3search-go Operations Manual

Pure Go, zero-dependency air-gapped document and code search backend.

## Quick Start
Set DOK3_SOURCE_DIR and DOK3_DATA_DIR to index local documents and serve the REST API, MCP, ACP, A2A, and /llms.txt endpoints.

## Supported Protocols
- REST API: /api/v1/search, /api/v1/documents/{id}, /api/v1/files, /api/v1/corpora
- MCP: --mcp-stdio and POST /mcp (Bearer auth via DOK3_MCP_AUTH_TOKENS)
- ACP: --acp-stdio and POST /acp
- A2A: GET /.well-known/agent.json and POST /a2a
`

func loadSeedDocuments(designDir string) ([]domain.Document, map[string][]byte, map[string]string) {
	var docs []domain.Document
	originals := make(map[string][]byte)
	filenames := make(map[string]string)

	manualRaw := []byte(builtinManualMarkdown)
	parsedManual, _ := parser.ParseMarkdown("dok3search-manual.md", manualRaw)
	manualHash := storage.SHA256Hex(manualRaw)
	manualPath := "manual/dok3search-manual.md"
	mdStr := builtinManualMarkdown
	docs = append(docs, domain.Document{
		ID:          "dok3search-manual",
		RevisionID:  "sha256:" + manualHash,
		SourceID:    "dok3search-manual",
		Source:      "dok3search-manual",
		Title:       parsedManual.Title,
		Summary:     parsedManual.Summary,
		Category:    "manual",
		Tag:         "manual",
		Tags:        []string{"manual", "airgap", "dok3search"},
		Language:    "en",
		Version:     "v1",
		SourceURI:   "repo://docs/manual/dok3search-manual.md",
		SamplePath:  &manualPath,
		AclScope:    domain.PublicScope(),
		ContentHash: manualHash,
		Body:        parsedManual.NormalizedText,
		Markdown:    &mdStr,
		Sections:    parsedManual.Sections,
	})
	originals["dok3search-manual"] = manualRaw
	filenames["dok3search-manual"] = "dok3search-manual.md"

	if designDir == "" {
		for _, cand := range []string{"frontend/src/samples/design", "../dok3search-rs/frontend/src/samples/design", "../dok3search/frontend/src/samples/design"} {
			if st, err := os.Stat(cand); err == nil && st.IsDir() {
				designDir = cand
				break
			}
		}
	}
	if designDir != "" {
		entries, err := os.ReadDir(designDir)
		if err == nil {
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				name := e.Name()
				ext := strings.ToLower(filepath.Ext(name))
				if ext != ".md" && ext != ".yaml" && ext != ".yml" {
					continue
				}
				raw, err := os.ReadFile(filepath.Join(designDir, name))
				if err != nil || len(raw) == 0 {
					continue
				}
				var parsed domain.ParsedDocument
				var mdPtr *string
				if ext == ".md" {
					parsed, err = parser.ParseMarkdown(name, raw)
					s := string(raw)
					mdPtr = &s
				} else {
					parsed, err = parser.ParsePlainText(name, raw)
				}
				if err != nil {
					continue
				}
				docID := "design-" + strings.ReplaceAll(strings.ToLower(name), ".", "-")
				hash := storage.SHA256Hex(raw)
				sp := "design/" + name
				docs = append(docs, domain.Document{
					ID:          docID,
					RevisionID:  "sha256:" + hash,
					SourceID:    "dok3search-design",
					Source:      "dok3search-design",
					Title:       parsed.Title,
					Summary:     parsed.Summary,
					Category:    "design",
					Tag:         "design",
					Tags:        []string{"design", strings.TrimPrefix(ext, ".")},
					Language:    strings.TrimPrefix(ext, "."),
					Version:     "v1",
					SourceURI:   "design://" + name,
					SamplePath:  &sp,
					AclScope:    domain.PublicScope(),
					ContentHash: hash,
					Body:        parsed.NormalizedText,
					Markdown:    mdPtr,
					Sections:    parsed.Sections,
				})
				originals[docID] = raw
				filenames[docID] = name
			}
		}
	}
	return docs, originals, filenames
}
