// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ui

import (
	"iter"

	"go.chromium.org/build/gong/gn/syntax"
)

// A PresentableError is a GN error that provides a user-facing message about
// the error.
//
// It may also indicate sub errors by following Go 1.20 error wrapping
// conventions, in other words it implements one of:
//
//	Unwrap() error
//	Unwrap() []error
//
// If e.Unwrap() returns a non-nil PresentableError or a slice containing one
// or more PresentableErrors, then these will be presented as sub errors.
//
// Because this follows standard Go error wrapping conventions, the error tree
// may be examined using the errors package.
type PresentableError interface {
	// Message returns a user-facing description of the error.
	Message() string
	// HelpText returns detailed user-facing help text for the error if available.
	HelpText() string
	// Error returns an internal-facing error message for compatibility with
	// standard Go error handling.
	//
	// Implementers that don't want to maintain both separate user-facing and
	// internal-facing error messages are suggested to return Message() but
	// prefixed with some context e.g. errors returned by the syntax package
	// could be prefixed with "syntax error: ".
	Error() string
}

// A PresentableSourceError is a PresentableError that may return an origin location and range(s).
type PresentableSourceError interface {
	PresentableError
	// Location returns origin location of the error if available.
	// The zero value will be treated as an unset location.
	Location() syntax.Location
	// Ranges returns origin range(s) of the error if available.
	Ranges() []syntax.LocationRange
}

// A BackwardPresentableError is a PresentableError that should be displayed in backward order
// of wrapping in the UI.
//
// It is most useful to think of GN import errors for where this would be useful.
//
// For example, the native Go error message should be in native order of wrapping:
//
//	import //BUILD.gn failed: whose import //foo.gni failed: whose import //bar.gni failed: whose import //baz.gni failed: undefined identifier "give_you_up"
//
// However, the GN UI presents the underlying error first, then the chain of wrapped errors
// in backward to native Go order:
//
//	ERROR at //baz.gni:5:15: Undefined identifier.
//	never_going_to = give_you_up
//	                 ^----------
//	See //baz.gni:2:1: whence it was imported.
//	import("//baz.gni")
//	^--------------------
//	See //foo.gni:2:1: whence it was imported.
//	import("//bar.gni")
//	^--------------------
//	See //BUILD.gn:2:1: whence it was imported.
//	import("//foo.gni")
//	^-----------------
type BackwardPresentableError interface {
	PresentableError
	// UnwrapBackward returns the chain of wrapped errors in backward order.
	UnwrapBackward() iter.Seq2[int, error]
}
