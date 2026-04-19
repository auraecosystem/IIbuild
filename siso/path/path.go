// Copyright 2024 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package path provides a normalized, forward-slash-separated path type.
//
// Path values are immutable and guaranteed to be clean (no ".", "..",
// duplicate slashes, or trailing slashes). On Windows, backslashes are
// converted to forward slashes at construction time.
//
// This package intentionally shadows the standard library "path" package.
// Siso uses "path/filepath" for OS-native path operations; this package
// replaces the ad-hoc filepath.ToSlash + filepath.Join patterns used for
// build-relative paths throughout the codebase.
package path

import (
	"hash/maphash"
	stdpath "path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// JoinRoot is called millions of times per chrome build against a
// small set of distinct (root, rel) pairs (~1 per file touched). Each
// call would otherwise allocate a fresh joined string plus whatever
// stdpath.Clean decides to return, so caching wins both alloc_space
// (12+ GB / run on chrome cache-warm) and inuse_space (retained pool
// of repeated joined paths).
//
// Implementation: fixed-shard RWMutex-protected map instead of
// sync.Map. sync.Map's HashTrieMap.Load already dominates CPU from
// other callers in this codebase; adding another one compounded the
// problem, whereas a sharded plain map keeps the hot path at
// RLock -> map[k] -> RUnlock with no atomic contention on reads once
// the cache is warm.
//
// TODO: the cache has no eviction. For one-shot builds this is fine
// (~132 MB resident for ~950K unique pairs on chrome cache-warm), but
// long-running modes (daemon, watcher) will accumulate entries
// unboundedly. Add a size cap or LRU eviction if siso ever runs as a
// long-lived process.
const (
	joinCacheShards = 64
	joinCacheMask   = joinCacheShards - 1
)

type joinKey struct {
	root, rel string
}

type joinShard struct {
	mu sync.RWMutex
	m  map[joinKey]Path
}

var (
	joinShards   [joinCacheShards]joinShard
	joinHashSeed = maphash.MakeSeed()
)

func init() {
	for i := range joinShards {
		joinShards[i].m = make(map[joinKey]Path, 4096)
	}
}

func joinShardFor(rel string) *joinShard {
	return &joinShards[maphash.String(joinHashSeed, rel)&joinCacheMask]
}

// Path is a forward-slash-separated, cleaned path string.
//
// It is either relative (e.g. "out/Debug/obj/foo.o") or absolute with
// forward slashes (e.g. "/usr/bin/clang"). The zero value is the empty
// path "".
//
// Path is a defined type over string: it can be used as a map key,
// compared with == and <, and converted to/from string at zero cost.
//
// Windows note: a Windows-rooted absolute path such as "C:/foo" is
// stored verbatim (only the slash direction is normalized). IsAbs
// uses stdpath.IsAbs and only treats /-prefixed paths as absolute,
// so Windows-rooted paths return false. Callers that must treat
// Windows absolutes as absolute should check separately, e.g. with
// filepath.IsAbs on the OSPath form.
type Path string

// New normalizes s into a Path.
//
// On Windows, backslashes are converted to forward slashes.
// The result is equivalent to path.Clean(filepath.ToSlash(s)),
// but avoids allocations when s is already clean.
func New(s string) Path {
	if s == "" {
		return ""
	}
	// On non-Windows, backslashes are not path separators.
	// Skip the ToSlash conversion (the common case).
	if runtime.GOOS != "windows" {
		cleaned := stdpath.Clean(s)
		return Path(cleaned)
	}
	return Path(stdpath.Clean(filepath.ToSlash(s)))
}

// FromClean converts a string that is already normalized (forward-slash,
// cleaned) into a Path without re-cleaning. Use this instead of a bare
// Path(s) cast to make intentional unchecked conversions grep-able.
//
// The caller must ensure s is already a valid clean path. If unsure,
// use New(s) instead.
func FromClean(s string) Path {
	return Path(s)
}

// Join returns p/elem, cleaned.
func (p Path) Join(elem string) Path {
	if p == "" {
		return New(elem)
	}
	if elem == "" {
		return p
	}
	return New(string(p) + "/" + elem)
}

// JoinPath returns p/elem.
// More efficient than Join when elem is already a Path.
func (p Path) JoinPath(elem Path) Path {
	if p == "" {
		return elem
	}
	if elem == "" {
		return p
	}
	// Both sides are already clean and forward-slash-separated.
	// The only cases that need re-cleaning are when elem is "." or
	// ".." or starts with "../" and could collapse into p. A leading
	// dot in any other position (e.g. ".foo") is just a dotfile name.
	s := string(p) + "/" + string(elem)
	if elem == "." || elem == ".." || strings.HasPrefix(string(elem), "../") {
		return Path(stdpath.Clean(s))
	}
	return Path(s)
}

// Dir returns the directory component of the path (everything before the
// last slash). Returns "." if there is no slash.
//
// Unlike filepath.Dir, this operates on forward-slash paths only and
// does not consult the OS.
func (p Path) Dir() Path {
	return Path(stdpath.Dir(string(p)))
}

// Base returns the last element of the path.
// Returns "." if the path is empty.
func (p Path) Base() Path {
	return Path(stdpath.Base(string(p)))
}

// Ext returns the file extension: the suffix beginning at the last dot
// in the last element of the path.
func (p Path) Ext() string {
	return stdpath.Ext(string(p))
}

// HasPrefix reports whether p starts with prefix at a segment boundary.
//
//	HasPrefix("foo/bar", "foo")    = true
//	HasPrefix("foobar", "foo")    = false
//	HasPrefix("foo/bar", "foo/")  = true
//	HasPrefix("foo", "foo")       = true
//	HasPrefix("foo", "")          = true
func (p Path) HasPrefix(prefix Path) bool {
	if prefix == "" {
		return true
	}
	s := string(p)
	pre := string(prefix)
	if !strings.HasPrefix(s, pre) {
		return false
	}
	return len(s) == len(pre) || s[len(pre)] == '/'
}

// TrimPrefix removes prefix from p at a segment boundary, returning the
// remainder without a leading slash. Returns p unchanged if p does not
// start with prefix.
//
//	TrimPrefix("foo/bar/baz", "foo")     = "bar/baz"
//	TrimPrefix("foo/bar/baz", "foo/bar") = "baz"
//	TrimPrefix("foo", "foo")             = ""
//	TrimPrefix("foobar", "foo")          = "foobar"
func (p Path) TrimPrefix(prefix Path) Path {
	if prefix == "" || !p.HasPrefix(prefix) {
		return p
	}
	s := string(p)
	pre := string(prefix)
	if len(s) == len(pre) {
		return ""
	}
	// Skip the separator after the prefix.
	return Path(s[len(pre)+1:])
}

// Rel returns a relative path from base to p.
// Both must be relative, or both must be absolute.
func (p Path) Rel(base Path) (Path, error) {
	// Use filepath.Rel for correctness (handles ".." traversal),
	// then normalize back to forward slashes.
	rel, err := filepath.Rel(string(base), string(p))
	if err != nil {
		return "", err
	}
	return New(rel), nil
}

// String returns the underlying path string.
func (p Path) String() string {
	return string(p)
}

// IsAbs reports whether the path is absolute.
func (p Path) IsAbs() bool {
	return stdpath.IsAbs(string(p))
}

// IsEmpty reports whether the path is the zero value "".
func (p Path) IsEmpty() bool {
	return p == ""
}

// OSPath converts the path to an OS-native representation.
// On Unix this returns the path unchanged. On Windows it converts
// forward slashes to backslashes.
func (p Path) OSPath() string {
	if runtime.GOOS != "windows" {
		return string(p)
	}
	return filepath.FromSlash(string(p))
}

// JoinRoot joins an OS-native root directory with a slash-separated
// relative path. The result is a Path (forward-slash-separated) and
// cleaned (no duplicate slashes, no "." or ".." segments).
//
// This replaces the common pattern:
//
//	filepath.ToSlash(filepath.Join(root, fname))
//
// Note: rel may contain "//" or other un-cleaned segments when it
// comes from untrusted sources (e.g. include directives in generated
// source files that have a trailing-slash bug). Callers rely on
// JoinRoot to normalize these so downstream directory lookups match.
func JoinRoot(root string, rel Path) Path {
	if rel.IsAbs() {
		return rel
	}
	if root == "" {
		return New(string(rel))
	}
	if rel == "" {
		return New(root)
	}
	if rel == "." {
		return New(root)
	}
	k := joinKey{root, string(rel)}
	s := joinShardFor(k.rel)
	s.mu.RLock()
	if p, ok := s.m[k]; ok {
		s.mu.RUnlock()
		return p
	}
	s.mu.RUnlock()
	var p Path
	if runtime.GOOS != "windows" {
		r := root
		var str string
		if r[len(r)-1] == '/' {
			str = r + string(rel)
		} else {
			str = r + "/" + string(rel)
		}
		p = Path(stdpath.Clean(str))
	} else {
		p = New(filepath.Join(root, string(rel)))
	}
	s.mu.Lock()
	if existing, ok := s.m[k]; ok {
		s.mu.Unlock()
		return existing
	}
	s.m[k] = p
	s.mu.Unlock()
	return p
}

// Strings converts a slice of Paths to a slice of strings.
// The string values are shared, not copied.
func Strings(ps []Path) []string {
	ss := make([]string, len(ps))
	for i, p := range ps {
		ss[i] = string(p)
	}
	return ss
}

// NewPaths converts a slice of (possibly unnormalized) strings to a
// slice of Paths, normalizing each through New. Use this for input
// from outside the codebase (Starlark, scandeps results, user-typed
// include arguments).
func NewPaths(ss []string) []Path {
	ps := make([]Path, len(ss))
	for i, s := range ss {
		ps[i] = New(s)
	}
	return ps
}

// PathsFromClean converts a slice of already-normalized strings to a
// slice of Paths without re-cleaning. The caller asserts each element
// is forward-slash-separated and clean. If unsure, use NewPaths.
func PathsFromClean(ss []string) []Path {
	ps := make([]Path, len(ss))
	for i, s := range ss {
		ps[i] = Path(s)
	}
	return ps
}
