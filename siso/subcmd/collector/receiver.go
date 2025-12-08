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
	collectorConnection string
}

func (f *otlpFactory) CreateDefaultConfig() component.Config {
	cfg := f.Factory.CreateDefaultConfig().(*otlpreceiver.Config)

	grpcCfg := cfg.GRPC.GetOrInsertDefault()
	switch {
	case f.collectorConnection == "":
		grpcCfg.NetAddr.Endpoint = "127.0.0.1:4317"
		grpcCfg.NetAddr.Transport = "tcp"
	case strings.Contains(f.collectorConnection, ":"):
		grpcCfg.NetAddr.Endpoint = f.collectorConnection
		grpcCfg.NetAddr.Transport = "tcp"
	case strings.HasPrefix(f.collectorConnection, "unix:///"):
		grpcCfg.NetAddr.Endpoint = f.collectorConnection
		grpcCfg.NetAddr.Transport = "unix"
	}
	cfg.GRPC = configoptional.Default(*grpcCfg)
	// Disable HTTP.
	cfg.HTTP = configoptional.Optional[otlpreceiver.HTTPConfig]{}

	return cfg
}
