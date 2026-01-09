package persist

import (
	"strings"
	"testing"
)

type Root struct {
	IntVal       int
	StrVal       string
	SliceVal     []int
	PtrVal       *Root
	MapVal       map[string]string // Should be okay as long as map is empty
	StructVal    []Root
	StructPtrVal []*Root
}

func Setup(t *testing.T) (*Allocator[Root], func()) {
	a, err := NewAllocator[Root](1)
	if err != nil {
		t.Fatalf("NewAllocator failed: %v", err)
	}
	return a, func() {
		if err := a.Close(""); err != nil {
			t.Fatalf("Failed to close allocator: %v", err)
		}
	}
}

func TestVerifyEmpty(t *testing.T) {
	a, cleanup := Setup(t)
	defer cleanup()

	if err := a.Verify(); err != nil {
		t.Errorf("VerifyObject failed on an empty structure: %v", err)
	}
}

func TestVerifyGood(t *testing.T) {
	a, cleanup := Setup(t)
	defer cleanup()
	root := a.Root()
	root.IntVal = 10
	root.StrVal = CopyString(a, "in allocator")
	root.SliceVal = CopySlice(a, []int{1, 2, 3})
	root.PtrVal = New[Root](a)
	root.PtrVal.IntVal = 20

	child1 := New[Root](a)
	child1.IntVal = 100
	root.StructPtrVal = MakeSlice[*Root](a, 2, 0)
	root.StructPtrVal = append(root.StructPtrVal, child1)
	root.StructPtrVal = append(root.StructPtrVal, New[Root](a))

	if err := a.Verify(); err != nil {
		t.Errorf("Verify failed on good structure: %v", err)
	}
}

func TestVerifyCycle(t *testing.T) {
	a, cleanup := Setup(t)
	defer cleanup()
	root := a.Root()
	c2 := New[Root](a)
	root.PtrVal = c2
	c2.PtrVal = root // Cycle
	if err := a.Verify(); err != nil {
		t.Errorf("Verify failed on cyclic structure: %v", err)
	}
}

func expectFailureContaining(t *testing.T, got error, want string) {
	if got == nil || !strings.Contains(got.Error(), want) {
		t.Errorf("Expected error containing %s, got %v", want, got)
	}
}

func TestVerifyBadPtr(t *testing.T) {
	a, cleanup := Setup(t)
	defer cleanup()
	root := a.Root()
	root.PtrVal = &Root{}
	expectFailureContaining(t, a.Verify(), "root.PtrVal")
}

func TestVerifyBadSlice(t *testing.T) {
	a, cleanup := Setup(t)
	defer cleanup()
	root := a.Root()
	root.SliceVal = []int{1, 2, 3}
	expectFailureContaining(t, a.Verify(), "root.SliceVal")
}

func TestVerifyBadString(t *testing.T) {
	a, cleanup := Setup(t)
	defer cleanup()
	root := a.Root()
	root.StrVal = "on heap"
	expectFailureContaining(t, a.Verify(), "root.StrVal")
}

func TestVerifyDisallowedType(t *testing.T) {
	a, cleanup := Setup(t)
	defer cleanup()
	root := a.Root()
	root.MapVal = make(map[string]string)
	expectFailureContaining(t, a.Verify(), "root.MapVal")
}
func TestVerifySliceOfBadPtr(t *testing.T) {
	a, cleanup := Setup(t)
	defer cleanup()
	root := a.Root()

	root.StructPtrVal = MakeSlice[*Root](a, 2, 2)
	root.StructPtrVal[0] = New[Root](a)
	root.StructPtrVal[1] = &Root{}
	expectFailureContaining(t, a.Verify(), "root.StructPtrVal[1]")
}
