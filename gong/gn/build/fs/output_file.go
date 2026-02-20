// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package fs

// OutputFile is a path to a file in the output directory.
//
// Unlike SourceFile which holds an absolute repository root path, an OutputFile
// holds a path relative to the build directory while retaining access to the
// original absolute SourceFile.
type OutputFile struct {
	file  SourceFile
	value string // Path relative to build directory
}

func OutputFileFromSourceFile(sourceFile SourceFile, buildDir SourceDir, rootPath string) (OutputFile, error) {
	rel, err := RebasePath(sourceFile.Filename(), buildDir, rootPath)
	if err != nil {
		return OutputFile{}, err
	}
	return OutputFile{file: sourceFile, value: rel}, nil
}

func MakeOutputFile(file SourceFile, value string) OutputFile {
	return OutputFile{file: file, value: value}
}

// Value returns the path string relative to the build directory.
func (f OutputFile) Value() string {
	return f.value
}

// AsSourceFile returns the underlying SourceFile containing the absolute path.
func (f OutputFile) AsSourceFile() SourceFile {
	return f.file
}
