// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package errs

// ErrKind represents an error category.
//
// C++ GN doesn't have this concept, but we introduce it to:
//  1. Make unit tests less brittle by testing for error category instead of just failure,
//  2. Without needing to match the exact error message returned.
//
// TODO: drop the Err prefix. this is just an incremental state after migrating
// errors into their own package, in order to reduce diffs.
type ErrKind string

// TODO: drop the Err prefix. this is just an incremental state after migrating
// errors into their own package, in order to reduce diffs.
const (
	// Never set this. This is returned by e.Kind() on nil.
	ErrNone ErrKind = "nil"
	// Never set this. This is returned by e.Kind() on a non-syntax-error
	ErrNotSyntaxError ErrKind = "non-syntax-error"
	// TODO(b/388723392): Remove this once it's no longer used.
	ErrUnknown        ErrKind = "ErrUnknown"
	ErrNotImplemented ErrKind = "ErrNotImplemented"
	// go/keep-sorted start
	ErrArgumentCount           ErrKind = "ErrArgumentCount"
	ErrEOF                     ErrKind = "ErrEOF"
	ErrFileLoadFail            ErrKind = "ErrFileLoadFail"
	ErrInvalidAST              ErrKind = "ErrInvalidAST"
	ErrInvalidFormat           ErrKind = "ErrInvalidFormat"
	ErrInvalidOperation        ErrKind = "ErrInvalidOperation"
	ErrInvalidToken            ErrKind = "ErrInvalidToken"
	ErrMemberNotFound          ErrKind = "ErrKeyNotFound"
	ErrNewlineInStringConstant ErrKind = "ErrNewlineInStringConstant"
	ErrNotNumeric              ErrKind = "ErrNotNumeric"
	ErrSubscriptOutOfRange     ErrKind = "ErrSubscriptOutOfRange"
	ErrTypeMismatch            ErrKind = "ErrTypeMismatch"
	ErrUndefinedIdentifier     ErrKind = "ErrUndefinedIdentifier"
	ErrUnexpectedToken         ErrKind = "ErrUnexpectedToken"
	ErrUnterminatedString      ErrKind = "ErrUnterminatedString"
	ErrUselessAssignment       ErrKind = "ErrUselessAssignment"
	// go/keep-sorted end
)
