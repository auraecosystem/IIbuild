package persist

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"
)

const wantJson = `{
  "IntVal": 99,
  "StrVal": "Test Persistence",
  "SliceVal": [
    10,
    20,
    30,
    40
  ],
  "PtrVal": {
    "IntVal": 101,
    "StrVal": "Child String",
    "SliceVal": null,
    "PtrVal": null,
    "MapVal": null,
    "StructVal": null,
    "StructPtrVal": null
  },
  "MapVal": null,
  "StructVal": null,
  "StructPtrVal": [
    {
      "IntVal": 201,
      "StrVal": "",
      "SliceVal": null,
      "PtrVal": null,
      "MapVal": null,
      "StructVal": null,
      "StructPtrVal": null
    },
    {
      "IntVal": 202,
      "StrVal": "",
      "SliceVal": null,
      "PtrVal": null,
      "MapVal": null,
      "StructVal": null,
      "StructPtrVal": null
    }
  ]
}`

func TestReadStruct(t *testing.T) {
	const schemaVersion = 1
	tempDir := t.TempDir()
	testFile := filepath.Join(tempDir, "test_alloc.gmd")

	a, err := NewAllocator[Root](schemaVersion)
	if err != nil {
		t.Fatalf("NewAllocator failed: %v", err)
	}

	root := a.Root()
	root.IntVal = 99
	root.StrVal = CopyString(a, "Test Persistence")
	sliceData := []int{10, 20, 30, 40}
	root.SliceVal = CopySlice(a, sliceData)
	root.PtrVal = New[Root](a)
	root.PtrVal.IntVal = 101
	root.PtrVal.StrVal = CopyString(a, "Child String")

	child1 := New[Root](a)
	child1.IntVal = 201
	child2 := New[Root](a)
	child2.IntVal = 202
	root.StructPtrVal = MakeSlice[*Root](a, 2, 2)
	root.StructPtrVal[0] = child1
	root.StructPtrVal[1] = child2

	if err := a.Verify(); err != nil {
		t.Fatalf("Verify failed: %v", err)
	}

	got, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		t.Fatalf("JSON Marshal failed before close: %v", err)
	}
	if diff := cmp.Diff(wantJson, string(got)); diff != "" {
		t.Fatalf("Before writing: -want +got:\n%s", diff)
	}

	if s, err := ReadStruct[Root](testFile, schemaVersion); err != nil || s != nil {
		t.Errorf("Reading empty file: want (nil, nil); got (%p, %v)", s, err)
	}

	if err := a.Persist(testFile); err != nil {
		t.Fatalf("Allocator Persist failed: %v", err)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("Allocator Close failed: %v", err)
	}

	if s, err := ReadStruct[Root](testFile, schemaVersion+1); err != nil || s != nil {
		t.Errorf("Reading wrong schema version: want (nil, nil); got (%p, %v)", s, err)
	}

	// Phase 2: Read and Verify
	newRoot, err := ReadStruct[Root](testFile, schemaVersion)
	if err != nil {
		t.Errorf("Failed to read struct: %v", err)
	}
	if newRoot == nil {
		t.Fatalf("ReadStruct value: want non-nil, got nil")
	}

	got, err = json.MarshalIndent(newRoot, "", "  ")
	if err != nil {
		t.Fatalf("JSON Marshal failed after load: %v", err)
	}

	if diff := cmp.Diff(wantJson, string(got)); diff != "" {
		t.Fatalf("After reading: -want +got:\n%s", diff)
	}
}
