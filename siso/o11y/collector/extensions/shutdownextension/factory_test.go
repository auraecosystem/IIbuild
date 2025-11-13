// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package shutdownextension

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/extension/extensiontest"
)

func TestNewFactory(t *testing.T) {
	f := NewFactory()
	assert.NotNil(t, f)
}

func TestFactory_CreateDefaultConfig(t *testing.T) {
	f := NewFactory()
	cfg := f.CreateDefaultConfig()
	assert.NotNil(t, cfg)
	assert.Equal(t, &Config{
		Endpoint:     "127.0.0.1:55554",
		ShutdownPath: "/shutdown",
	}, cfg)
}

func TestFactory_CreateExtension(t *testing.T) {
	f := NewFactory()
	cfg := f.CreateDefaultConfig()
	_, err := createExtension(context.Background(), extensiontest.NewNopSettings(component.MustNewType("shutdown")), cfg)
	assert.NoError(t, err)
}
