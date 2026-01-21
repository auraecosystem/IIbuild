// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package errs implements common error reporting functionality.
package errs

import (
	"errors"
	"fmt"

	"go.chromium.org/build/gong/gn/source"
)

// Error represents a GN error.
type Error struct {
	location  source.Location
	ranges    []source.LocationRange
	message   string
	helpText  string
	subErrors []error
	kind      ErrKind
}

// MakeErrorAt makes an error at the provided source location and ranges.
//
// Do not use Go-style lowercase messages and help text.
// Instead use proper capitalization and punctuation as these messages will be shown to the user.
//
// The returned Go error will be formatted to Go error conventions if consumed externally.
func MakeErrorAt(location source.Location, ranges []source.LocationRange, kind ErrKind, message, helpText string) error {
	return Error{
		location: location,
		ranges:   ranges,
		message:  message,
		helpText: helpText,
		kind:     kind,
	}
}

// MakeError makes an error without a source location.
func MakeError(kind ErrKind, message, helpText string) error {
	return Error{
		message:  message,
		helpText: helpText,
		kind:     kind,
	}
}

// Error returns a Go-style error message for this error.
func (e Error) Error() string {
	if e.location.File == nil {
		return fmt.Sprintf("gn error: %q", e.message)
	}
	return fmt.Sprintf("gn error at %s: %q", e.location.Describe(true), e.message)
}

// Unwrap returns wrapped errors.
func (e Error) Unwrap() []error {
	return e.subErrors
}

// Location returns location this error occurred.
func (e Error) Location() source.Location {
	return e.location
}

// Ranges returns location ranges this error occurred.
func (e Error) Ranges() []source.LocationRange {
	return e.ranges
}

// Message returns message for this error.
func (e Error) Message() string {
	return e.message
}

// HelpText returns help text for this error, if available.
func (e Error) HelpText() string {
	return e.helpText
}

// Kind returns error kind for this error
func (e Error) Kind() ErrKind {
	return e.kind
}

// GetErrKind returns the kind of error err corresponds to.
func GetErrKind(err error) ErrKind {
	if err != nil {
		var syntaxErr Error
		if errors.As(err, &syntaxErr) {
			return syntaxErr.kind
		}
		return ErrNotSyntaxError
	} else {
		return ErrNone
	}
}

// IsErrKind returns whether the err matches error kind.
// If err is not a syntax.Error, returns false.
// Do not use for testing - prefer ExpectErrKind.
func IsErrKind(err error, kind ErrKind) bool {
	if err == nil {
		return false
	}
	var syntaxErr Error
	if errors.As(err, &syntaxErr) {
		return syntaxErr.kind == kind
	}
	return false
}

// AsErrKind returns the error if it matches the error kind.
// If it doesn't match, returns nil and the actual error kind.
func AsErrKind(err error, kind ErrKind) (*Error, ErrKind) {
	var syntaxErr Error
	if errors.As(err, &syntaxErr) {
		if syntaxErr.kind == kind {
			return &syntaxErr, syntaxErr.kind
		} else {
			return nil, syntaxErr.kind
		}
	}
	return nil, GetErrKind(err)
}
