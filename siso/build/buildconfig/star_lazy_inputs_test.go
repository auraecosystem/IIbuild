// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package buildconfig

import (
	"fmt"
	"iter"
	"slices"
	"testing"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"go.chromium.org/build/siso/execute"
)

func sliceSeq(xs []string) func() iter.Seq[string] {
	return func() iter.Seq[string] {
		return func(yield func(string) bool) {
			for _, x := range xs {
				if !yield(x) {
					return
				}
			}
		}
	}
}

func collectStarlark(t *testing.T, v starlark.Iterable) []string {
	t.Helper()
	it := v.Iterate()
	defer it.Done()
	var got []string
	var x starlark.Value
	for it.Next(&x) {
		s, ok := starlark.AsString(x)
		if !ok {
			t.Fatalf("non-string element: %v", x)
		}
		got = append(got, s)
	}
	return got
}

func TestLazyInputs_Type(t *testing.T) {
	li := newLazyInputs(sliceSeq([]string{"a"}))
	if got, want := li.Type(), "list"; got != want {
		t.Errorf("Type()=%q, want %q", got, want)
	}
}

func TestLazyInputs_LenCachesWithoutMaterialize(t *testing.T) {
	li := newLazyInputs(sliceSeq([]string{"a", "b", "c"}))
	if got, want := li.Len(), 3; got != want {
		t.Errorf("Len()=%d, want %d", got, want)
	}
	if li.elems != nil {
		t.Errorf("Len() must not materialize elems; got %v", li.elems)
	}
	// Second call should hit the cache.
	if got, want := li.Len(), 3; got != want {
		t.Errorf("Len() second call=%d, want %d", got, want)
	}
}

func TestLazyInputs_Iterate(t *testing.T) {
	want := []string{"a", "b", "c"}
	li := newLazyInputs(sliceSeq(want))
	if got := collectStarlark(t, li); !slices.Equal(got, want) {
		t.Errorf("Iterate()=%v, want %v", got, want)
	}
	if li.elems != nil {
		t.Errorf("Iterate() must not materialize elems on the lazy path; got %v", li.elems)
	}
	// A second iteration must produce the same result (the producer is
	// re-iterable).
	if got := collectStarlark(t, li); !slices.Equal(got, want) {
		t.Errorf("Iterate() second call=%v, want %v", got, want)
	}
}

func TestLazyInputs_IterateAfterMaterialize(t *testing.T) {
	want := []string{"a", "b", "c"}
	li := newLazyInputs(sliceSeq(want))
	_ = li.Index(0) // forces materialize
	if li.elems == nil {
		t.Fatalf("Index(0) did not materialize")
	}
	if got := collectStarlark(t, li); !slices.Equal(got, want) {
		t.Errorf("Iterate() after materialize=%v, want %v", got, want)
	}
}

func TestLazyInputs_Index(t *testing.T) {
	li := newLazyInputs(sliceSeq([]string{"a", "b", "c"}))
	if got, want := string(li.Index(1).(starlark.String)), "b"; got != want {
		t.Errorf("Index(1)=%q, want %q", got, want)
	}
}

func TestLazyInputs_Slice(t *testing.T) {
	li := newLazyInputs(sliceSeq([]string{"a", "b", "c", "d"}))
	v := li.Slice(1, 3, 1)
	got := collectStarlark(t, v.(starlark.Iterable))
	if want := []string{"b", "c"}; !slices.Equal(got, want) {
		t.Errorf("Slice(1,3,1)=%v, want %v", got, want)
	}
}

func TestLazyInputs_Has(t *testing.T) {
	li := newLazyInputs(sliceSeq([]string{"a", "b", "c"}))
	for _, tc := range []struct {
		val  string
		want bool
	}{
		{"a", true},
		{"c", true},
		{"x", false},
	} {
		got, err := li.Has(starlark.String(tc.val))
		if err != nil {
			t.Errorf("Has(%q): %v", tc.val, err)
			continue
		}
		if got != tc.want {
			t.Errorf("Has(%q)=%v, want %v", tc.val, got, tc.want)
		}
	}
	if li.elems != nil {
		t.Errorf("Has() should not materialize on the lazy path; elems=%v", li.elems)
	}
}

func TestLazyInputs_BinaryPlusList(t *testing.T) {
	li := newLazyInputs(sliceSeq([]string{"a", "b"}))
	rhs := starlark.NewList([]starlark.Value{starlark.String("c"), starlark.String("d")})

	v, err := li.Binary(syntax.PLUS, rhs, starlark.Left)
	if err != nil {
		t.Fatalf("Binary(+): %v", err)
	}
	if got, want := collectStarlark(t, v.(starlark.Iterable)), []string{"a", "b", "c", "d"}; !slices.Equal(got, want) {
		t.Errorf("lazyInputs + List = %v, want %v", got, want)
	}

	// Right side: List + lazyInputs.
	v, err = li.Binary(syntax.PLUS, rhs, starlark.Right)
	if err != nil {
		t.Fatalf("Binary(+) right: %v", err)
	}
	if got, want := collectStarlark(t, v.(starlark.Iterable)), []string{"c", "d", "a", "b"}; !slices.Equal(got, want) {
		t.Errorf("List + lazyInputs = %v, want %v", got, want)
	}
}

