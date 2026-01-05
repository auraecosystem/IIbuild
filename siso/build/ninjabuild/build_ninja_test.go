// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.
package ninjabuild

import (
	"context"
	"errors"
	"strings"
	"testing"

	"go.chromium.org/build/siso/build"
)

type mockManifestBuilder struct {
	buildErr    error
	closeErr    error
	buildCalled bool
	closeCalled bool
}

func (m *mockManifestBuilder) Stats() build.Stats {
	return build.Stats{}
}

func (m *mockManifestBuilder) TraceStats() []*build.TraceStat {
	return []*build.TraceStat{}
}

func (m *mockManifestBuilder) ActiveSteps() []build.ActiveStepInfo {
	return []build.ActiveStepInfo{}
}

func (m *mockManifestBuilder) Build(ctx context.Context, desc string, targets ...string) error {
	m.buildCalled = true
	return m.buildErr
}
func (m *mockManifestBuilder) Close() error {
	m.closeCalled = true
	return m.closeErr
}

type mockManifestGraph struct {
	build.Graph
	filename       string
	targets        []build.Target
	targetsErr     error
	filenameCalled bool
	targetsCalled  bool
}

func (m *mockManifestGraph) Filename() string {
	m.filenameCalled = true
	return m.filename
}
func (m *mockManifestGraph) Targets(ctx context.Context, targets ...string) ([]build.Target, error) {
	m.targetsCalled = true
	return m.targets, m.targetsErr
}

func TestRebuildManifest(t *testing.T) {
	ctx := t.Context()

	testCases := []struct {
		name              string
		targetsErr        error
		builderFactoryErr error
		buildErr          error
		closeErr          error
		expectedErrStr    string
	}{
		{
			name: "success",
		},
		{
			name:           "no-target",
			targetsErr:     errors.New("no target"),
			expectedErrStr: "", // no error expected, but build should not proceed
		},
		{
			name:              "builder-creation-error",
			builderFactoryErr: errors.New("builder error"),
			expectedErrStr:    "builder error",
		},
		{
			name:           "build-error",
			buildErr:       errors.New("build error"),
			expectedErrStr: "build error",
		},
		{
			name:           "close-error",
			closeErr:       errors.New("close error"),
			expectedErrStr: "failed to close builder: close error",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			originalNewManifestBuilder := newManifestBuilder
			defer func() { newManifestBuilder = originalNewManifestBuilder }()

			mockBuilder := &mockManifestBuilder{
				buildErr: tc.buildErr,
				closeErr: tc.closeErr,
			}

			newManifestBuilder = func(ctx context.Context, graph build.Graph, bopts build.Options) (build.Builder, error) {
				if tc.builderFactoryErr != nil {
					return nil, tc.builderFactoryErr
				}
				return mockBuilder, nil
			}

			mockGraph := &mockManifestGraph{
				filename:   "build.ninja",
				targets:    []build.Target{},
				targetsErr: tc.targetsErr,
			}

			err := rebuildManifest(ctx, mockGraph, build.Options{})

			if tc.expectedErrStr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.expectedErrStr) {
					t.Errorf("rebuildManifest() error = %v, want error containing %q", err, tc.expectedErrStr)
				}
			} else if err != nil {
				t.Errorf("rebuildManifest() error = %v, want nil", err)
			}

			// Assertions on whether functions were called
			if tc.targetsErr == nil && tc.builderFactoryErr == nil {
				if !mockBuilder.buildCalled {
					t.Error("builder.Build() was not called, but should have been")
				}
				if !mockBuilder.closeCalled {
					t.Error("builder.Close() was not called, but should have been")
				}
			} else {
				if mockBuilder.buildCalled {
					t.Error("builder.Build() was called, but should not have been")
				}
				if mockBuilder.closeCalled {
					t.Error("builder.Close() was called, but should not have been")
				}
			}
		})
	}
}
