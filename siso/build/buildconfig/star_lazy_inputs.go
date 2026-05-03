// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package buildconfig

import (
	"fmt"
	"iter"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"go.chromium.org/build/siso/execute"
)

// lazyInputs is a starlark.Sequence backed by a re-iterable iter.Seq[string]
// producer. It defers the conversion of declared inputs to starlark.Values
// until an operation forces it (Index, Slice, Has) and avoids materialization
// entirely for the dominant Chromium handler patterns:
//
//   - `for f in cmd.inputs:`     - Iterate uses iter.Pull, no slice ever built.
//   - `cmd.inputs + extras`      - Binary("+") walks the seq once into a
//     right-sized *List, skipping the intermediate Go []string and the
//     intermediate Go []starlark.Value of just cmd.inputs.
//   - `cmd.inputs[0]`            - Index materializes (cached).
//   - `len(cmd.inputs)`          - Len walks the seq once and caches.
//
// To Starlark code the value identifies as a "list" so existing handlers
// don't need to change. It does not implement HasSetIndex / Append / Clear -
// the value is treated as immutable (and is frozen along with the cmd struct
// before the handler runs).
type lazyInputs struct {
	produce func() iter.Seq[string]

	// cmd, if non-nil, is back-filled via SetInputs the first time
	// materialize() runs. This collapses the lazy producer into a flat
	// slice on cmd so downstream consumers (post-Handle label scan,
	// depsExpandInputs, etc.) don't re-walk the underlying seq.
	cmd *execute.Cmd

	// Cached materialization. elems is non-nil after the first call to
	// materialize(); length is set once known (-1 = unknown).
	elems  []starlark.Value
	length int
	frozen bool
}

func newLazyInputs(produce func() iter.Seq[string]) *lazyInputs {
	return &lazyInputs{produce: produce, length: -1}
}

func newLazyInputsForCmd(cmd *execute.Cmd) *lazyInputs {
	return &lazyInputs{produce: cmd.IterInputs, cmd: cmd, length: -1}
}

// materialize collects the seq into l.elems exactly once and returns it.
// As a side effect it back-fills cmd.Inputs via SetInputs so subsequent
// consumers of cmd don't re-walk the seq.
func (l *lazyInputs) materialize() []starlark.Value {
	if l.elems != nil {
		return l.elems
	}
	var strs []string
	if l.length >= 0 {
		strs = make([]string, 0, l.length)
	}
	for s := range l.produce() {
		strs = append(strs, s)
	}
	elems := make([]starlark.Value, len(strs))
	for i, s := range strs {
		elems[i] = starlark.String(s)
	}
	l.elems = elems
	l.length = len(strs)
	if l.cmd != nil {
		l.cmd.SetInputs(strs)
	}
	return l.elems
}

// starlark.Value

func (l *lazyInputs) Type() string { return "list" }

func (l *lazyInputs) String() string {
	return starlark.NewList(l.materialize()).String()
}

func (l *lazyInputs) Truth() starlark.Bool { return starlark.Bool(l.Len() > 0) }

func (l *lazyInputs) Freeze() { l.frozen = true }

func (l *lazyInputs) Hash() (uint32, error) {
	return 0, fmt.Errorf("unhashable type: list")
}

// starlark.Sequence / starlark.Iterable

func (l *lazyInputs) Len() int {
	if l.length >= 0 {
		return l.length
	}
	n := 0
	for range l.produce() {
		n++
	}
	l.length = n
	return n
}

func (l *lazyInputs) Iterate() starlark.Iterator {
	if l.elems != nil {
		return &materializedIter{elems: l.elems}
	}
	next, stop := iter.Pull(l.produce())
	return &lazyInputsIter{next: next, stop: stop}
}

// lazyInputsIter pulls strings from the seq and wraps them as starlark.String
// on demand. starlark.Iterator.Done() must be called for stop() to release
// the underlying coroutine.
type lazyInputsIter struct {
	next func() (string, bool)
	stop func()
}

func (it *lazyInputsIter) Next(p *starlark.Value) bool {
	s, ok := it.next()
	if !ok {
		return false
	}
	*p = starlark.String(s)
	return true
}

func (it *lazyInputsIter) Done() { it.stop() }

// materializedIter iterates the cached []starlark.Value without coroutine
// overhead.
type materializedIter struct {
	elems []starlark.Value
	i     int
}

func (it *materializedIter) Next(p *starlark.Value) bool {
	if it.i >= len(it.elems) {
		return false
	}
	*p = it.elems[it.i]
	it.i++
	return true
}

func (it *materializedIter) Done() {}

// starlark.Indexable / starlark.Sliceable

func (l *lazyInputs) Index(i int) starlark.Value {
	return l.materialize()[i]
}

func (l *lazyInputs) Slice(start, end, step int) starlark.Value {
	elems := l.materialize()
	if step == 1 {
		return starlark.NewList(append([]starlark.Value(nil), elems[start:end]...))
	}
	var r []starlark.Value
	if step > 0 {
		for i := start; i < end; i += step {
			r = append(r, elems[i])
		}
	} else {
		for i := start; i > end; i += step {
			r = append(r, elems[i])
		}
	}
	return starlark.NewList(r)
}

// starlark.Container (`x in cmd.inputs`).

func (l *lazyInputs) Has(y starlark.Value) (bool, error) {
	s, ok := starlark.AsString(y)
	if !ok {
		// Non-string: fall back to element-wise compare on the cached
		// slice (forces materialization).
		for _, v := range l.materialize() {
			eq, err := starlark.Equal(v, y)
			if err != nil {
				return false, err
			}
			if eq {
				return true, nil
			}
		}
		return false, nil
	}
	if l.elems != nil {
		for _, v := range l.elems {
			if string(v.(starlark.String)) == s {
				return true, nil
			}
		}
		return false, nil
	}
	for in := range l.produce() {
		if in == s {
			return true, nil
		}
	}
	return false, nil
}

// starlark.HasBinary handles `cmd.inputs + xs` and `xs + cmd.inputs` where
// xs is any starlark.Sequence (typically a *List). The result is a *List
// pre-sized to len(lhs)+len(rhs) so the seq is walked exactly once and no
// intermediate per-side []starlark.Value is allocated.
func (l *lazyInputs) Binary(op syntax.Token, y starlark.Value, side starlark.Side) (starlark.Value, error) {
	if op != syntax.PLUS {
		return nil, nil
	}
	other, ok := y.(starlark.Sequence)
	if !ok {
		return nil, nil
	}
	out := make([]starlark.Value, 0, l.Len()+other.Len())
	switch side {
	case starlark.Left:
		out = appendStarlarkIter(out, l)
		out = appendStarlarkIter(out, other)
	case starlark.Right:
		out = appendStarlarkIter(out, other)
		out = appendStarlarkIter(out, l)
	}
	return starlark.NewList(out), nil
}

func appendStarlarkIter(out []starlark.Value, seq starlark.Iterable) []starlark.Value {
	it := seq.Iterate()
	defer it.Done()
	var v starlark.Value
	for it.Next(&v) {
		out = append(out, v)
	}
	return out
}
