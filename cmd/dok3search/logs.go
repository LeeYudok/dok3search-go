package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

const (
	defaultLogMaxMB = 10
	defaultLogKeep  = 5
	logRetryDelay   = time.Minute
)

// LogConfig selects the optional log file (#60).
type LogConfig struct {
	File     string // empty: console only
	MaxMB    int
	Keep     int // rotated files kept next to File
	Requests bool
}

func loadLogConfig(getenv func(string) string) (LogConfig, error) {
	c := LogConfig{File: strings.TrimSpace(getenv("DOK3_LOG_FILE")), MaxMB: defaultLogMaxMB, Keep: defaultLogKeep}
	for _, f := range []struct {
		name string
		dst  *int
		most int
	}{{"DOK3_LOG_MAX_MB", &c.MaxMB, 10240}, {"DOK3_LOG_KEEP", &c.Keep, 100}} {
		raw := strings.TrimSpace(getenv(f.name))
		if raw == "" {
			continue
		}
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > f.most {
			return LogConfig{}, fmt.Errorf("invalid %s %q (want 1 to %d)", f.name, raw, f.most)
		}
		*f.dst = v
	}
	var err error
	if c.Requests, err = parseStrictBool(getenv("DOK3_LOG_REQUESTS"), false); err != nil {
		return LogConfig{}, fmt.Errorf("DOK3_LOG_REQUESTS: %w", err)
	}
	return c, nil
}

// checkLogLocation keeps the log out of the source folder, where it would be
// indexed as a document and change on every refresh.
func checkLogLocation(file, source string) error {
	if file == "" || source == "" {
		return nil
	}
	abs := func(p string) (string, error) {
		p, err := filepath.Abs(p)
		if err != nil {
			return "", err
		}
		// The log and its folder may not exist yet: resolve what does.
		rest := ""
		for dir := p; ; dir = filepath.Dir(dir) {
			if real, err := filepath.EvalSymlinks(dir); err == nil {
				return filepath.Join(real, rest), nil
			}
			if dir == filepath.Dir(dir) {
				return p, nil
			}
			rest = filepath.Join(filepath.Base(dir), rest)
		}
	}
	f, err := abs(file)
	if err != nil {
		return err
	}
	s, err := abs(source)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(s, f); err == nil && filepath.IsLocal(rel) {
		return errors.New("DOK3_LOG_FILE must be outside DOK3_SOURCE_DIR")
	}
	return nil
}

// logFile appends lines to a file and rotates it by size: name, name.1 (newest)
// up to name.<keep>. A failure is reported on the console once and retried
// later; it never reaches the caller.
type logFile struct {
	path    string
	max     int64
	keep    int
	console io.Writer
	now     func() time.Time

	mu      sync.Mutex
	f       *os.File
	size    int64
	retryAt time.Time // no open or rotation is tried before
	failing bool
}

func newLogFile(cfg LogConfig, console io.Writer) *logFile {
	l := &logFile{path: cfg.File, max: int64(cfg.MaxMB) << 20, keep: cfg.Keep, console: console, now: time.Now}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.open()
	return l
}

func (l *logFile) fail(err error) {
	l.retryAt = l.now().Add(logRetryDelay)
	if !l.failing {
		l.failing = true
		fmt.Fprintf(l.console, "dok3search: log file problem, will retry: %v\n", err)
	}
}

func (l *logFile) open() {
	err := os.MkdirAll(filepath.Dir(l.path), 0o755)
	if err == nil {
		l.f, err = os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	}
	if err != nil {
		l.f = nil
		l.fail(err)
		return
	}
	l.size = 0
	if fi, err := l.f.Stat(); err == nil {
		l.size = fi.Size()
	}
}

// rotate shifts the files by one. When a rename fails, for example because
// another program holds the file on Windows, logging goes on in the same file.
func (l *logFile) rotate() {
	_ = l.f.Close()
	l.f = nil
	name := func(n int) string { return l.path + "." + strconv.Itoa(n) }
	err := os.Remove(name(l.keep))
	if os.IsNotExist(err) {
		err = nil
	}
	for n := l.keep - 1; n >= 1 && err == nil; n-- {
		if err = os.Rename(name(n), name(n+1)); os.IsNotExist(err) {
			err = nil
		}
	}
	if err == nil {
		err = os.Rename(l.path, name(1))
	}
	if err != nil {
		l.fail(err)
	}
	l.open()
}

