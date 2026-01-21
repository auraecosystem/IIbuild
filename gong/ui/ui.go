// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package ui provides functions related to UI.
package ui

import (
	"strings"
)

// FormatError formats provided error for printing as GN-style error.
// TODO: implement SGR colors.
func FormatError(err error) string {
	return formatError(err, false)
}

func formatError(err error, isSubErr bool) string {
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

	// Error message.
	if err, ok := err.(PresentableError); ok {
		sb.WriteString(err.Message() + "\n")

		// TODO: print snippet of file.

		// Optional help text.
		if err.HelpText() != "" {
			sb.WriteString(err.HelpText() + "\n")
		}
	} else {
		sb.WriteString(err.Error() + "\n")
	}

	// Sub errors.
	switch err := err.(type) {
	case interface{ Unwrap() error }:
		sb.WriteString(formatError(err.Unwrap(), true))
	case interface{ Unwrap() []error }:
		for _, subErr := range err.Unwrap() {
			sb.WriteString(formatError(subErr, true))
		}
	}

	return sb.String()
}
