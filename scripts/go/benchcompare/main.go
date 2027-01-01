//go:build unix

// Command benchcompare measures dok3search-go and dok3search-rs (Rust,
// Tantivy) on the same documents (see BENCHMARK.md): build time, binary size,
// cold index, disk, memory, HTTP search and warm restart. Run it from the
// repository root:
//
//	go run ./scripts/go/benchcompare [-rust-repo ../dok3search-rs] [-go-only]
//
// The documents come from the Rust repository, which is only read.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	rustRepo := flag.String("rust-repo", "../dok3search-rs", "checkout of dok3search-rs")
	rustTarget := flag.String("rust-target", filepath.Join(os.TempDir(), "dok3-bench-rust-target"), "cargo target directory, kept between runs")
	goOnly := flag.Bool("go-only", false, "measure only dok3search-go")
	flag.Parse()
	if err := run(*rustRepo, *rustTarget, *goOnly); err != nil {
		fmt.Fprintln(os.Stderr, "benchcompare:", err)
		os.Exit(1)
	}
}

func run(rustRepo, rustTarget string, goOnly bool) error {
	manifest := filepath.Join(rustRepo, "backend", "rust", "Cargo.toml")
	if _, err := os.Stat(manifest); err != nil {
		return fmt.Errorf("no dok3search-rs at %s (set -rust-repo): %w", rustRepo, err)
	}
	if _, err := exec.LookPath("cargo"); err != nil && !goOnly {
		return fmt.Errorf("cargo is needed for the Rust half (or use -go-only): %w", err)
	}
	tmp, err := os.MkdirTemp("", "dok3-rust-vs-go-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	fmt.Println("=== Environment ===")
	versions := [][]string{{"uname", "-srm"}, {"go", "version"}}
	if !goOnly {
		versions = append(versions, []string{"rustc", "--version"}, []string{"cargo", "--version"})
	}
	for _, v := range versions {
		if err := command(nil, v...); err != nil {
			return err
		}
	}

	corpus := filepath.Join(tmp, "corpus")
	for name, from := range map[string]string{"samples": "frontend/src/samples", "manual": "docs/manual"} {
		if err := os.CopyFS(filepath.Join(corpus, name), os.DirFS(filepath.Join(rustRepo, filepath.FromSlash(from)))); err != nil {
			return err
		}
	}

	fmt.Println("\n=== [1] Build Time & Binary Size ===")
	goBin, bench := filepath.Join(tmp, "dok3search-go"), filepath.Join(tmp, "dok3bench")
	offline := []string{"CGO_ENABLED=0", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off"}
	cold, err := timed(offline, "go", "build", "-a", "-o", goBin, "./cmd/dok3search")
	if err != nil {
		return err
	}
	again, err := timed(offline, "go", "build", "-o", goBin, "./cmd/dok3search")
	if err != nil {
		return err
	}
	size, err := megabytes(goBin)
	if err != nil {
		return err
	}
	fmt.Printf("Go cold rebuild (-a): %.2fs | Go incremental: %.2fs | Go binary: %.2f MB\n", cold, again, size)
	if err := command(offline, "go", "build", "-o", bench, "./cmd/dok3bench"); err != nil {
		return err
	}
	servers := [][2]string{{"go", goBin}}
	if !goOnly {
		took, err := timed([]string{"CARGO_TARGET_DIR=" + rustTarget}, "cargo", "build", "--release", "--manifest-path", manifest, "-p", "dok3-server", "--quiet")
		if err != nil {
			return err
		}
		rustBin := filepath.Join(rustTarget, "release", "dok3search")
		if size, err = megabytes(rustBin); err != nil {
			return err
		}
		fmt.Printf("Rust release build:   %.2fs | Rust binary: %.2f MB\n", took, size)
		servers = append(servers, [2]string{"rust", rustBin})
	}

	fmt.Println("\n=== [2] Synthetic Parity Suite (Pure-Go) ===")
	if err := command(nil, bench, "-mode", "synthetic", "-suite", "all", "-threads", "4", "-iterations", "500", "-warmup", "50"); err != nil {
		return err
	}
	for _, s := range servers {
		if err := measure(s[0], s[1], bench, corpus, filepath.Join(tmp, "data-"+s[0])); err != nil {
			return fmt.Errorf("%s: %w", s[0], err)
		}
	}
	return nil
}

func command(env []string, args ...string) error {
	c := exec.Command(args[0], args[1:]...)
	c.Env = append(os.Environ(), env...)
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		return fmt.Errorf("%s: %w", strings.Join(args, " "), err)
	}
	return nil
}

func timed(env []string, args ...string) (float64, error) {
	began := time.Now()
	err := command(env, args...)
	return time.Since(began).Seconds(), err
}

func megabytes(path string) (float64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return float64(fi.Size()) / (1 << 20), nil
}

// server is a running search server.
type server struct {
	cmd  *exec.Cmd
	done chan struct{}
	base string
	docs int
	took float64 // seconds until it was ready with documents
}

func start(bin, corpus, data string, fast bool) (*server, error) {
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	port := free.Addr().(*net.TCPAddr).Port
	free.Close()
	log, err := os.Create(data + ".log")
	if err != nil {
		return nil, err
	}
	defer log.Close()
	s := &server{cmd: exec.Command(bin), done: make(chan struct{}), base: fmt.Sprintf("http://127.0.0.1:%d", port)}
	s.cmd.Env = append(os.Environ(), "DOK3_BIND=127.0.0.1", fmt.Sprintf("DOK3_PORT=%d", port), "DOK3_SOURCE_DIR="+corpus,
		"DOK3_DATA_DIR="+data, fmt.Sprintf("DOK3_FAST_STARTUP=%t", fast), "DOK3_ENABLE_ADMIN=false")
	s.cmd.Stdout, s.cmd.Stderr = log, log
	began := time.Now()
	if err := s.cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		_ = s.cmd.Wait()
		close(s.done)
	}()
	for time.Since(began) < time.Minute {
		if s.docs = documents(s.base); s.docs > 0 {
			s.took = time.Since(began).Seconds()
			return s, nil
		}
		select {
		case <-s.done:
			raw, _ := os.ReadFile(log.Name())
			return nil, fmt.Errorf("the server exited:\n%s", raw)
		case <-time.After(20 * time.Millisecond):
		}
	}
	s.stop()
	raw, _ := os.ReadFile(log.Name())
	return nil, fmt.Errorf("the server is not ready after a minute:\n%s", raw)
}