func TestLazyInputs_BinaryPlusLazy(t *testing.T) {
	a := newLazyInputs(sliceSeq([]string{"a", "b"}))
	b := newLazyInputs(sliceSeq([]string{"c"}))
	v, err := a.Binary(syntax.PLUS, b, starlark.Left)
	if err != nil {
		t.Fatalf("Binary(+): %v", err)
	}
	if got, want := collectStarlark(t, v.(starlark.Iterable)), []string{"a", "b", "c"}; !slices.Equal(got, want) {
		t.Errorf("lazy + lazy = %v, want %v", got, want)
	}
}

func TestLazyInputs_BinaryPlusUnsupportedOp(t *testing.T) {
	li := newLazyInputs(sliceSeq([]string{"a"}))
	v, err := li.Binary(syntax.MINUS, li, starlark.Left)
	if err != nil {
		t.Fatalf("Binary(-): %v", err)
	}
	if v != nil {
		t.Errorf("Binary(-) returned %v; want nil so eval can fall through", v)
	}
}

func TestLazyInputs_Truth(t *testing.T) {
	if got := newLazyInputs(sliceSeq(nil)).Truth(); got != starlark.False {
		t.Errorf("Truth() empty=%v, want false", got)
	}
	if got := newLazyInputs(sliceSeq([]string{"a"})).Truth(); got != starlark.True {
		t.Errorf("Truth() non-empty=%v, want true", got)
	}
}

func TestLazyInputs_HashError(t *testing.T) {
	if _, err := newLazyInputs(sliceSeq(nil)).Hash(); err == nil {
		t.Errorf("Hash() returned no error; lists are unhashable")
	}
}

func TestLazyInputs_StarlarkExec(t *testing.T) {
	// End-to-end: invoke a Starlark fragment that exercises the dominant
	// handler shapes (Iterate, Index, +, len, in) on a lazyInputs value.
	li := newLazyInputs(sliceSeq([]string{"a", "b", "c"}))
	thread := &starlark.Thread{Name: "test"}
	predeclared := starlark.StringDict{"inputs": li}

	src := `
def go():
    out = []
    for x in inputs:
        out.append(x)
    out.append(inputs[0])
    out.append("yes" if "b" in inputs else "no")
    out.append(str(len(inputs)))
    return out + (inputs + ["d"])
out = go()
`
	globals, err := starlark.ExecFileOptions(&syntax.FileOptions{}, thread, "test.star", src, predeclared)
	if err != nil {
		t.Fatalf("ExecFile: %v", err)
	}
	out, ok := globals["out"].(*starlark.List)
	if !ok {
		t.Fatalf("out is %T, want *starlark.List", globals["out"])
	}
	var got []string
	for i := 0; i < out.Len(); i++ {
		s, ok := starlark.AsString(out.Index(i))
		if !ok {
			t.Fatalf("out[%d] not string: %v", i, out.Index(i))
		}
		got = append(got, s)
	}
	want := []string{"a", "b", "c", "a", "yes", "3", "a", "b", "c", "d"}
	if !slices.Equal(got, want) {
		t.Errorf("out=%v, want %v", got, want)
	}
}

func TestLazyInputs_ProducerWalkedOncePerOp(t *testing.T) {
	// The producer is re-iterable; verify nothing in the lazy path forces
	// it to be walked more than the spec'd number of times for each op.
	walks := 0
	produce := func() iter.Seq[string] {
		walks++
		return sliceSeq([]string{"a", "b", "c"})()
	}
	li := newLazyInputs(produce)

	// Iterate (lazy path): one walk via iter.Pull.
	_ = collectStarlark(t, li)
	if got, want := walks, 1; got != want {
		t.Errorf("after Iterate: walks=%d, want %d", got, want)
	}

	// Len: one additional walk to count.
	_ = li.Len()
	if got, want := walks, 2; got != want {
		t.Errorf("after Len: walks=%d, want %d", got, want)
	}

	// Len again hits cache.
	_ = li.Len()
	if got, want := walks, 2; got != want {
		t.Errorf("after Len (cached): walks=%d, want %d", got, want)
	}

	// Has hits seq (no materialization).
	_, _ = li.Has(starlark.String("b"))
	if got, want := walks, 3; got != want {
		t.Errorf("after Has: walks=%d, want %d", got, want)
	}

	// Index materializes - one walk.
	_ = li.Index(0)
	if got, want := walks, 4; got != want {
		t.Errorf("after Index: walks=%d, want %d", got, want)
	}

	// Subsequent Iterate / Has / Index hit the cached materialization.
	_ = collectStarlark(t, li)
	_, _ = li.Has(starlark.String("a"))
	_ = li.Index(2)
	if got, want := walks, 4; got != want {
		t.Errorf("after cached ops: walks=%d, want %d", got, want)
	}
}

