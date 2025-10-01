// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package metadata contains structs relevant to siso in the siso_metadata.json.
// This package is intentionally standalone so that it can be imported
// without pulling along the rest of siso.
package metadata

import "time"

// SisoMetadata contains metadata that is populated directly by siso.
type SisoMetadata struct {
	// SisoVersion is the SemVer of siso.
	SisoVersion string    `json:"siso_version"`
	StartTime   time.Time `json:"start_time"`
}
