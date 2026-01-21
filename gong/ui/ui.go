// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package ui provides functions related to UI.
package ui

import (
	"errors"
	"strings"
)

// FormatError formats provided GN syntax error for printing.
// TODO: implement SGR colors.
func FormatError(err PresentableError) string {
	return formatError(err, false)
}

func formatError(err PresentableError, isSubErr bool) string {
	var sb strings.Builder

	if !isSubErr {
		sb.WriteString("ERROR ")
	}

	// File name and location.
	if err, ok := err.(PresentableSourceError); ok {
		locStr := err.Location().Describe(true)
		if locStr != "" {
			if isSubErr {
				sb.WriteString("See ")
			} else {
				sb.WriteString("at ")
			}
			sb.WriteString(": " + locStr)
		}
	}
	sb.WriteString(err.Message() + "\n")

	// TODO: print snippet of file.

	// Optional help text.
	if err.HelpText() != "" {
		sb.WriteString(err.HelpText() + "\n")
	}

	// Sub errors.
	presentSubErr := func(err error) {
		// TODO: use errors.AsType once go1.26 releases?
		var gnErr PresentableError
		if errors.As(err, &gnErr) {
			sb.WriteString(formatError(gnErr, true))
		} else {
			sb.WriteString("caused by " + err.Error() + "\n")
		}
	}
	switch err := err.(type) {
	case interface{ Unwrap() error }:
		presentSubErr(err.Unwrap())
	case interface{ Unwrap() []error }:
		for _, subErr := range err.Unwrap() {
			presentSubErr(subErr)
		}
	}

	return sb.String()
}
