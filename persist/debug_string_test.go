package persist

import (
	"regexp"
	"testing"

	"github.com/google/go-cmp/cmp"
)

type Root struct {
	IntVal       int
	StrVal       string
	SliceVal     []int
	PtrVal       *Root
	StructVal    []Root
	StructPtrVal []*Root
}

const wantDebugString = `(0x??){
  IntVal: 99,
  StrVal: (0x??)"Test Persistence",
  SliceVal: [0x??:4:4][
    0: 10,
    1: 20,
    2: 30,
    3: 40,
  ],
  PtrVal: (0x??){
    IntVal: 101,
    StrVal: (0x??)"Child String",
  },
  StructPtrVal: [0x??:5:5][
    0: (0x??){
      IntVal: 201,
    },
    1: (0x??){
      IntVal: 202,
    },
    2: (0x??),
    3: (0x??),
    4: nil,
  ],
}`

func stripPointers(s string) string {
	return regexp.MustCompile("0x[0-9a-f]+").ReplaceAllString(s, "0x??")
}

func exampleRoot() *Root {
	root := &Root{
		IntVal: 99,
		PtrVal: &Root{
			IntVal: 101,
			StrVal: "Child String",
		},
		StrVal:   "Test Persistence",
		SliceVal: []int{10, 20, 30, 40},
	}

	root.StructPtrVal = []*Root{
		&Root{IntVal: 201},
		&Root{IntVal: 202},
		root.PtrVal,
		root,
		nil,
	}
	return root
}
func TestDebugString(t *testing.T) {
	got := stripPointers(DebugString(exampleRoot()))
	if diff := cmp.Diff(wantDebugString, string(got)); diff != "" {
		t.Errorf("Before writing: -want +got:\n%s", diff)
	}
}
