// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package graph

import (
	"fmt"
	"io"
)

// WriteWithNinjaVariables writes the substitution pattern to the writer.
func WriteWithNinjaVariables(w io.Writer, pattern *SubstitutionPattern) error {
	for _, sub := range pattern.Pattern {
		if lit, ok := sub.(SubstitutionLiteral); ok {
			_, err := w.Write([]byte(lit.Literal))
			if err != nil {
				return err
			}
			continue
		}
		_, err := fmt.Fprintf(w, "${%s}", sub.NinjaName())
		if err != nil {
			return err
		}
	}
	return nil
}
