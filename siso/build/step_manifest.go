// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"context"
	"crypto/sha256"
	"io"

	"go.chromium.org/build/siso/path/artifact"
)

// stepManifest is a manifest of a step.
// It holds, step's command line, inputs and output of the step,
// and used to check step's re-validation with their hashes.
// TODO: unify cmd hash and edge hash into one hash.
type stepManifest struct {
	// hash of cmdline and rspfileContent.
	cmdHash []byte

	// inputs of the step.
	inputs artifact.Set
	// outputs of the step.
	outputs []artifact.Artifact
	// hash of inputs/outputs/extra
	// extra: sandbox
	edgeHash []byte
}

func newStepManifest(ctx context.Context, stepDef StepDef) *stepManifest {
	inputs := stepDef.TriggerInputs(ctx)
	outputs := stepDef.Outputs(ctx)
	var extra []string
	if sandbox := stepDef.Sandbox(); len(sandbox) > 0 {
		extra = append(extra, "sandbox")
	}
	return &stepManifest{
		cmdHash:  stepDef.CmdHash(),
		inputs:   inputs,
		outputs:  outputs,
		edgeHash: calculateEdgeHash(inputs, outputs, extra),
	}
}

const unitSeparator = "\x1f"

func calculateEdgeHash(inputs artifact.Set, outputs []artifact.Artifact, extra []string) []byte {
	h := sha256.New()
	for fname := range inputs.All() {
		// Hash the external string form (trailing slash for a directory
		// target), matching the outputs below: edge hashes persist in hashfs
		// state across builds, so the hashed bytes must depend only on the
		// ninja-declared form, never on the internal target representation.
		io.WriteString(h, fname.String())
		io.WriteString(h, unitSeparator)
	}
	io.WriteString(h, unitSeparator)
	for _, fname := range outputs {
		// Hash the external string form (trailing slash for a directory
		// target): edge hashes persist in hashfs state across builds, so
		// the hashed bytes must depend only on the ninja-declared form,
		// never on the internal target representation.
		io.WriteString(h, fname.String())
		io.WriteString(h, unitSeparator)
	}
	if len(extra) > 0 {
		io.WriteString(h, unitSeparator)
		for _, name := range extra {
			io.WriteString(h, name)
			io.WriteString(h, unitSeparator)
		}
	}
	return h.Sum(nil)
}
