package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/domain"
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

// writeNKStub creates a stand-in for nk that converts anything to a fixed page.
func writeNKStub(t *testing.T) string {
	t.Helper()
	name := "nk"
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"convert\" ] && [ \"$2\" = \"-o\" ]; then\n" +
		"  printf '# Narak Title\\n\\nConverted from narak-go body.\\n' > \"$3/out.md\"\n" +
		"  exit 0\n" +
		"fi\n" +
		"exit 1\n"
	if runtime.GOOS == "windows" {
		name = "nk.cmd"
		script = "@echo off\r\n" +
			"setlocal\r\n" +
			"if \"%1\"==\"convert\" if \"%2\"==\"-o\" (\r\n" +
			"  echo # Narak Title> \"%~3\\out.md\"\r\n" +
			"  echo.>> \"%~3\\out.md\"\r\n" +
			"  echo Converted from narak-go body.>> \"%~3\\out.md\"\r\n" +
			"  exit /b 0\r\n" +
			")\r\n" +
			"exit /b 1\r\n"
	}
	stub := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	return stub
}

// writeVersionedNKStub is an nk whose --version prints the text of the returned
// file and fails when the file is gone. Each conversion repeats that text.
func writeVersionedNKStub(t *testing.T) (stub, versionFile string) {
	t.Helper()
	dir := t.TempDir()
	versionFile = filepath.Join(dir, "version.txt")
	stub = filepath.Join(dir, "nk")
	script := "#!/bin/sh\n" +
		"v=\"$(dirname \"$0\")/version.txt\"\n" +
		"if [ \"$1\" = \"--version\" ]; then cat \"$v\"; exit $?; fi\n" +
		"if grep -q broken \"$v\"; then exit 1; fi\n" +
		"{ printf '# Doc\\n\\nby '; cat \"$v\" 2>/dev/null; } > \"$3/out.md\"\n"
	if runtime.GOOS == "windows" {
		stub += ".cmd"
		script = "@echo off\r\n" +
			"if \"%1\"==\"--version\" goto version\r\n" +
			"findstr broken \"%~dp0version.txt\" >nul && exit /b 1\r\n" +
			"echo # Doc> \"%~3\\out.md\"\r\n" +
			"echo.>> \"%~3\\out.md\"\r\n" +
			"type \"%~dp0version.txt\">> \"%~3\\out.md\" 2>nul\r\n" +
			"exit /b 0\r\n" +
			":version\r\n" +
			"if not exist \"%~dp0version.txt\" exit /b 1\r\n" +
			"type \"%~dp0version.txt\"\r\n" +
			"exit /b 0\r\n"
	}
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	return stub, versionFile
}

