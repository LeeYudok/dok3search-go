package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/parser"
)

func TestNarakConvertibleAndSupports(t *testing.T) {
	reg := parser.NewRegistry()
	if supportsWithNarak(reg, "", ".hwp") {
		t.Fatal(".hwp should not be supported when nk binary is absent")
	}
	if !supportsWithNarak(reg, "nk", ".hwp") {
		t.Fatal(".hwp should be supported when nk binary is present")
	}
	if !supportsWithNarak(reg, "nk", ".xlsx") {
		t.Fatal(".xlsx should be supported when nk binary is present")
	}
	if supportsWithNarak(reg, "nk", ".exe") {
		t.Fatal(".exe should not be supported even when nk binary is present")
	}
	if !supportsWithNarak(reg, "", ".md") {
		t.Fatal(".md must remain supported without nk")
	}
}

func TestResolveNarakBinDisableEnv(t *testing.T) {
	t.Setenv("DOK3_NARAK_BIN", "off")
	if got := resolveNarakBin(); got != "" {
		t.Fatalf("expected empty bin when DOK3_NARAK_BIN=off, got %q", got)
	}
	t.Setenv("DOK3_NARAK_BIN", filepath.Join(t.TempDir(), "missing-nk"))
	if got := resolveNarakBin(); got != "" {
		t.Fatalf("expected empty bin for missing DOK3_NARAK_BIN path, got %q", got)
	}
}

func TestParseDocumentWithNarakFallbackOnFailure(t *testing.T) {
	reg := parser.NewRegistry()
	// Use a nonexistent binary so nk fails; built-in parser must still handle .txt/.md,
	// and non-built-in .hwp must return an error.
	badBin := filepath.Join(t.TempDir(), "no-such-nk")

	if _, err := parseDocumentWithNarak(reg, badBin, "legacy.hwp", []byte("raw hwp")); err == nil {
		t.Fatal("expected error when nk fails for .hwp with no built-in parser")
	}
	parsed, err := parseDocumentWithNarak(reg, badBin, "notes.txt", []byte("hello fallback"))
	if err != nil {
		t.Fatalf("expected .txt to parse via built-in parser: %v", err)
	}
	if !strings.Contains(parsed.NormalizedText, "hello fallback") {
		t.Fatalf("unexpected body: %q", parsed.NormalizedText)
	}
}

func TestParseWithNarakStub(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Create a tiny Windows batch stub for deterministic offline testing.
		stubDir := t.TempDir()
		stub := filepath.Join(stubDir, "nk.cmd")
		script := "@echo off\r\n" +
			"setlocal\r\n" +
			"if \"%1\"==\"convert\" if \"%2\"==\"-o\" (\r\n" +
			"  echo # Narak Title> \"%~3\\out.md\"\r\n" +
			"  echo.>> \"%~3\\out.md\"\r\n" +
			"  echo Converted from narak-go body.>> \"%~3\\out.md\"\r\n" +
			"  exit /b 0\r\n" +
			")\r\n" +
			"exit /b 1\r\n"
		if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
			t.Fatalf("write stub: %v", err)
		}
		parsed, err := parseWithNarak(stub, "sample.hwp", []byte("fake hwp"))
		if err != nil {
			t.Fatalf("parseWithNarak: %v", err)
		}
		if parsed.Title != "Narak Title" {
			t.Fatalf("Title = %q, want %q", parsed.Title, "Narak Title")
		}
		if !strings.Contains(parsed.NormalizedText, "Converted from narak-go body.") {
			t.Fatalf("Body = %q", parsed.NormalizedText)
		}
		return
	}

	stubDir := t.TempDir()
	stub := filepath.Join(stubDir, "nk")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"convert\" ] && [ \"$2\" = \"-o\" ]; then\n" +
		"  printf '# Narak Title\\n\\nConverted from narak-go body.\\n' > \"$3/out.md\"\n" +
		"  exit 0\n" +
		"fi\n" +
		"exit 1\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	parsed, err := parseWithNarak(stub, "sample.hwp", []byte("fake hwp"))
	if err != nil {
		t.Fatalf("parseWithNarak: %v", err)
	}
	if parsed.Title != "Narak Title" {
		t.Fatalf("Title = %q, want %q", parsed.Title, "Narak Title")
	}
	if !strings.Contains(parsed.NormalizedText, "Converted from narak-go body.") {
		t.Fatalf("Body = %q", parsed.NormalizedText)
	}
}

func TestNormalizeExtraExtensionsAllowsNarakFormats(t *testing.T) {
	rt := &adminRuntime{reg: parser.NewRegistry()}

	// With narak disabled, .hwp and .xlsx are rejected.
	t.Setenv("DOK3_NARAK_BIN", "off")
	if _, err := rt.normalizeExtraExtensions([]string{"hwp"}); err == nil {
		t.Fatal("expected .hwp to be rejected when DOK3_NARAK_BIN=off")
	}

	// With a valid nk binary path, narak-convertible extensions are accepted.
	fakeNK := filepath.Join(t.TempDir(), "nk")
	if err := os.WriteFile(fakeNK, []byte("stub"), 0o755); err != nil {
		t.Fatalf("write fake nk: %v", err)
	}
	t.Setenv("DOK3_NARAK_BIN", fakeNK)
	got, err := rt.normalizeExtraExtensions([]string{".HWP", "xlsx", "exe"})
	if err == nil {
		t.Fatalf("expected unknown .exe to be rejected, got %v", got)
	}
	got, err = rt.normalizeExtraExtensions([]string{".HWP", "xlsx", "hwp"})
	if err != nil {
		t.Fatalf("normalizeExtraExtensions with narak: %v", err)
	}
	if strings.Join(got, ",") != "hwp,xlsx" {
		t.Fatalf("got %v, want [hwp xlsx]", got)
	}
}
