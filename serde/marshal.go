// Package serde provides functionality for serializing and deserializing Go data structures.
package serde

import (
	"unsafe"
)

const offsetSize = 8

type Offset uintptr

var magicBytes = [4]byte{'#', 's', 'r', 'd'}

// Header is at the beginning of the mmap'ed file.
type Header struct {
	magicBytes    [4]byte
	serdeVersion  uint64
	schemaVersion uint64
}

type Marshaler struct {
	upto uintptr
	base uintptr
	buf  []byte
}

func NewMarshaler() *Marshaler {
	// todo: mmap
	buf := make([]byte, 4096)
	base := uintptr(unsafe.Pointer(&buf[0]))
	return &Marshaler{
		base: base,
		upto: base,
		buf:  buf,
	}
}

type Marshalable interface {
	Marshal(m *Marshaler) Offset
}

func (m *Marshaler) offset() Offset {
	return Offset(m.upto - m.base)
}

func MarshalRaw[T any](m *Marshaler, t T) Offset {
	*(*T)(unsafe.Pointer(&m.upto)) = t
	off := m.offset()
	m.upto += unsafe.Sizeof(t)
	return off
}

func (m *Marshaler) Alloc(nbytes uintptr) (Offset, uintptr) {
	upto := m.upto
	off := m.offset()
	m.upto += nbytes
	return off, upto
}

func MakeSlice[T any](m *Marshaler, length int) (Offset, []T) {
	var t T
	totalSize := uintptr(length) * unsafe.Sizeof(t)
	off, ptr := m.Alloc(totalSize)
	return off, unsafe.Slice((*T)(unsafe.Pointer(ptr)), length)
}

type Slice struct {
	offset Offset
	length int
}

func MarshalString(m *Marshaler, src string) Offset {
	// Avoid []byte(src) to prevent string copying.
	bytes := unsafe.Slice(unsafe.StringData(src), len(src))
	return MarshalRawSlice(m, bytes)
}

// Marshals a slice by copying the raw data.
// Should be much faster than MarshalSlice.
func MarshalRawSlice[T any](m *Marshaler, src []T) Offset {
	off, dst := MakeSlice[T](m, len(src))
	copy(dst, src)
	return MarshalRaw(m, Slice{
		offset: off,
		length: len(src),
	})
}

func Marshal[T any](m *Marshaler, src T) Offset {
	switch v := any(src).(type) {
	case string:
		return MarshalString(m, v)
	case int:
		return MarshalRaw(m, v)
	case Marshalable:
		return v.Marshal(m)
	case []Marshalable:
		return MarshalSlice(m, Marshal[Marshalable], v)
	case *Marshalable:
		return MarshalPointer(m, Marshal[Marshalable], v)
	}
	panic("unsupported type")
}

func MarshalPointer[T any](m *Marshaler, marshalElem func(m *Marshaler, src T) Offset, src *T) Offset {
	if src == nil {
		return MarshalRaw(m, Offset(0))
	}
	return MarshalRaw(m, marshalElem(m, *src))
}

func MarshalSlice[T any](m *Marshaler, marshalPointee func(m *Marshaler, src T) Offset, src []T) Offset {
	off := m.offset()
	for _, v := range src {
		marshalPointee(m, v)
	}
	return MarshalRaw(m, Slice{
		offset: off,
		length: len(src),
	})
}
