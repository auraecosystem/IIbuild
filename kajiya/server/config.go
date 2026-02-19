// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package server provides shared configuration for all Kajiya services.
package server

// Config holds shared configuration for all Kajiya services.
type Config struct {
	MaxBatchTotalSizeBytes int64
}
