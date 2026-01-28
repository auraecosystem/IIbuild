// Package serde provides functionality for serializing and deserializing Go data structures.
package serde

import (
	"unsafe"
)

type Unmarshaler struct {
	base uintptr
	buf  []byte
}

func NewUnmarshaler(buf []byte) *Unmarshaler {
	return &Unmarshaler{
		base: uintptr(unsafe.Pointer(&buf[0])),
		buf:  buf,
	}
}

func (u *Unmarshaler) ptr(offset Offset) unsafe.Pointer {
	if offset == 0 {
		return nil
	}
	return unsafe.Pointer(u.base + uintptr(offset))
}

func ReadRaw[T any](u *Unmarshaler, addr uintptr) (T, uintptr) {
	var t T
	return *(*T)(addr), addr + unsafe.Sizeof(t)
}

func ReadRawSlice[T any](u *Unmarshaler, addr uintptr) ([]T, uintptr) {
	fixedSlice, next := ReadRaw[Slice](u, addr)
	return unsafe.Slice((*T)(u.ptr(fixedSlice.offset)), fixedSlice.length), next
}

func ReadString(u *Unmarshaler, addr uintptr) (string, uintptr) {
	bytes, next := ReadRawSlice[byte](u, addr)
	return unsafe.String(unsafe.SliceData(bytes), len(bytes)), next
}

// Unmarshalable interface for types that know how to unmarshal themselves.
// The Offset is where the type's data begins.
type Unmarshalable interface {
	Unmarshal(u *Unmarshaler, addr uintptr)
}

// Unmarshal dispatch function.
// dst must be a pointer to the type to be unmarshaled.
func Unmarshal[T any](u *Unmarshaler, addr uintptr) (T, uintptr) {
	var t T
	switch v := any(t).(type) {
	case *string:
		return ReadString(u, addr)
	case *int:
		return ReadRaw[int](u, addr)
	case Unmarshalable:
		return v.Unmarshal(u, addr)
	case *Unmarshalable:
		return ReadPointer(u, addr, v.Unmarshal)
	case []Unmarshalable:
		return ReadSlice(u, addr, v.Unmarshal)
		// TODO: Add cases for *Unmarshalable, *[]Unmarshalable, **Unmarshalable
	}
	panic("Unsupported types")
}

// ReadPointer reads an offset and then unmarshals the data at that offset.
func ReadPointer[T any](u *Unmarshaler, addr uintptr, unmarshalElem func(u *Unmarshaler, addr uintptr, dst *T) error) *T {
	elemOffset := (*Offset)(unsafe.Pointer(addr))
	if elemOffset == 0 {
		return nil
	}
	v := new(T)
	unmarshalElem(u, elemOffset, v)
	return v
}

// ReadSlice reads slice metadata and unmarshals each element.
func ReadSlice[T any](u *Unmarshaler, addr uintptr, unmarshalElem func(u *Unmarshaler, offset Offset, dst *T) error, dst *[]T) error {
	fixedSlice := (*Slice)(unsafe.Pointer(addr))
	if fixedSlice.length == 0 {
		return nil
	}
	slice := make([]T, fixedSlice.length)
	for i := 0; i < fixedSlice.length; i++ {
		unmarshalElem(u, offsets[i], &slice[i])
	}
	return slice
}
