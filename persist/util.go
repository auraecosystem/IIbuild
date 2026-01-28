package persist

import (
	"unsafe"
)

func sizeof[T any]() uintptr {
	var t T
	return unsafe.Sizeof(t)
}

// Equivalent of C++'s reinterpret_cast for pointers.
func reinterpret[To any, Frm any](p *Frm) *To {
	return (*To)(unsafe.Pointer(p))
}
