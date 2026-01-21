// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package ui provides functions related to UI.
package ui

import (
	"errors"
	"strings"

	"go.chromium.org/build/gong/gn/errs"
)

// FormatError formats provided GN syntax error for printing.
// TODO: implement SGR colors.
func FormatError(err errs.Error) string {
	return formatError(err, false)
}

func formatError(err errs.Error, isSubErr bool) string {
	var sb strings.Builder

	if !isSubErr {
		sb.WriteString("ERROR ")
	}

	// File name and location.
	locStr := err.Location().Describe(true)
	if locStr != "" {
		if isSubErr {
			sb.WriteString("See ")
		} else {
			sb.WriteString("at ")
		}
		sb.WriteString(": " + locStr)
	}
	sb.WriteString(err.Message() + "\n")

	// TODO: print snippet of file.

	// Optional help text.
	if err.HelpText() != "" {
		sb.WriteString(err.HelpText() + "\n")
	}

	// Sub errors.
	// TODO: use errors.AsType once go1.26 releases?
	for _, subErr := range err.Unwrap() {
		var gnErr errs.Error
		if errors.As(subErr, &gnErr) {
			sb.WriteString(formatError(gnErr, true))
		} else {
			sb.WriteString("caused by " + subErr.Error() + "\n")
		}
	}

	return sb.String()
}
