package persist

import (
	"iter"
	"unsafe"
)

type chunk struct {
	nextChunk Pointer[chunk]
	// This is the layout of a chunk, but the size is only known at runtime.
	// data [chunkSize]T
}

type List[T any] struct {
	length     uint32
	chunkSize  uint32
	firstChunk Pointer[chunk]
	lastChunk  Pointer[chunk]
}

func NewList[T any](a *Allocator, chunkSize uint32) *List[T] {
	l := New[List[T]](a)
	l.chunkSize = chunkSize
	return l
}

func (l *List[T]) Add(a *Allocator) *T {
	var t T
	size := unsafe.Sizeof(t)
	chunkOffset := l.length % l.chunkSize
	lastChunk := l.lastChunk.Get()

	if chunkOffset == 0 {
		// Out of space in the chunk. Allocate a new chunk
		// TODO: alignment is wrong because chunk is 4 bytes, not 8
		nextChunk := (*chunk)(a.alloc(unsafe.Sizeof(chunk{}) + uintptr(l.chunkSize)*size, 8))

		if l.firstChunk.IsNil() {
			l.firstChunk.Set(nextChunk)
		} else {
			lastChunk.nextChunk.Set(nextChunk)
		}
		lastChunk = nextChunk
		l.lastChunk.Set(nextChunk)
	}

	l.length += 1
	return (*T)(unsafe.Add(
		unsafe.Pointer(lastChunk),
		uintptr(chunkOffset)*size+unsafe.Sizeof(chunk{}),
	))
}

func (l *List[T]) Append(a *Allocator, t T) {
	*l.Add(a) = t
}

func (l *List[T]) All() iter.Seq[*T] {
	return func(yield func(*T) bool) {
		var t T
		size := unsafe.Sizeof(t)
		curChunk := l.firstChunk.Get()
		elementsRemaining := l.length

		for curChunk != nil {
			elementsInChunk := l.chunkSize
			if elementsRemaining < l.chunkSize {
				elementsInChunk = elementsRemaining
			}

			start := unsafe.Pointer(uintptr(unsafe.Pointer(curChunk)) + unsafe.Sizeof(chunk{}))
			end := unsafe.Add(start, size*uintptr(elementsInChunk))
			for upto := start; upto != end; upto = unsafe.Add(upto, size) {
				if !yield((*T)(upto)) {
					return
				}
			}
			elementsRemaining -= elementsInChunk
			if elementsRemaining == 0 {
				break
			}
			curChunk = curChunk.nextChunk.Get()
		}
	}
}
