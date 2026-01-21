// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package syntax

import (
	"fmt"
)

// Location represents a place in a source file. Used for error reporting.
type Location struct {
	File         InputSource
	LineNumber   int // 0 when unset. 1-based.
	ColumnNumber int // 0 when unset. 1-based.
}

func (l Location) min(other Location) Location {
	if l.File != other.File {
		return Location{}
	}
	if l.LineNumber < other.LineNumber || (l.LineNumber == other.LineNumber && l.ColumnNumber < other.ColumnNumber) {
		return l
	}
	return other
}

func (l Location) max(other Location) Location {
	if l.File != other.File {
		return Location{}
	}
	if l.LineNumber > other.LineNumber || (l.LineNumber == other.LineNumber && l.ColumnNumber > other.ColumnNumber) {
		return l
	}
	return other
}

// Describe returns a string representation of the location.
func (l Location) Describe(includeColumnNumber bool) string {
	if l.File == nil {
		return ""
	}
	if !includeColumnNumber {
		return fmt.Sprintf("%s:%d", l.File.DisplayName(), l.LineNumber)
	}
	return fmt.Sprintf("%s:%d:%d", l.File.DisplayName(), l.LineNumber, l.ColumnNumber)
}

// LocationRange represents a range in a source file. Used for error reporting.
// The end is exclusive i.e. [Begin, End)
type LocationRange struct {
	// Begin returns the beginning of this location range.
	Begin Location
	// End returns the end of this location range.
	End Location
}

// Union returns a location range combined with the current location range.
// Returns blank if the files are not the same.
func (l LocationRange) Union(other LocationRange) LocationRange {
	if l.Begin.File != nil && other.Begin.File != nil && !l.Begin.File.Equal(other.Begin.File) {
		return LocationRange{}
	}
	return LocationRange{l.Begin.min(other.Begin), l.End.max(other.End)}
}
