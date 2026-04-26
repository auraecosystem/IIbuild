// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package execution

import (
	"context"
	"testing"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

func TestMetadataAttrs(t *testing.T) {
	tests := []struct {
		name string
		md   *repb.RequestMetadata
		want []any
	}{
		{
			name: "nil returns nil",
			md:   nil,
			want: nil,
		},
		{
			name: "empty returns empty",
			md:   &repb.RequestMetadata{},
			want: nil,
		},
		{
			name: "all fields populated",
			md: &repb.RequestMetadata{
				ToolDetails:             &repb.ToolDetails{ToolName: "bazel", ToolVersion: "7.4.0"},
				ToolInvocationId:        "inv-123",
				ActionMnemonic:          "CppCompile",
				TargetId:                "//foo:bar",
				ConfigurationId:         "cfg-abc",
				CorrelatedInvocationsId: "patch-42",
			},
			want: []any{
				"tool_invocation_id", "inv-123",
				"action_mnemonic", "CppCompile",
				"target_id", "//foo:bar",
				"configuration_id", "cfg-abc",
				"correlated_invocations_id", "patch-42",
				"tool_name", "bazel",
				"tool_version", "7.4.0",
			},
		},
		{
			name: "only mnemonic and target",
			md: &repb.RequestMetadata{
				ActionMnemonic: "GoLink",
				TargetId:       "//svc:server",
			},
			want: []any{
				"action_mnemonic", "GoLink",
				"target_id", "//svc:server",
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := metadataAttrs(tc.md)
			if len(got) != len(tc.want) {
				t.Fatalf("metadataAttrs returned %d attrs, want %d: got=%v", len(got), len(tc.want), got)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("attr[%d] = %v, want %v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestMetadataExtractsRequestMetadata(t *testing.T) {
	want := &repb.RequestMetadata{
		ToolInvocationId: "inv-xyz",
		ActionMnemonic:   "CppCompile",
		TargetId:         "//foo:bar",
	}
	bin, err := proto.Marshal(want)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		"build.bazel.remote.execution.v2.requestmetadata-bin", string(bin),
	))

	got, err := Metadata(ctx)
	if err != nil {
		t.Fatalf("Metadata: %v", err)
	}
	if !proto.Equal(got, want) {
		t.Errorf("Metadata returned %v, want %v", got, want)
	}
}

func TestMetadataNoHeaderReturnsNil(t *testing.T) {
	md, err := Metadata(context.Background())
	if err != nil {
		t.Fatalf("Metadata: %v", err)
	}
	if md != nil {
		t.Errorf("Metadata returned %v, want nil", md)
	}
}

func TestMetadataMultipleHeadersErrors(t *testing.T) {
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		"build.bazel.remote.execution.v2.requestmetadata-bin", "first",
		"build.bazel.remote.execution.v2.requestmetadata-bin", "second",
	))
	if _, err := Metadata(ctx); err == nil {
		t.Fatal("Metadata succeeded; want error for multiple headers")
	}
}
