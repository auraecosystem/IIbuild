package persist

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func (r *Root) Serialize(a *Allocator) {
	SerializeString(a, &r.StrVal)
	SerializeSlice(a, &r.SliceVal, NoSerialize)
	SerializePointer(a, &r.PtrVal, Serialize)
	SerializeSlice(a, &r.StructVal, Serialize)
	SerializeSlice(a, &r.StructPtrVal, Combine(SerializePointer[Root], Serialize))
}

const wantDebugStringWithOffsets = `(Off[0x90]){
  IntVal: 99,
  StrVal: (Off[0xf8])"Test Persistence",
  SliceVal: [Off[0x108]:4:4][
    0: 10,
    1: 20,
    2: 30,
    3: 40,
  ],
  PtrVal: (Off[0x128]){
    IntVal: 101,
    StrVal: (Off[0x190])"Child String",
  },
  StructPtrVal: [Off[0x19c]:5:5][
    0: (Off[0x1c4]){
      IntVal: 201,
    },
    1: (Off[0x28]){
      IntVal: 202,
    },
    2: (Off[0x128]),
    3: (Off[0x90]),
    4: nil,
  ],
}`

func TestReadStruct(t *testing.T) {
	tempDir := t.TempDir()
	testFile := filepath.Join(tempDir, "test_alloc.gmd")

	a, err := NewAllocator()
	if err != nil {
		t.Fatalf("NewAllocator failed: %v", err)
	}

	root := exampleRoot()
	// Mix and match things preallocated with not.
	child2 := New[Root](a)
	child2.IntVal = 202
	root.StructPtrVal[1] = child2

	if _, _, err := ReadStruct[Root](testFile); err != os.ErrNotExist {
		t.Errorf("Reading empty file: want os.ErrNotExist; got %v", err)
	}

	if err := Persist(a, testFile, root); err != nil {
		t.Fatalf("Allocator Persist failed: %v", err)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("Allocator Close failed: %v", err)
	}

	a, root, err = ReadStruct[Root](testFile)
	if err != nil {
		t.Fatalf("Failed to read struct: %v", err)
	}

	got := a.DebugString(root)
	if diff := cmp.Diff(wantDebugStringWithOffsets, string(got)); diff != "" {
		t.Fatalf("After reading with offsets: -want +got:\n%s", diff)
	}

	got = stripPointers(DebugString(root))
	if diff := cmp.Diff(wantDebugString, string(got)); diff != "" {
		t.Fatalf("After reading: -want +got:\n%s", diff)
	}
}

type Foo struct {
	a int
}

func (*Foo) Serialize(*Allocator) {}

type Bar struct {
	a int
}

func (b *Bar) Serialize(*Allocator) {}

func TestWrongSchema(t *testing.T) {
	tempDir := t.TempDir()
	testFile := filepath.Join(tempDir, "test_wrong_schema.gmd")

	a, err := NewAllocator()
	if err != nil {
		t.Fatalf("NewAllocator failed: %v", err)
	}

	if err := Persist(a, testFile, &Foo{a: 1}); err != nil {
		t.Fatalf("WrongSchema Persist failed: %v", err)
	}
	if err := a.Close(); err != nil {
		t.Errorf("WrongSchema Close failed: %v", err)
	}

	_, _, err = ReadStruct[Bar](testFile)
	// If we try and read a file with a different schema, we should treat it as
	// if the file never existed.
	if err != os.ErrNotExist {
		t.Errorf("ReadStruct[Bar](testFile) = %v, want os.ErrNotExist", err)
	}
}
