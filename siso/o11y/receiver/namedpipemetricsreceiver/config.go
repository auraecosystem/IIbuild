// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package namedpipemetricsreceiver

import (
	"go.opentelemetry.io/collector/component"
)

// Config defines the configuration for the named pipe metrics receiver.
type Config struct {
	// Path is the fully-qualified path to the named pipe.
	// On Windows, this will be of the form `\\.\pipe\<pipename>`.
	Path string `mapstructure:"path"`
}

var _ component.Config = (*Config)(nil)

// Validate checks if the receiver configuration is valid.
func (cfg *Config) Validate() error {
	return nil
}
