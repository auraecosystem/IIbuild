// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package collector

import (
	"strings"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/otlpreceiver"
)

type otlpFactory struct {
	receiver.Factory
	collectorAddress string
}

func (f *otlpFactory) CreateDefaultConfig() component.Config {
	cfg := f.Factory.CreateDefaultConfig().(*otlpreceiver.Config)

	grpcCfg := cfg.GRPC.GetOrInsertDefault()
	// Submitting unix:/// path will result in error. Trim it if it's present.
	collectorAddress := strings.TrimPrefix(f.collectorAddress, "unix://")
	switch {
	case strings.HasPrefix(collectorAddress, "/"):
		grpcCfg.NetAddr.Endpoint = collectorAddress
		grpcCfg.NetAddr.Transport = "unix"
	case strings.Contains(collectorAddress, ":"):
		grpcCfg.NetAddr.Endpoint = collectorAddress
		grpcCfg.NetAddr.Transport = "tcp"
	default:
		grpcCfg.NetAddr.Endpoint = "127.0.0.1:4317"
		grpcCfg.NetAddr.Transport = "tcp"
	}
	cfg.GRPC = configoptional.Default(*grpcCfg)
	// Disable HTTP.
	cfg.HTTP = configoptional.Optional[otlpreceiver.HTTPConfig]{}

	return cfg
}
