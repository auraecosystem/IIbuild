package persist

import (
	"slices"
	"testing"
)

// We can't test add and iter independently, since writes can't be observed
// without reads, and reads can't do anything useful without data written.
func TestListAddAndIter(t *testing.T) {
	a, err := NewAllocator()
	if err != nil {
		t.Fatalf("Failed to create allocator: %v", err)
	}
	defer a.Close()

	const chunkSize = 3
	l := NewList[int](a, chunkSize)

	values := []int{10, 20, 30, 40, 50, 60, 70, 80, 90, 100}
	for n, value := range values {
		var got []int
		for v := range l.All() {
			got = append(got, *v)
		}
		want := values[:n]
		if !slices.Equal(want, got) {
			t.Fatalf("After appending %d elements\nGot  %+v\nWant %+v", n, got, want)
		}
		l.Append(a, value)
	}
}
