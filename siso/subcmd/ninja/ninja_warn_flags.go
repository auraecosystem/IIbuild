// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ninja

import "fmt"

// phonyCycleMode controls the behavior when a phony target names itself
// as an input (e.g. "build a: phony a").
type phonyCycleMode int

const (
	// phonyCycleErr treats the self-reference as a fatal error.
	// This is Siso's default behavior (stricter than Ninja's default).
	phonyCycleErr phonyCycleMode = iota
	// phonyCycleWarn emits a warning and removes the self-reference.
	// This matches Ninja's default behavior.
	phonyCycleWarn
)

// warnFlags holds parsed values from the -w flag.
type warnFlags struct {
	PhonyCycle phonyCycleMode
}

func (w *warnFlags) String() string {
	switch w.PhonyCycle {
	case phonyCycleWarn:
		return "phonycycle=warn"
	default:
		return ""
	}
}

// Set parses a -w flag value. It can be called multiple times for
// repeated -w flags.
func (w *warnFlags) Set(v string) error {
	switch v {
	case "phonycycle=warn":
		w.PhonyCycle = phonyCycleWarn
	case "phonycycle=err":
		w.PhonyCycle = phonyCycleErr
	default:
		return fmt.Errorf("unknown warning flag %q", v)
	}
	return nil
}
