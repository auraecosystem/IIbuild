package persist

import (
	"reflect"
	"unsafe"
)

type String struct {
	data   Pointer[byte]
	length int32
}

func (s *String) Get() string {
	return unsafe.String(s.data.Get(), s.length)
}

func (s *String) CopyFrom(a *Allocator, src string) string {
	s.length = int32(len(src))
	ptr  := (*byte)(unsafe.Pointer(a.alloc(uintptr(len(src)), 1)))
	s.data.Set(ptr)
	copy(unsafe.Slice(ptr, len(src)), src)
	return unsafe.String(ptr, len(src))
}

func (s *String) GenericValue() reflect.Value {
	return reflect.ValueOf(s.Get())
}

func (s *String) Len() int {
	return int(s.length)
}

func (s *String) GenericOffset() int32 {
	return s.data.offset
}
