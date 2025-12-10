// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build windows

package collector

import (
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/otelcol"

	"go.chromium.org/build/siso/o11y/receiver/namedpipemetricsreceiver"
)

func addPlatformSpecificReceivers(factories otelcol.Factories) (otelcol.Factories, error) {
	var err error
	newReceivers := []receiver.Factory{
		namedpipemetricsreceiver.NewFactory(),
	}
	for rType, rFactory := range factories.Receivers {
		newReceivers = append(newReceivers, rFactory)
	}

	factories.Receivers, err = otelcol.MakeFactoryMap[receiver.Factory](
		newReceivers...,
	)
	if err != nil {
		return otelcol.Factories{}, err
	}
	return factories, nil
}
