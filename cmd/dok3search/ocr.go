package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/ocr"
	"github.com/LeeYudok/dok3search-go/internal/parser"
)

// buildParserRegistry returns the parser registry, with OCR through the
// on-prem vision model when DOK3_OCR_ENDPOINT is set. Recognized text is
// cached under DOK3_DATA_DIR/ocr-cache so rebuilds do not repeat requests.
func buildParserRegistry(cfg ServerConfig) (*parser.Registry, error) {
	if cfg.OCR.Endpoint == "" {
		return parser.NewRegistry(), nil
	}
	cacheDir := ""
	if cfg.DataDir != "" {
		cacheDir = filepath.Join(cfg.DataDir, "ocr-cache")
	}
	client, err := ocr.New(ocr.Config{
		Endpoint:    cfg.OCR.Endpoint,
		Model:       cfg.OCR.Model,
		APIKey:      cfg.OCR.APIKey,
		Prompt:      cfg.OCR.Prompt,
		Timeout:     time.Duration(cfg.OCR.TimeoutSecs) * time.Second,
		Concurrency: cfg.OCR.Concurrency,
		CacheDir:    cacheDir,
	})
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, "dok3search: OCR enabled (model %s at %s)\n", client.Model(), client.Endpoint())
	return parser.NewRegistryWithOCR(client, cfg.OCR.MaxPages), nil
}