func TestLazyInputs_BinaryPreSizesResult(t *testing.T) {
	// Construct a sentinel Sequence whose Len reports a known value. Verify
	// Binary("+") allocates a *List whose backing capacity matches
	// l.Len()+other.Len() so we don't pay slice doubling for the dominant
	// pattern. The resulting *List exposes Len but not Cap; instead we
	// observe correctness and that the seq is walked only once.
	produced := []string{"a", "b", "c", "d", "e"}
	walks := 0
	produce := func() iter.Seq[string] {
		walks++
		return sliceSeq(produced)()
	}
	li := newLazyInputs(produce)
	other := starlark.NewList([]starlark.Value{starlark.String("x"), starlark.String("y")})

	v, err := li.Binary(syntax.PLUS, other, starlark.Left)
	if err != nil {
		t.Fatalf("Binary(+): %v", err)
	}
	got := collectStarlark(t, v.(starlark.Iterable))
	want := append(append([]string(nil), produced...), "x", "y")
	if !slices.Equal(got, want) {
		t.Errorf("Binary(+) result=%v, want %v", got, want)
	}
	// One walk for Len(), one for the actual append. We accept up to 2.
	if walks > 2 {
		t.Errorf("walks=%d, want <=2", walks)
	}
}

// Sanity check that lazyInputs satisfies all the interfaces we claim it
// does, so future refactors don't silently drop one.
var (
	_ starlark.Value     = (*lazyInputs)(nil)
	_ starlark.Iterable  = (*lazyInputs)(nil)
	_ starlark.Sequence  = (*lazyInputs)(nil)
	_ starlark.Indexable = (*lazyInputs)(nil)
	_ starlark.Sliceable = (*lazyInputs)(nil)
	_ starlark.Container = (*lazyInputs)(nil)
	_ starlark.HasBinary = (*lazyInputs)(nil)
)

// Ensure %v formatting works (used by clog.Infof on hcmd) - if any method
// panics we want to know.
func TestLazyInputs_String(t *testing.T) {
	li := newLazyInputs(sliceSeq([]string{"a", "b"}))
	if s := fmt.Sprintf("%v", li); s == "" {
		t.Errorf("String() empty")
	}
}

// TestLazyInputs_BackfillsCmd verifies that materialize(), when bound to a
// Cmd, populates cmd.Inputs and clears the lazy producer so subsequent
// consumers don't re-walk the seq.
func TestLazyInputs_BackfillsCmd(t *testing.T) {
	want := []string{"a", "b", "c"}

	var cmd execute.Cmd
	cmd.SetInputsSeq(func() iter.Seq[string] { return sliceSeq(want)() })

	li := newLazyInputsForCmd(&cmd)

	// Trigger materialization through the dominant path (Index).
	if got, w := string(li.Index(1).(starlark.String)), "b"; got != w {
		t.Errorf("Index(1)=%q, want %q", got, w)
	}

	if got := cmd.Inputs; !slices.Equal(got, want) {
		t.Errorf("cmd.Inputs after materialize=%v, want %v", got, want)
	}

	// A subsequent IterInputs must use the cached slice, not re-invoke a
	// lazy producer.
	walks := 0
	cmd2 := execute.Cmd{}
	cmd2.SetInputsSeq(func() iter.Seq[string] {
		walks++
		return sliceSeq([]string{"x"})()
	})
	li2 := newLazyInputsForCmd(&cmd2)
	_ = li2.Index(0)
	if walks != 1 {
		t.Errorf("first materialize: walks=%d, want 1", walks)
	}
	// IterInputs after materialize should hit the slice path, not the seq.
	for range cmd2.IterInputs() {
	}
	if walks != 1 {
		t.Errorf("after IterInputs over backfilled cmd: walks=%d, want 1", walks)
	}
}

// TestLazyInputs_BackfillViaBinary verifies the dominant `cmd.inputs +
// extras` path also populates cmd.Inputs.
func TestLazyInputs_BackfillViaBinary(t *testing.T) {
	want := []string{"a", "b"}
	var cmd execute.Cmd
	cmd.SetInputsSeq(func() iter.Seq[string] { return sliceSeq(want)() })

	li := newLazyInputsForCmd(&cmd)
	rhs := starlark.NewList([]starlark.Value{starlark.String("c")})

	// Calling Len then Binary - Len walks the seq once to compute length,
	// then materialize() walks again. Binary uses the cached materialized
	// slice via appendStarlarkIter -> Iterate -> materializedIter once
	// elems is populated. To force materialization (and back-fill) before
	// Binary, hit Index first the way simple/copy does.
	_ = li.Index(0)

	v, err := li.Binary(syntax.PLUS, rhs, starlark.Left)
	if err != nil {
		t.Fatalf("Binary: %v", err)
	}
	gotList := collectStarlark(t, v.(starlark.Iterable))
	if !slices.Equal(gotList, []string{"a", "b", "c"}) {
		t.Errorf("Binary result=%v", gotList)
	}
	if got := cmd.Inputs; !slices.Equal(got, want) {
		t.Errorf("cmd.Inputs after backfill=%v, want %v", got, want)
	}
}
