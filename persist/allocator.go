package persist

import (
	"os"
	"unsafe"
)

// If this is increased, we will also need to change Pointer to be 64 bits.
const allocatorSize = 1 << 31

type Allocator struct {
	next uintptr
	base uintptr
	end  uintptr
	// A mapping from old address to new address.
	sharedPointers map[uintptr]uintptr
}

func (a *Allocator) alloc(n uintptr, align uintptr) unsafe.Pointer {
	next := a.next + (align-1) & ^(align-1)
	a.next = next + n
	return unsafe.Pointer(next)
}

func Persist[T any](a *Allocator, path string, root *T) error {
	header := (*Header)(unsafe.Pointer(a.base))
	header.schemaVersion = SchemaVersion[T]()
	SerializePointer(a, &root, func(a *Allocator, t *T) {
		any(t).(Serializable).Serialize(a)
	})
	header.root = uintptr(unsafe.Pointer(root))

	buf := unsafe.Slice((*byte)(unsafe.Pointer(a.base)), a.next-a.base)
	tmp := path + ".tmp"
	// Write atomically with the rename trick.
	err := os.WriteFile(tmp, buf, 0644)
	if err != nil {
		os.Remove(tmp)
		return err
	}
	err = os.Rename(tmp, path)
	return err
}

func PersistFullCopy[T any](path string, root *T) error {
	a, err := NewAllocator()
	if err != nil {
		return err
	}
	// Un-mmap it.
	defer a.Close()
	return Persist(a, path, root)
}

func (a *Allocator) Close() error {
	return munmap(a.base, a.end-a.base)
}

func NewAllocator() (*Allocator, error) {
	baseAddr, err := mmapAnonymous(allocatorSize)
	if err != nil {
		return nil, err
	}
	allocator := &Allocator{
		next:           baseAddr,
		base:           baseAddr,
		end:            baseAddr + uintptr(allocatorSize),
		sharedPointers: make(map[uintptr]uintptr),
	}

	// Header and magicBytes are defined in read.go
	// Assuming Header is the first thing allocated.
	header := New[Header](allocator)
	header.magicBytes = magicBytes
	header.headerVersion = SchemaVersion[Header]()
	header.baseAddr = baseAddr
	return allocator, nil
}

// Creates a value of a given type in the mmap.
func New[T any](a *Allocator) *T {
	var zero T
	ptr := a.alloc(unsafe.Sizeof(zero), unsafe.Alignof(zero))
	return (*T)(ptr)
}

func MakeSlice[T any](a *Allocator, length int) []T {
	var zero T
	ptr := a.alloc(unsafe.Sizeof(zero)*uintptr(length), unsafe.Alignof(zero))
	return unsafe.Slice((*T)(ptr), length)
}

func (a *Allocator) IsInBuf(ptr unsafe.Pointer) bool {
	addr := (uintptr)(ptr)
	return (addr >= a.base && addr < a.end) || addr == 0
}

func (a *Allocator) DebugString(v any) string {
	return debugString(v, uintptr(a.base))
}
