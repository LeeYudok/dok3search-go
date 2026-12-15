//go:build unix

package index

import (
	"os"
	"sync"
	"syscall"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func mapFileReadOnly(path string) ([]byte, func() error, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, domain.WrapError(domain.ErrKindIndex, "open index segment", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, domain.WrapError(domain.ErrKindIndex, "stat index segment", err)
	}
	size := info.Size()
	if size <= 0 {
		_ = f.Close()
		return nil, nil, domain.NewError(domain.ErrKindIndex, "index segment is empty")
	}
	data, err := syscall.Mmap(int(f.Fd()), 0, int(size), syscall.PROT_READ, syscall.MAP_SHARED)
	_ = f.Close()
	if err != nil {
		return nil, nil, domain.WrapError(domain.ErrKindIndex, "mmap index segment", err)
	}
	var once sync.Once
	unmap := func() error {
		var uErr error
		once.Do(func() {
			uErr = syscall.Munmap(data)
		})
		return uErr
	}
	return data, unmap, nil
}
