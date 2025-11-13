// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package shutdownextension

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/extension/extensiontest"
)

func TestShutdown(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	se, err := createExtension(context.Background(), extensiontest.NewNopSettings(component.MustNewType("shutdown")), cfg)
	require.NoError(t, err)

	require.NoError(t, se.Shutdown(context.Background()))
}

func TestStartAndShutdown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping test on windows, syscall.Kill not supported")
	}

	var wg sync.WaitGroup
	wg.Add(1)

	originalKill := kill
	kill = func() {
		wg.Done()
	}
	defer func() {
		kill = originalKill
	}()

	cfg := createDefaultConfig().(*Config)
	port, err := getFreePort()
	require.NoError(t, err)
	cfg.Endpoint = fmt.Sprintf("127.0.0.1:%d", port)

	se, err := createExtension(context.Background(), extensiontest.NewNopSettings(component.MustNewType("shutdown")), cfg)
	require.NoError(t, err)
	require.NotNil(t, se)

	require.NoError(t, se.Start(context.Background(), componenttest.NewNopHost()))

	// Give the server a moment to start.
	assert.Eventually(t, func() bool {
		conn, err := net.DialTimeout("tcp", cfg.Endpoint, 100*time.Millisecond)
		if err != nil {
			return false
		}
		conn.Close()
		return true
	}, 2*time.Second, 10*time.Millisecond, "server never started")

	client := &http.Client{}
	url := fmt.Sprintf("http://%s%s", cfg.Endpoint, cfg.ShutdownPath)
	req, err := http.NewRequest("GET", url, nil)
	require.NoError(t, err)

	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "shutdown requested", string(body))

	// wait for the kill function to be called
	wg.Wait()

	require.NoError(t, se.Shutdown(context.Background()))
}

func getFreePort() (int, error) {
	addr, err := net.ResolveTCPAddr("tcp", "localhost:0")
	if err != nil {
		return 0, err
	}

	l, err := net.ListenTCP("tcp", addr)
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}