// write adds one entry; every line of msg gets the time and level.
func (l *logFile) write(level, msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	head := now.Format("2006-01-02T15:04:05.000Z07:00") + " " + level + " "
	var b strings.Builder
	for line := range strings.Lines(strings.TrimRight(msg, "\r\n")) {
		b.WriteString(head)
		b.WriteString(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, strings.TrimRight(line, "\r\n")))
		b.WriteByte('\n')
	}
	mayRetry := !now.Before(l.retryAt)
	if l.f == nil && mayRetry {
		l.open()
	}
	if l.f != nil && l.size > 0 && l.size+int64(b.Len()) > l.max && mayRetry {
		l.rotate()
	}
	if l.f == nil {
		return
	}
	n, err := l.f.WriteString(b.String())
	l.size += int64(n)
	if err != nil {
		_ = l.f.Close()
		l.f = nil
		l.fail(err)
	} else if !now.Before(l.retryAt) {
		l.failing = false
	}
}

func (l *logFile) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil {
		_ = l.f.Close()
		l.f = nil
	}
	l.retryAt = l.now().Add(logRetryDelay)
}

// logs is the log file of this process, nil when none is configured.
var logs atomic.Pointer[logFile]

// startLogFile opens the configured log file and returns the function that
// closes it. The console output does not change.
func startLogFile(cfg LogConfig) func() {
	if cfg.File == "" {
		if cfg.Requests {
			fmt.Fprintln(os.Stderr, "dok3search: DOK3_LOG_REQUESTS has no effect without DOK3_LOG_FILE")
		}
		return func() {}
	}
	l := newLogFile(cfg, os.Stderr)
	logs.Store(l)
	logOnly("INFO", "dok3search %s started (pid %d)", Version, os.Getpid())
	return func() {
		logOnly("INFO", "dok3search stopped")
		logs.Store(nil)
		l.close()
	}
}

// logTo prints a line on the console, as it always was, and adds it to the log file.
func logTo(console io.Writer, level, format string, args ...any) {
	fmt.Fprintf(console, format+"\n", args...)
	logOnly(level, format, args...)
}

func logOnly(level, format string, args ...any) {
	if l := logs.Load(); l != nil {
		l.write(level, fmt.Sprintf(format, args...))
	}
}

type errorLogWriter struct{}

func (errorLogWriter) Write(p []byte) (int, error) {
	logTo(os.Stderr, "ERROR", "%s", strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

// httpErrorLog sends net/http's own messages to the log file as well.
func httpErrorLog() *log.Logger {
	if logs.Load() == nil {
		return nil
	}
	return log.New(errorLogWriter{}, "", 0)
}

// statusWriter records the response status.
type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the original writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// logRequests adds one line per request to the log file. It records a fixed
// route name only: paths carry file names, and queries, headers and bodies
// carry search terms and tokens.
func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		done := false
		defer func() {
			status := sw.status
			if status == 0 {
				status = http.StatusOK
			}
			if !done { // the handler panicked; net/http drops the connection
				status = http.StatusInternalServerError
			}
			logOnly("INFO", "request method=%s route=%s status=%d bytes=%d ms=%.1f", methodName(r.Method), routeName(r.URL.Path), status, sw.bytes, float64(time.Since(start).Microseconds())/1000)
		}()
		next.ServeHTTP(sw, r)
		done = true
	})
}

func methodName(m string) string {
	if slices.Contains([]string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}, m) {
		return m
	}
	return "other"
}

func routeName(path string) string {
	if slices.Contains([]string{"/", "/health", "/health/ready", "/metrics", "/mcp", "/acp", "/a2a", "/llms.txt", "/.well-known/agent.json"}, path) {
		return path
	}
	rest, ok := strings.CutPrefix(path, "/api/v1/")
	if !ok {
		return "other"
	}
	group, more, _ := strings.Cut(rest, "/")
	if !slices.Contains([]string{"auth", "corpora", "search", "files", "documents", "index", "sources"}, group) {
		return "other"
	}
	if more != "" {
		return "/api/v1/" + group + "/*"
	}
	return "/api/v1/" + group
}
