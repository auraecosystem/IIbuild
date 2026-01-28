// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package proto

import (
	"go.chromium.org/build/persist"
)

// Serialize method for pb.FileID
func (s *FileID) Serialize(a *persist.Allocator) {
	// s.ModTime is int64, no action needed.
}

// Serialize method for pb.Digest
func (s *Digest) Serialize(a *persist.Allocator) {
	persist.SerializeString(a, &s.Hash)
	// s.SizeBytes is int64, no action needed.
}

// Serialize method for pb.Entry
func (s *Entry) Serialize(a *persist.Allocator) {
	persist.SerializePointer(a, &s.Id, persist.Serialize)
	persist.SerializeString(a, &s.Name)
	persist.SerializePointer(a, &s.Digest, persist.Serialize)
	// s.IsExecutable is bool, no action needed.
	persist.SerializeString(a, &s.Target)
	persist.SerializeSlice(a, &s.CmdHash, persist.NoSerialize)
	persist.SerializeSlice(a, &s.EdgeHash, persist.NoSerialize)
	persist.SerializePointer(a, &s.Action, persist.Serialize)
	// s.UpdatedTime is int64, no action needed.
	// s.Local is bool, no action needed.
}

// Serialize method for pb.BuildTargets
func (s *BuildTargets) Serialize(a *persist.Allocator) {
	persist.SerializeSlice(a, &s.Targets, persist.SerializeString)
}

// Serialize method for pb.State
func (s *State) Serialize(a *persist.Allocator) {
	persist.SerializeSlice(a, &s.Entries, persist.Combine(persist.SerializePointer[Entry], persist.Serialize))
	persist.SerializeString(a, &s.LastChecked)
	persist.SerializePointer(a, &s.BuildTargets, persist.Serialize)
	persist.SerializeSlice(a, &s.MissingOutputs, persist.SerializeString)
	persist.SerializeSlice(a, &s.MissingDigests, persist.SerializeString)
}
