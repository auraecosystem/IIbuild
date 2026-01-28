package persist

import "unsafe"

type Serializable interface {
	Serialize(*Allocator)
}

func Serialize[T Serializable](a *Allocator, t T) {
	t.Serialize(a)
}

func NoSerialize[T any](a *Allocator, t *T) {
}

func Combine[T any, U any](
	first func(*Allocator, *T, func(*Allocator, U)),
	second func(*Allocator, U),
) func(*Allocator, *T) {
	return func(a *Allocator, t *T) {
		first(a, t, second)
	}
}

func SerializePointer[T any](a *Allocator, src **T, fn func(*Allocator, *T)) {
	ptr := unsafe.Pointer(*src)
	if a.IsInBuf(ptr) {
		return
	}

	if dst, ok := a.sharedPointers[uintptr(ptr)]; ok {
		*src = (*T)(unsafe.Pointer(dst))
		return
	}

	dst := New[T](a)
	// Copy the data, then override the original pointer.
	*dst = **src
	*src = dst
	a.sharedPointers[uintptr(ptr)] = uintptr(unsafe.Pointer(dst))
	fn(a, dst)
}

// Note: Slices are not deduplicated like pointers are.
func SerializeSlice[T any](a *Allocator, src *[]T, fn func(*Allocator, *T)) {
	if a.IsInBuf(unsafe.Pointer(unsafe.SliceData(*src))) {
		return
	}

	dst := MakeSlice[T](a, len(*src))
	copy(dst, *src)
	for i, _ := range dst {
		fn(a, &dst[i])
	}
	*src = dst
}

func SerializeString(a *Allocator, src *string) {
	l := len(*src)
	if a.IsInBuf(unsafe.Pointer(unsafe.StringData(*src))) {
		return
	}
	dst := MakeSlice[byte](a, l)
	copy(dst, *src)
	*src = unsafe.String(unsafe.SliceData(dst), l)
}