// TestNarakUpgradeConvertsAgain checks that unchanged files are converted again
// by a new nk release, and only then.
func TestNarakUpgradeConvertsAgain(t *testing.T) {
	stub, versionFile := writeVersionedNKStub(t)
	t.Setenv("DOK3_NARAK_BIN", stub)
	src := domain.RegisteredSource{SourceID: "s", Label: "s", Path: t.TempDir()}
	for name, body := range map[string]string{"a.hwp": "fake", "b.txt": "plain"} {
		if err := os.WriteFile(filepath.Join(src.Path, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var cache map[string]cachedFileEntry
	stored := map[string]domain.Document{}
	existing := func(id string) (domain.Document, bool) { d, ok := stored[id]; return d, ok }
	var reported []string
	scan := func(version string) bool {
		t.Helper()
		if version == "" {
			_ = os.Remove(versionFile)
		} else if err := os.WriteFile(versionFile, []byte(version+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := scanDirectory(src, false, parser.NewRegistry(), nil, cache, false, nil, existing, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.Changed {
			clear(stored) // the index drops documents a changed source no longer has
		}
		for _, d := range res.Docs {
			stored[d.ID] = d
		}
		cache, reported = res.NextCache, res.Skipped
		return res.Changed
	}
	converted := func() string { return stored["s:a.hwp"].Body }

	if !scan("nk 1.0.0") || !strings.Contains(converted(), "nk 1.0.0") {
		t.Fatalf("first scan: %q", converted())
	}
	if scan("nk 1.0.0") {
		t.Fatal("the same release converted unchanged files again")
	}
	if scan("") {
		t.Fatal("an nk that does not tell its version converted unchanged files again")
	}
	if !scan("nk 1.1.0") || !strings.Contains(converted(), "nk 1.1.0") {
		t.Fatalf("after the upgrade: %q", converted())
	}
	// A release that fails on a file must not take the document away.
	scan("nk 1.2.0 broken")
	if !strings.Contains(converted(), "nk 1.1.0") || cache["a.hwp"].Skipped {
		t.Fatalf("after a failed conversion: %q, cache %+v", converted(), cache["a.hwp"])
	}
	if scan("nk 1.2.0 broken") {
		t.Fatal("a failed conversion is repeated on every scan")
	}
	if len(reported) != 1 || !strings.Contains(reported[0], "a.hwp: kept") {
		t.Fatalf("the failed conversion is reported as %q", reported)
	}
	if !scan("nk 1.3.0") || !strings.Contains(converted(), "nk 1.3.0") {
		t.Fatalf("after the fixed release: %q", converted())
	}
	if len(reported) != 0 {
		t.Fatalf("still reported after the fixed release: %q", reported)
	}
	// Nor must a file that cannot be read during the upgrade.
	hwp := filepath.Join(src.Path, "a.hwp")
	if err := os.Chmod(hwp, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(hwp); err != nil { // Windows and root still read it
		scan("nk 1.3.1")
		if !strings.Contains(converted(), "nk 1.3.0") || cache["a.hwp"].Skipped {
			t.Fatalf("after a failed read: %q, cache %+v", converted(), cache["a.hwp"])
		}
		if len(reported) != 1 {
			t.Fatalf("the failed read is reported as %q", reported)
		}
		// The file may only be locked: some more scans try it, but not all.
		tries := 0
		for scan("nk 1.3.1") {
			if tries++; tries > maxConvertRetries {
				t.Fatal("a file that cannot be read is tried on every scan")
			}
		}
		if tries != maxConvertRetries || len(reported) != 1 {
			t.Fatalf("tried %d times, reported %q", tries, reported)
		}
		scan("nk 1.3.2")
		if err := os.Chmod(hwp, 0o600); err != nil {
			t.Fatal(err)
		}
		if !scan("nk 1.3.2") || !strings.Contains(converted(), "nk 1.3.2") || len(reported) != 0 {
			t.Fatalf("after the file can be read again: %q, reported %q", converted(), reported)
		}
	}
	if err := os.Chmod(hwp, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := cache["b.txt"].Converter; got != "" {
		t.Fatalf("a file nk does not convert has converter %q", got)
	}
	// A cache written before releases were recorded.
	old := cache["a.hwp"]
	old.Converter = ""
	cache["a.hwp"] = old
	if !scan("nk 1.3.0") {
		t.Fatal("a file with no recorded release was not converted again")
	}
}

func TestParseWithNarakStub(t *testing.T) {
	stub := writeNKStub(t)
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

func TestParseWithNarakExtractsAssetsAndEncodesSpaces(t *testing.T) {
	stubDir := t.TempDir()
	var stub string
	if runtime.GOOS == "windows" {
		stub = filepath.Join(stubDir, "nk.cmd")
		script := "@echo off\r\n" +
			"setlocal\r\n" +
			"if not \"%1\"==\"convert\" exit /b 1\r\n" +
			"if not \"%2\"==\"-o\" exit /b 1\r\n" +
			"mkdir \"%~3\\assets\\my doc\" 2>nul\r\n" +
			"echo fakeimg> \"%~3\\assets\\my doc\\img 1.bmp\"\r\n" +
			"echo fakejpg> \"%~3\\sample_img_1.jpg\"\r\n" +
			"echo # Doc Title> \"%~3\\sample.md\"\r\n" +
			"echo.>> \"%~3\\sample.md\"\r\n" +
			"echo ![one](assets/my doc/img 1.bmp)>> \"%~3\\sample.md\"\r\n" +
			"echo ![two](sample_img_1.jpg)>> \"%~3\\sample.md\"\r\n" +
			"exit /b 0\r\n"
		if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
			t.Fatalf("write stub: %v", err)
		}
	} else {
		stub = filepath.Join(stubDir, "nk")
		script := "#!/bin/sh\n" +
			"if [ \"$1\" = \"convert\" ] && [ \"$2\" = \"-o\" ]; then\n" +
			"  mkdir -p \"$3/assets/my doc\"\n" +
			"  printf 'fakeimg' > \"$3/assets/my doc/img 1.bmp\"\n" +
			"  printf 'fakejpg' > \"$3/sample_img_1.jpg\"\n" +
			"  printf '# Doc Title\\n\\n![one](assets/my doc/img 1.bmp)\\n![two](sample_img_1.jpg)\\n' > \"$3/sample.md\"\n" +
			"  exit 0\n" +
			"fi\n" +
			"exit 1\n"
		if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
			t.Fatalf("write stub: %v", err)
		}
	}

	parsed, err := parseWithNarak(stub, "sample.hwp", []byte("fake hwp"))
	if err != nil {
		t.Fatalf("parseWithNarak: %v", err)
	}
	if _, ok := parsed.Assets["assets/my doc/img 1.bmp"]; !ok {
		t.Fatalf("expected spaced asset in parsed.Assets, got keys: %v", parsed.Assets)
	}
	if _, ok := parsed.Assets["sample_img_1.jpg"]; !ok {
		t.Fatalf("expected root asset in parsed.Assets, got keys: %v", parsed.Assets)
	}
	if !strings.Contains(parsed.Markdown, "![one](assets/my%20doc/img%201.bmp)") {
		t.Fatalf("expected encoded image link in markdown, got:\n%s", parsed.Markdown)
	}
	if !strings.Contains(parsed.Markdown, "![two](sample_img_1.jpg)") {
		t.Fatalf("expected root image link in markdown, got:\n%s", parsed.Markdown)
	}
}

func TestParseWithNarakTrimsTrailingSpaceInStem(t *testing.T) {
	stubDir := t.TempDir()
	var stub string
	if runtime.GOOS == "windows" {
		stub = filepath.Join(stubDir, "nk.cmd")
		script := "@echo off\r\n" +
			"setlocal\r\n" +
			"if not \"%1\"==\"convert\" exit /b 1\r\n" +
			"if not \"%2\"==\"-o\" exit /b 1\r\n" +
			"echo # %~n5> \"%~3\\out.md\"\r\n" +
			"echo.>> \"%~3\\out.md\"\r\n" +
			"echo stem=[%~n5]>> \"%~3\\out.md\"\r\n" +
			"exit /b 0\r\n"
		if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
			t.Fatalf("write stub: %v", err)
		}
	} else {
		stub = filepath.Join(stubDir, "nk")
		script := "#!/bin/sh\n" +
			"if [ \"$1\" = \"convert\" ] && [ \"$2\" = \"-o\" ]; then\n" +
			"  name=$(basename \"$5\" .xlsx)\n" +
			"  printf '# %s\\n\\nstem=[%s]\\n' \"$name\" \"$name\" > \"$3/out.md\"\n" +
			"  exit 0\n" +
			"fi\n" +
			"exit 1\n"
		if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
			t.Fatalf("write stub: %v", err)
		}
	}
	parsed, err := parseWithNarak(stub, "Report .xlsx", []byte("fake xlsx"))
	if err != nil {
		t.Fatalf("parseWithNarak: %v", err)
	}
	if !strings.Contains(parsed.Markdown, "stem=[Report]") {
		t.Fatalf("expected trimmed stem in temp filename, got:\n%s", parsed.Markdown)
	}
}

func TestNarakTimeoutIsRecognized(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stub is a shell script")
	}
	stub := filepath.Join(t.TempDir(), "nk")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := narakConvertTimeout
	narakConvertTimeout = 100 * time.Millisecond
	defer func() { narakConvertTimeout = old }()
	if _, err := parseWithNarak(stub, "a.hwp", []byte("x")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want a deadline error", err)
	}
}
