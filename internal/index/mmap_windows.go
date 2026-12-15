//go:build windows

package index

import (
	"os"
	"sync"
	"syscall"
	"unsafe"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// mapFileReadOnly maps path read-only with CreateFileMapping/MapViewOfFile, so
// on Windows the active generation is also served from the OS page cache rather
// than a heap copy. Windows refuses to delete or truncate a file while a view
// of it is mapped: callers release snapshots before removing generation files,
// and indexmgr retries deletions that fail while a search still holds a view.
func mapFileReadOnly(path string) ([]byte, func() error, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, domain.WrapError(domain.ErrKindIndex, "open index segment", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, domain.WrapError(domain.ErrKindIndex, "stat index segment", err)
	}
	size := info.Size()
	if size <= 0 {
		return nil, nil, domain.NewError(domain.ErrKindIndex, "index segment is empty")
	}
	if int64(int(size)) != size {
		return nil, nil, domain.NewError(domain.ErrKindIndex, "index segment too large to map")
	}

	mapping, err := syscall.CreateFileMapping(syscall.Handle(f.Fd()), nil, syscall.PAGE_READONLY, uint32(uint64(size)>>32), uint32(size), nil)
	if err != nil {
		return nil, nil, domain.WrapError(domain.ErrKindIndex, "create index segment mapping", err)
	}
	addr, err := syscall.MapViewOfFile(mapping, syscall.FILE_MAP_READ, 0, 0, uintptr(size))
	// The view keeps the mapping object (and the file) alive; neither handle is needed after this.
	_ = syscall.CloseHandle(mapping)
	if err != nil {
		return nil, nil, domain.WrapError(domain.ErrKindIndex, "map index segment view", err)
	}
	data := unsafe.Slice((*byte)(*(*unsafe.Pointer)(unsafe.Pointer(&addr))), int(size))

	var once sync.Once
	unmap := func() error {
		var uErr error
		once.Do(func() {
			uErr = syscall.UnmapViewOfFile(addr)
		})
		return uErr
	}
	return data, unmap, nil
}
