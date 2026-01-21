// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package errs

// Kind represents an error category.
//
// C++ GN doesn't have this concept, but we introduce it to:
//  1. Make unit tests less brittle by testing for error category instead of just failure,
//  2. Without needing to match the exact error message returned.
type Kind string

// TODO: drop the Err prefix. this is just an incremental state after migrating
// errors into their own package, in order to reduce diffs.
const (
	// Never set this. This is returned by e.Kind() on nil.
	ErrNone Kind = "nil"
	// Never set this. This is returned by e.Kind() on a non-syntax-error
	ErrNotSyntaxError Kind = "non-syntax-error"
	// TODO(b/388723392): Remove this once it's no longer used.
	ErrUnknown        Kind = "ErrUnknown"
	ErrNotImplemented Kind = "ErrNotImplemented"
	// go/keep-sorted start
	ErrArgumentCount           Kind = "ErrArgumentCount"
	ErrEOF                     Kind = "ErrEOF"
	ErrFileLoadFail            Kind = "ErrFileLoadFail"
	ErrInvalidAST              Kind = "ErrInvalidAST"
	ErrInvalidFormat           Kind = "ErrInvalidFormat"
	ErrInvalidOperation        Kind = "ErrInvalidOperation"
	ErrInvalidToken            Kind = "ErrInvalidToken"
	ErrMemberNotFound          Kind = "ErrKeyNotFound"
	ErrNewlineInStringConstant Kind = "ErrNewlineInStringConstant"
	ErrNotNumeric              Kind = "ErrNotNumeric"
	ErrSubscriptOutOfRange     Kind = "ErrSubscriptOutOfRange"
	ErrTypeMismatch            Kind = "ErrTypeMismatch"
	ErrUndefinedIdentifier     Kind = "ErrUndefinedIdentifier"
	ErrUnexpectedToken         Kind = "ErrUnexpectedToken"
	ErrUnterminatedString      Kind = "ErrUnterminatedString"
	ErrUselessAssignment       Kind = "ErrUselessAssignment"
	// go/keep-sorted end
)
