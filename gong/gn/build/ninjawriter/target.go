// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ninjawriter

import (
	"fmt"
	"io"
	"strings"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/graph"
)

// WriteTarget is a rudimentary stub implementation of writing a ninja build target out.
func WriteTarget(w io.Writer, t *graph.Target, settings *environment.BuildSettings) error {
	for _, action := range t.Resolution.Actions {
		var primaryInput string
		if !action.Source.IsZero() {
			primaryInput = settings.NinjaPath(action.Source)
		}

		var implicitDeps []string
		for _, in := range action.Inputs {
			if !action.Source.IsZero() && in == action.Source {
				continue
			}
			implicitDeps = append(implicitDeps, settings.NinjaPath(in))
		}

		buildLine := fmt.Sprintf("build %s: %s %s",
			settings.NinjaPath(action.Output),
			action.Tool,
			primaryInput,
		)
		if len(implicitDeps) > 0 {
			buildLine += " | " + strings.Join(implicitDeps, " ")
		}

		_, err := fmt.Fprintln(w, buildLine)
		if err != nil {
			return err
		}

		for k, v := range action.Args {
			_, err := fmt.Fprintf(w, "  %s = %s\n", k, v)
			if err != nil {
				return err
			}
		}
	}
	return nil
}
