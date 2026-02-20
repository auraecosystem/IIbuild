// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package fs

// OutputPath is a path relative to the output directory. It can represent a file or a directory.
type OutputPath struct {
	absPath string // Absolute path
	value   string // Path relative to build directory
}

// MakeOutputPath creates an OutputPath given its absolute path and its path relative to the build directory.
func MakeOutputPath(absPath, value string) OutputPath {
	return OutputPath{absPath: absPath, value: value}
}

// Value returns the path string relative to the build directory.
func (p OutputPath) Value() string {
	return p.value
}

// AbsPath returns the absolute path of the output file or directory.
func (p OutputPath) AbsPath() string {
	return p.absPath
}

// AsSourceFile returns the underlying SourceFile containing the absolute path.
func (p OutputPath) AsSourceFile() (SourceFile, error) {
	return MakeSourceFile(p.absPath)
}

// AsSourceDir returns the underlying SourceDir containing the absolute path.
func (p OutputPath) AsSourceDir() (SourceDir, error) {
	return MakeSourceDir(p.absPath)
}
