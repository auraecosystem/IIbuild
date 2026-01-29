// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package environment

import (
	"fmt"
)

// IllegalStateError is returned when the builder is in an illegal state.
type IllegalStateError struct {
	Reason string
}

// Error implements PresentableError.
func (e IllegalStateError) Error() string {
	return fmt.Sprintf("illegal state: %s", e.Reason)
}

// Message implements PresentableError.
func (e IllegalStateError) Message() string { return "Builder in illegal state." }

// HelpText implements PresentableError.
func (e IllegalStateError) HelpText() string { return e.Reason }

// BuildConfigError is returned if the build configuration is invalid.
type BuildConfigError struct {
	Msg  string
	Help string
}

// Error implements PresentableError.
func (e BuildConfigError) Error() string {
	return fmt.Sprintf("build config error: %s", e.Msg)
}

// Message implements PresentableError.
func (e BuildConfigError) Message() string { return e.Msg }

// HelpText implements PresentableError.
func (e BuildConfigError) HelpText() string { return e.Help }
