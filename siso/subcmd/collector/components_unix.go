// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build !windows

package collector

import (
	"go.opentelemetry.io/collector/otelcol"
)

func addPlatformSpecificReceivers(factories otelcol.Factories) (otelcol.Factories, error) {
	return factories, nil
}
