package persist

import (
	"reflect"
	"unsafe"
)

type Slice[T any] struct {
	data   Pointer[T]
	length int32
}

func (s *Slice[T]) Get() []T {
	return unsafe.Slice(s.data.Get(), s.length)
}

func (s *Slice[T]) Make(a *Allocator, length int) []T {
	var zero T
	ptr := a.alloc(unsafe.Sizeof(zero) * uintptr(length), unsafe.Alignof(zero))
	s.data.Set((*T)(ptr))
	s.length = int32(length)
	return unsafe.Slice((*T)(ptr), length)
}

func (s *Slice[T]) Len() int {
	return int(s.length)
}

func (s *Slice[T]) CopyFrom(a *Allocator, src []T) []T {
	dst := s.Make(a, len(src))
	copy(dst, src)
	return dst
}

func (s *Slice[T]) GenericValue() reflect.Value {
	return reflect.ValueOf(s.Get())
}

func (s *Slice[T]) GenericOffset() int32 {
	return s.data.offset
}