// documents is the number of documents of a ready server, otherwise 0.
func documents(base string) int {
	resp, err := http.Get(base + "/health/ready")
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	var health struct {
		Documents int `json:"document_count"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&health) != nil {
		return 0
	}
	return health.Documents
}

func (s *server) stop() {
	_ = s.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-s.done:
	case <-time.After(30 * time.Second):
		_ = s.cmd.Process.Kill()
		<-s.done
	}
}

func measure(name, bin, bench, corpus, data string) error {
	fmt.Printf("\n=== [3] Real Corpus Benchmark: %s ===\n", name)
	if err := os.MkdirAll(data, 0o755); err != nil {
		return err
	}
	s, err := start(bin, corpus, data, false)
	if err != nil {
		return err
	}
	err = func() error {
		defer s.stop()
		out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(s.cmd.Process.Pid)).Output()
		if err != nil {
			return err
		}
		rss, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
		if err != nil {
			return err
		}
		disk, err := blocks(data)
		if err != nil {
			return err
		}
		fmt.Printf("%s cold index: docs=%d time=%.2fs (%.1f docs/s) disk=%.2fMB rss=%.2fMB\n",
			name, s.docs, s.took, float64(s.docs)/s.took, disk, rss/1024)
		for _, c := range []string{"1", "4", "16"} {
			fmt.Printf("--- %s HTTP search (concurrency=%s) ---\n", name, c)
			if err := command(nil, bench, "-mode", "http-load", "-base-url", s.base, "-threads", c, "-iterations", "200", "-warmup", "30"); err != nil {
				return err
			}
		}
		return nil
	}()
	if err != nil {
		return err
	}
	if s, err = start(bin, corpus, data, true); err != nil {
		return err
	}
	s.stop()
	fmt.Printf("%s warm restart (fast_startup=true): %.2fs\n", name, s.took)
	return nil
}

// blocks is the disk space of a directory in MB, like du.
func blocks(dir string) (float64, error) {
	var n int64
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			n += int64(st.Blocks) * 512
		}
		return nil
	})
	return float64(n) / (1 << 20), err
}
