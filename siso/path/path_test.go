// Copyright 2024 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package path

import (
	"fmt"
	"sync"
	"testing"
)

func TestNew(t *testing.T) {
	tests := []struct {
		in   string
		want Path
	}{
		{"", ""},
		{".", "."},
		{"foo", "foo"},
		{"foo/bar", "foo/bar"},
		{"foo/bar/", "foo/bar"},
		{"foo//bar", "foo/bar"},
		{"foo/./bar", "foo/bar"},
		{"foo/bar/../baz", "foo/baz"},
		{"/absolute/path", "/absolute/path"},
		{"/absolute/path/", "/absolute/path"},
		{"a/b/../c/./d", "a/c/d"},
		{"../parent", "../parent"},
		{"./relative", "relative"},
	}
	for _, tt := range tests {
		got := New(tt.in)
		if got != tt.want {
			t.Errorf("New(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestNewIdempotent(t *testing.T) {
	paths := []string{
		"foo/bar",
		"out/Debug/obj/base/foo.o",
		"/usr/bin/clang",
		".",
		"",
	}
	for _, s := range paths {
		p := New(s)
		p2 := New(string(p))
		if p != p2 {
			t.Errorf("New(New(%q)) = %q, want %q", s, p2, p)
		}
	}
}

func TestJoin(t *testing.T) {
	tests := []struct {
		base Path
		elem string
		want Path
	}{
		{"", "foo", "foo"},
		{"foo", "", "foo"},
		{"", "", ""},
		{"foo", "bar", "foo/bar"},
		{"foo/bar", "baz", "foo/bar/baz"},
		{"foo", "bar/baz", "foo/bar/baz"},
		{"foo", "../bar", "bar"},
		{"foo/bar", "../baz", "foo/baz"},
	}
	for _, tt := range tests {
		got := tt.base.Join(tt.elem)
		if got != tt.want {
			t.Errorf("%q.Join(%q) = %q, want %q", tt.base, tt.elem, got, tt.want)
		}
	}
}

func TestJoinPath(t *testing.T) {
	tests := []struct {
		base Path
		elem Path
		want Path
	}{
		{"", "foo", "foo"},
		{"foo", "", "foo"},
		{"", "", ""},
		{"foo", "bar", "foo/bar"},
		{"foo/bar", "baz/qux", "foo/bar/baz/qux"},
		{"foo", "../bar", "bar"},
		{"foo/bar", "../baz", "foo/baz"},
	}
	for _, tt := range tests {
		got := tt.base.JoinPath(tt.elem)
		if got != tt.want {
			t.Errorf("%q.JoinPath(%q) = %q, want %q", tt.base, tt.elem, got, tt.want)
		}
	}
}

func TestDir(t *testing.T) {
	tests := []struct {
		in   Path
		want Path
	}{
		{"foo/bar", "foo"},
		{"foo/bar/baz", "foo/bar"},
		{"foo", "."},
		{".", "."},
		{"", "."},
		{"/foo/bar", "/foo"},
		{"/foo", "/"},
	}
	for _, tt := range tests {
		got := tt.in.Dir()
		if got != tt.want {
			t.Errorf("%q.Dir() = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestBase(t *testing.T) {
	tests := []struct {
		in   Path
		want Path
	}{
		{"foo/bar", "bar"},
		{"foo/bar/baz.o", "baz.o"},
		{"foo", "foo"},
		{".", "."},
		{"", "."},
		{"/", "/"},
	}
	for _, tt := range tests {
		got := tt.in.Base()
		if got != tt.want {
			t.Errorf("%q.Base() = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestExt(t *testing.T) {
	tests := []struct {
		in   Path
		want string
	}{
		{"foo.go", ".go"},
		{"foo/bar.tar.gz", ".gz"},
		{"foo/bar", ""},
		{"", ""},
	}
	for _, tt := range tests {
		got := tt.in.Ext()
		if got != tt.want {
			t.Errorf("%q.Ext() = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestHasPrefix(t *testing.T) {
	tests := []struct {
		path   Path
		prefix Path
		want   bool
	}{
		{"foo/bar", "foo", true},
		{"foo/bar/baz", "foo/bar", true},
		{"foo", "foo", true},
		{"foobar", "foo", false},
		{"foo/bar", "foo/bar", true},
		{"foo/bar", "foo/bar/baz", false},
		{"foo/bar", "", true},
		{"", "", true},
		{"", "foo", false},
		{"foo/bar", "foo/b", false},
		{"out/Debug/obj/foo.o", "out/Debug", true},
		{"out/Debug/obj/foo.o", "out/Debu", false},
	}
	for _, tt := range tests {
		got := tt.path.HasPrefix(tt.prefix)
		if got != tt.want {
			t.Errorf("%q.HasPrefix(%q) = %v, want %v", tt.path, tt.prefix, got, tt.want)
		}
	}
}

func TestTrimPrefix(t *testing.T) {
	tests := []struct {
		path   Path
		prefix Path
		want   Path
	}{
		{"foo/bar/baz", "foo", "bar/baz"},
		{"foo/bar/baz", "foo/bar", "baz"},
		{"foo", "foo", ""},
		{"foobar", "foo", "foobar"},
		{"foo/bar", "", "foo/bar"},
		{"", "", ""},
		{"out/Debug/obj/foo.o", "out/Debug", "obj/foo.o"},
	}
	for _, tt := range tests {
		got := tt.path.TrimPrefix(tt.prefix)
		if got != tt.want {
			t.Errorf("%q.TrimPrefix(%q) = %q, want %q", tt.path, tt.prefix, got, tt.want)
		}
	}
}

func TestRel(t *testing.T) {
	tests := []struct {
		path Path
		base Path
		want Path
	}{
		{"foo/bar/baz", "foo", "bar/baz"},
		{"foo/bar", "foo/bar", "."},
		{"foo/bar/baz", "foo/qux", "../bar/baz"},
	}
	for _, tt := range tests {
		got, err := tt.path.Rel(tt.base)
		if err != nil {
			t.Errorf("%q.Rel(%q) error: %v", tt.path, tt.base, err)
			continue
		}
		if got != tt.want {
			t.Errorf("%q.Rel(%q) = %q, want %q", tt.path, tt.base, got, tt.want)
		}
	}
}

func TestIsAbs(t *testing.T) {
	tests := []struct {
		in   Path
		want bool
	}{
		{"/foo/bar", true},
		{"foo/bar", false},
		{"", false},
		{".", false},
		{"/", true},
	}
	for _, tt := range tests {
		got := tt.in.IsAbs()
		if got != tt.want {
			t.Errorf("%q.IsAbs() = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestIsEmpty(t *testing.T) {
	if !Path("").IsEmpty() {
		t.Error("empty path should be empty")
	}
	if Path("foo").IsEmpty() {
		t.Error("non-empty path should not be empty")
	}
}

func TestString(t *testing.T) {
	p := New("foo/bar")
	if p.String() != "foo/bar" {
		t.Errorf("String() = %q, want %q", p.String(), "foo/bar")
	}
}

func TestJoinRoot(t *testing.T) {
	tests := []struct {
		root string
		rel  Path
		want Path
	}{
		{"/home/user/chromium/src", "out/Debug/obj/foo.o", "/home/user/chromium/src/out/Debug/obj/foo.o"},
		{"/home/user/chromium/src/", "out/Debug/obj/foo.o", "/home/user/chromium/src/out/Debug/obj/foo.o"},
		{"", "foo/bar", "foo/bar"},
		{"/root", "", "/root"},
		// Absolute rel is returned as-is.
		{"/root", "/absolute/path", "/absolute/path"},
		// Dirty rel (e.g. double slash from a generator script with a
		// trailing-slash bug in its template) must be cleaned so hashfs
		// lookups match the normalized directory tree.
		{"/root", "services/metrics/public/cpp//ukm_decode.h", "/root/services/metrics/public/cpp/ukm_decode.h"},
		{"/root", "v8//third_party/foo.h", "/root/v8/third_party/foo.h"},
		{"/root", "./foo.h", "/root/foo.h"},
		{"/root/a/b", "../c", "/root/a/c"},
	}
	for _, tt := range tests {
		got := JoinRoot(tt.root, tt.rel)
		if got != tt.want {
			t.Errorf("JoinRoot(%q, %q) = %q, want %q", tt.root, tt.rel, got, tt.want)
		}
	}
}

func TestNewPaths(t *testing.T) {
	got := NewPaths([]string{"foo/./bar", "a//b", "c"})
	want := []Path{"foo/bar", "a/b", "c"}
	for i, w := range want {
		if got[i] != w {
			t.Errorf("NewPaths()[%d] = %q, want %q", i, got[i], w)
		}
	}
}

func TestPathsFromClean(t *testing.T) {
	// Inputs are taken verbatim, no normalization.
	got := PathsFromClean([]string{"foo/bar", "a/b/c"})
	want := []Path{"foo/bar", "a/b/c"}
	for i, w := range want {
		if got[i] != w {
			t.Errorf("PathsFromClean()[%d] = %q, want %q", i, got[i], w)
		}
	}
}

func TestMapKey(t *testing.T) {
	// Verify Path works as a map key.
	m := map[Path]int{
		New("foo/bar"): 1,
		New("baz"):     2,
	}
	if m[Path("foo/bar")] != 1 {
		t.Error("map lookup failed for foo/bar")
	}
	if m[Path("baz")] != 2 {
		t.Error("map lookup failed for baz")
	}
}

func TestComparable(t *testing.T) {
	a := New("aaa/bbb")
	b := New("aaa/ccc")
	if a >= b {
		t.Errorf("expected %q < %q", a, b)
	}
}

func BenchmarkNew_Clean(b *testing.B) {
	// Already clean path, should be fast.
	s := "out/Debug/obj/base/allocator/allocator.o"
	b.ReportAllocs()
	for b.Loop() {
		_ = New(s)
	}
}

func BenchmarkNew_NeedsClean(b *testing.B) {
	s := "out/Debug/./obj/../obj/base/allocator/allocator.o"
	b.ReportAllocs()
	for b.Loop() {
		_ = New(s)
	}
}

func BenchmarkJoinPath(b *testing.B) {
	base := Path("out/Debug/obj")
	elem := Path("base/allocator/allocator.o")
	b.ReportAllocs()
	for b.Loop() {
		_ = base.JoinPath(elem)
	}
}

func BenchmarkJoinRoot(b *testing.B) {
	root := "/home/user/chromium/src"
	rel := Path("out/Debug/obj/base/allocator/allocator.o")
	b.ReportAllocs()
	for b.Loop() {
		_ = JoinRoot(root, rel)
	}
}

func TestJoinRootCacheConcurrent(t *testing.T) {
	const root = "/home/user/chromium/src"
	rels := make([]Path, 2048)
	for i := range rels {
		rels[i] = Path(fmt.Sprintf("out/Default/obj/pkg%d/file%d.o", i/32, i))
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 4 {
				for _, rel := range rels {
					p := JoinRoot(root, rel)
					want := Path(root + "/" + string(rel))
					if p != want {
						t.Errorf("JoinRoot(%q, %q) = %q, want %q", root, rel, p, want)
						return
					}
				}
			}
		})
	}
	wg.Wait()
}

// TestJoinRootCacheRaceOnMiss exercises the double-checked locking
// branch when many goroutines miss simultaneously on the same fresh
// key. Run with -race to catch coherency issues; the value-equality
// assertion catches the loser-of-race returning a stale or zero Path.
func TestJoinRootCacheRaceOnMiss(t *testing.T) {
	const root = "/home/user/chromium/src/race"
	const goroutines = 64
	for trial := range 16 {
		// Fresh key per trial so the lookup misses in the cache.
		rel := Path(fmt.Sprintf("out/Default/obj/race-trial-%d/file.o", trial))
		want := Path(root + "/" + string(rel))
		results := make([]Path, goroutines)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for idx := range goroutines {
			wg.Go(func() {
				<-start
				results[idx] = JoinRoot(root, rel)
			})
		}
		close(start)
		wg.Wait()
		for i, got := range results {
			if got != want {
				t.Errorf("trial %d goroutine %d: got %q, want %q", trial, i, got, want)
			}
		}
	}
}

func BenchmarkHasPrefix(b *testing.B) {
	p := Path("out/Debug/obj/base/allocator/allocator.o")
	prefix := Path("out/Debug")
	b.ReportAllocs()
	for b.Loop() {
		_ = p.HasPrefix(prefix)
	}
}
