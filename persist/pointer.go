package persist

import (
	"reflect"
	"unsafe"
)

// Implementation copied from the go standard library.
type noCopy struct{}

// Lock is a no-op used by -copylocks checker from `go vet`.
func (*noCopy) Lock()   {}
func (*noCopy) Unlock() {}

// Pointer is a pointer that points to an address relative to its own address.
type Pointer[T any] struct {
	// Since it points relative to its own address it can't be moved.
	_      noCopy
	offset int32
}

func (p *Pointer[T]) New(a *Allocator) *T {
	ptr := New[T](a)
	p.Set(ptr)
	return ptr
}

func (p *Pointer[T]) Get() *T {
	if p.offset == 0 {
		return nil
	}
	return (*T)(unsafe.Pointer(uintptr(unsafe.Pointer(p)) + uintptr(p.offset)))
}

func (p *Pointer[T]) Set(value *T) {
	if value == nil {
		p.offset = 0
		return
	}
	offsetVal := int64(uintptr(unsafe.Pointer(value))) - int64(uintptr(unsafe.Pointer(p)))
	if offsetVal >= int64(allocatorSize) || offsetVal <= -int64(allocatorSize) {
		panic("Attempting to pass a pointer not allocated by the allocator.")
	}
	p.offset = int32(offsetVal)
}

func (p *Pointer[T]) IsNil() bool {
	return p.offset == 0
}

func (p *Pointer[T]) GenericValue() reflect.Value {
	return reflect.ValueOf(p.Get())
}

func (p *Pointer[T]) GenericOffset() int32 {
	return p.offset
}

type generic interface {
	GenericValue() reflect.Value
	GenericOffset() int32
}
