package storage

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

var tmpSeq atomic.Uint64

// AtomicWrite writes bytes to a sibling temp file, fsyncs and closes it BEFORE renaming
// (Windows-safe), and retries briefly on os.ErrPermission (Windows AV/EDR lock).
func AtomicWrite(path string, data []byte) error {
	tmp, err := stageTempFile(path, data)
	if err != nil {
		return err
	}
	if err := renameWithRetry(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return domain.WrapError(domain.ErrKindStorage, "rename temp file", err)
	}
	return nil
}

func stageTempFile(path string, data []byte) (string, error) {
	return stageTemp(path, func(f *os.File) error {
		_, err := f.Write(data)
		return err
	})
}

// stageCopy stages a copy of src next to path without loading it into memory.
func stageCopy(path, src string) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	return stageTemp(path, func(f *os.File) error {
		_, err := io.Copy(f, in)
		return err
	})
}

// createTemp creates a uniquely named temp file for path; CleanupStaleTemps
// removes leftovers of an interrupted run.
func createTemp(path string) (*os.File, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "create dir", err)
	}
	f, err := os.Create(filepath.Join(dir, fmt.Sprintf(".%s.tmp.%d.%d", filepath.Base(path), os.Getpid(), tmpSeq.Add(1))))
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "create temp file", err)
	}
	return f, nil
}

// stageTemp writes, fsyncs and closes a temp file for path and returns its name.
func stageTemp(path string, write func(f *os.File) error) (string, error) {
	f, err := createTemp(path)
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	if err := write(f); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return "", domain.WrapError(domain.ErrKindStorage, "write temp file", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return "", domain.WrapError(domain.ErrKindStorage, "sync temp file", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return "", domain.WrapError(domain.ErrKindStorage, "close temp file", err)
	}
	return tmp, nil
}

func renameWithRetry(src, dst string) error {
	delays := []time.Duration{5 * time.Millisecond, 10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond}
	var lastErr error
	for i := 0; i <= len(delays); i++ {
		if err := os.Rename(src, dst); err == nil {
			return nil
		} else {
			lastErr = err
			if !errors.Is(err, os.ErrPermission) || i == len(delays) {
				break
			}
			time.Sleep(delays[i])
		}
	}
	return lastErr
}

// CleanupStaleTemps removes leftover .*.tmp.* files in dir.
func CleanupStaleTemps(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") && strings.Contains(name, ".tmp.") {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

// SHA256Hex returns lowercase hex SHA-256 of data.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
