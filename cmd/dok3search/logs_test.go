package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func readLog(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestLogRotationKeepsNewestFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "a.log")
	var console bytes.Buffer
	l := newLogFile(LogConfig{File: path, MaxMB: 1, Keep: 2}, &console)
	defer l.close()
	l.max = 200
	for i := range 20 {
		l.write("INFO", fmt.Sprintf("entry %02d %s", i, strings.Repeat("x", 40)))
	}
	var all string
	for _, name := range []string{path + ".2", path + ".1", path} {
		got := readLog(t, name)
		if len(got) == 0 || len(got) > 200 {
			t.Errorf("%s has %d bytes", filepath.Base(name), len(got))
		}
		all += got
	}
	if _, err := os.Stat(path + ".3"); !os.IsNotExist(err) {
		t.Error("more files than DOK3_LOG_KEEP")
	}
	seen := regexp.MustCompile(`entry (\d\d)`).FindAllStringSubmatch(all, -1)
	for i, m := range seen {
		if want := fmt.Sprintf("%02d", 20-len(seen)+i); m[1] != want {
			t.Fatalf("entry %s, want %s: lines lost or out of order", m[1], want)
		}
	}
	if len(seen) < 3 || console.Len() != 0 {
		t.Errorf("%d entries, console %q", len(seen), console.String())
	}
}

func TestLogLinesAreStampedAndSafe(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.log")
	l := newLogFile(LogConfig{File: path, MaxMB: 1, Keep: 1}, io.Discard)
	l.write("ERROR", "first\nforged \x1b[31mline\r\n")
	l.close()
	lines := strings.Split(strings.TrimSuffix(readLog(t, path), "\n"), "\n")
	stamp := regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}(Z|[+-]\d\d:\d\d) ERROR `)
	if len(lines) != 2 || !stamp.MatchString(lines[0]) || !stamp.MatchString(lines[1]) || strings.ContainsAny(lines[1], "\x1b\r") {
		t.Errorf("%q", lines)
	}
}

func TestLogFailureIsReportedOnceAndRecovers(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "logs")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil { // a file where the folder should be
		t.Fatal(err)
	}
	var console bytes.Buffer
	path := filepath.Join(blocker, "a.log")
	l := newLogFile(LogConfig{File: path, MaxMB: 1, Keep: 1}, &console)
	defer l.close()
	clock := time.Now()
	l.now = func() time.Time { return clock }
	for range 3 {
		clock = clock.Add(2 * logRetryDelay)
		l.write("INFO", "lost")
	}
	if n := strings.Count(console.String(), "log file problem"); n != 1 {
		t.Fatalf("reported %d times: %s", n, console.String())
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(2 * logRetryDelay)
	l.write("INFO", "back")
	if got := readLog(t, path); !strings.Contains(got, "back") {
		t.Errorf("not recovered: %q", got)
	}
}

func TestLogKeepsWritingWhenRotationFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.log")
	// A folder with content in the place of a.log.1 can be neither removed nor replaced.
	if err := os.MkdirAll(filepath.Join(path+".1", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	var console bytes.Buffer
	l := newLogFile(LogConfig{File: path, MaxMB: 1, Keep: 1}, &console)
	defer l.close()
	l.max = 60
	for i := range 5 {
		l.write("INFO", fmt.Sprintf("entry %d", i))
	}
	if got := readLog(t, path); strings.Count(got, "entry") != 5 || strings.Count(console.String(), "log file problem") != 1 {
		t.Errorf("log %q, console %q", got, console.String())
	}
}

func TestLogConcurrentWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.log")
	l := newLogFile(LogConfig{File: path, MaxMB: 1, Keep: 1}, io.Discard)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				l.write("INFO", "whole line")
			}
		}()
	}
	wg.Wait()
	l.close()
	if n := len(regexp.MustCompile(`(?m) INFO whole line$`).FindAllString(readLog(t, path), -1)); n != 400 {
		t.Errorf("%d whole lines, want 400", n)
	}
}

func TestLogConfig(t *testing.T) {
	load := func(env map[string]string) (ServerConfig, error) {
		return LoadConfigFromEnv(func(k string) string { return env[k] })
	}
	cfg, err := load(nil)
	if err != nil || cfg.Log != (LogConfig{MaxMB: defaultLogMaxMB, Keep: defaultLogKeep}) {
		t.Errorf("defaults %+v, %v", cfg.Log, err)
	}
	src := t.TempDir()
	for _, env := range []map[string]string{
		{"DOK3_LOG_MAX_MB": "0"}, {"DOK3_LOG_KEEP": "x"}, {"DOK3_LOG_REQUESTS": "maybe"},
		{"DOK3_LOG_FILE": filepath.Join(src, "new", "a.log"), "DOK3_SOURCE_DIR": src},
	} {
		if _, err := load(env); err == nil {
			t.Errorf("accepted %v", env)
		}
	}
	if runtime.GOOS != "windows" { // creating links needs a privilege there
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(src, link); err != nil {
			t.Fatal(err)
		}
		if err := checkLogLocation(filepath.Join(link, "a.log"), src); err == nil {
			t.Error("a link into the source folder was accepted")
		}
	}
	if err := checkLogLocation(src+"-logs/a.log", src); err != nil {
		t.Errorf("a sibling folder was refused: %v", err)
	}
	if got := serviceLogConfig(ServerConfig{DataDir: "data"}).File; got != filepath.Join("data", "logs", "dok3search-service.log") {
		t.Errorf("service log %q", got)
	}
	if got := serviceLogConfig(ServerConfig{DataDir: "data", Log: LogConfig{File: "own.log"}}).File; got != "own.log" {
		t.Errorf("configured service log replaced by %q", got)
	}
}

func TestRequestLogHasNoSecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.log")
	cfg, err := LoadConfigFromEnv(func(k string) string {
		return map[string]string{"DOK3_LOG_FILE": path, "DOK3_LOG_REQUESTS": "true"}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Port = 0
	closeLog := startLogFile(cfg.Log)
	defer closeLog()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr, done := make(chan string, 1), make(chan error, 1)
	go func() { done <- runServer(ctx, cfg, func(a string) { addr <- a }) }()
	var base string
	select {
	case a := <-addr:
		base = "http://" + a
	case err := <-done:
		t.Fatal(err)
	}
	send := func(method, target, body string) {
		t.Helper()
		req, err := http.NewRequest(method, base+target, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer needle-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	send("POST", "/api/v1/search", `{"query":"needle-body"}`)
	send("GET", "/api/v1/search/recommendations?q=needle-query", "")
	send("GET", "/api/v1/documents/needle-id", "")
	send("GET", "/api/v1/needle-group/x", "")
	send("NEEDLE", "/needle-path", "")
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	closeLog()
	got := readLog(t, path)
	if strings.Contains(strings.ToLower(got), "needle") {
		t.Errorf("the log repeats request data:\n%s", got)
	}
	for _, want := range []string{
		" INFO dok3search-go listening on http://", "method=POST route=/api/v1/search status=", "method=GET route=/api/v1/search/* status=",
		"method=GET route=/api/v1/documents/* status=", "method=GET route=other status=", "method=other route=other status=", " INFO dok3search stopped",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
}

func TestNoLogFileByDefault(t *testing.T) {
	closeLog := startLogFile(LogConfig{MaxMB: 1, Keep: 1})
	defer closeLog()
	var console bytes.Buffer
	logTo(&console, "ERROR", "periodic refresh failed: %v", "x")
	if logs.Load() != nil || httpErrorLog() != nil || console.String() != "periodic refresh failed: x\n" {
		t.Errorf("default output changed: %q", console.String())
	}
}
