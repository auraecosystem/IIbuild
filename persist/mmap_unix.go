package persist

import (
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

func munmap(start uintptr, size uintptr) error {
	return unix.MunmapPtr(unsafe.Pointer(start), size)
}

func mmapFileAt(f *os.File, addr uintptr, length int64) error {
	_, err := unix.MmapPtr(
		int(f.Fd()),
		0,
		unsafe.Pointer(addr),
		uintptr(length),
		unix.PROT_READ|unix.PROT_WRITE,
		unix.MAP_FIXED_NOREPLACE|unix.MAP_PRIVATE,
	)
	return err
}

// Returns (success, error)
func mmapAnonymousAt(addr uintptr, length int64) (bool, error) {
	_, err := unix.MmapPtr(
		-1,
		0,
		unsafe.Pointer(addr),
		uintptr(length),
		unix.PROT_READ|unix.PROT_WRITE,
		unix.MAP_FIXED_NOREPLACE|unix.MAP_ANONYMOUS|unix.MAP_PRIVATE,
	)
	// This error is recoverable. We need to return it though because we can't check EEXIST on non-linux platforms.
	if err == unix.EEXIST {
		return false, nil
	}
	return err == nil, err
}
