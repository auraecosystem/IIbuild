// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package shutdownextension

import (
	"go.opentelemetry.io/collector/component"
)

type Config struct {
	Endpoint     string `mapstructure:"endpoint"`
	ShutdownPath string `mapstructure:"shutdown_path"`
}

func createDefaultConfig() component.Config {
	return &Config{
		Endpoint:     "127.0.0.1:55554",
		ShutdownPath: "/shutdown",
	}
}
