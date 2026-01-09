package persist

import (
	"os"
	"sync/atomic"
	"unsafe"
)

// 10GB of *virtual* memory.
// Note that this does not take up physical memory unless used.
const allocatorSize = 10 * 1024 * 1024 * 1024

type Allocator[T any] struct {
	next uintptr

        base uintptr
        end uintptr
        root *T
}

func (a *Allocator[T]) alloc(n uintptr) unsafe.Pointer {
	// Round up to the nearest 8 bytes.
	// Structs in go are padded automatically, but without this line, a single
	// unpadded value would break alignment for everyone (eg. []byte).
	n = (n + 7) & ^uintptr(7)
	newNext := atomic.AddUintptr(&a.next, n)
        // This should never happen - we have a ridiculously large amount of space.
        // If you're caching more than 10GB, you've got bigger problems.
        if newNext >= a.end {
                panic("Ran out of size in allocator")
        }
	return unsafe.Pointer(newNext - n)
}

func (a *Allocator[T]) Close(path string) error {
        if len(path) != 0 {
           buf := unsafe.Slice((*byte)(unsafe.Pointer(a.base)), a.next - a.base)
           tmp := path + ".tmp"
           err := os.WriteFile(tmp, buf, 0644)
           if err != nil {
                os.Remove(tmp)
           }
           os.Rename(tmp, path)
        }
	return munmap(a.base, a.end - a.base)
}

func (a *Allocator[T]) Root() *T {
        // Verification is expensive. Reflection is slow.
        if os.Getenv("SISO_DEBUG") == "1" {
                a.Verify()
        }
        return a.root
}

func NewAllocator[T any](schemaVersion uint32) (*Allocator[T], error) {
	baseAddr, err := mmapAnonymous(allocatorSize)
	if err != nil {
		return nil, err
	}
	allocator := &Allocator[T]{
		next: baseAddr,
                base: baseAddr,
                end: baseAddr + uintptr(allocatorSize),
	}

	// Header and magicBytes are defined in read.go
	// Assuming Header is the first thing allocated.
	header := New[Header](allocator)
	header.MagicBytes = magicBytes
	header.SchemaVersion = schemaVersion
	header.MmapAddress = baseAddr
        allocator.root = New[T](allocator)

	return allocator, nil
}

// Creates a value of a given type in the mmap.
func New[T any, A any](a *Allocator[A]) *T {
	var zero T
	size := unsafe.Sizeof(zero)
	ptr := a.alloc(size)
	return (*T)(ptr)
}

// Creates a new empty slice with fixed capacity in the mmap.
func MakeSlice[T any, A any](a *Allocator[A], capacity int, length int) []T {
        var zero T
	ptr := a.alloc(unsafe.Sizeof(zero) * uintptr(capacity))
	return unsafe.Slice((*T)(ptr), capacity)[:length]
}

// Copies a string into the mmap.
func CopyString[T any](a *Allocator[T], s string) string {
	slice := CopySlice(a, []byte(s))
        // Calling string(slice) actually creates a copy of the slice outside of the mmap.
        return unsafe.String(&slice[0], len(s))
}

// Copies a slice into the mmap.
func CopySlice[T any, A any](a *Allocator[A], value []T) []T {
	if len(value) == 0 {
		return nil
	}
        // It comes as n capacity, but 0 length. Set the length manually.
	slice := MakeSlice[T](a, len(value), len(value))
	copy(slice, value)
	return slice
}
