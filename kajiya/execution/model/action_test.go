// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package model_test

import (
	"context"
	"path/filepath"
	"testing"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/digest"
	"go.chromium.org/build/kajiya/execution/model"
)

// putAction stores the given Command/InputRoot pair in the CAS and returns
// the digest of the corresponding Action proto.
func putAction(t *testing.T, cas *blobstore.ContentAddressableStorage, cmd *repb.Command) digest.Digest {
	t.Helper()
	put := func(m proto.Message) *repb.Digest {
		t.Helper()
		b, err := proto.Marshal(m)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		d, err := cas.Put(b)
		if err != nil {
			t.Fatalf("cas.Put: %v", err)
		}
		return d.ToProto()
	}
	rootDigest := put(&repb.Directory{})
	cmdDigest := put(cmd)
	actionDigest := put(&repb.Action{
		CommandDigest:   cmdDigest,
		InputRootDigest: rootDigest,
	})
	d, err := digest.NewFromProto(actionDigest)
	if err != nil {
		t.Fatalf("parse action digest: %v", err)
	}
	return d
}

func TestLoadAction_OutputDirectoryFormat(t *testing.T) {
	tests := []struct {
		name string
		want repb.Command_OutputDirectoryFormat
	}{
		{"default tree only", repb.Command_TREE_ONLY},
		{"directory only", repb.Command_DIRECTORY_ONLY},
		{"tree and directory", repb.Command_TREE_AND_DIRECTORY},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cas, err := blobstore.New(context.Background(), filepath.Join(t.TempDir(), "cas"), true)
			if err != nil {
				t.Fatalf("blobstore.New: %v", err)
			}
			d := putAction(t, cas, &repb.Command{
				Arguments:             []string{"/bin/true"},
				OutputDirectoryFormat: tc.want,
			})
			a, err := model.LoadAction(d, cas)
			if err != nil {
				t.Fatalf("LoadAction: %v", err)
			}
			if got := a.OutputDirectoryFormat; got != tc.want {
				t.Errorf("OutputDirectoryFormat = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLoadAction_RejectsUnknownOutputDirectoryFormat(t *testing.T) {
	cas, err := blobstore.New(context.Background(), filepath.Join(t.TempDir(), "cas"), true)
	if err != nil {
		t.Fatalf("blobstore.New: %v", err)
	}
	d := putAction(t, cas, &repb.Command{
		Arguments:             []string{"/bin/true"},
		OutputDirectoryFormat: 99, // not a defined enum value
	})
	_, err = model.LoadAction(d, cas)
	if err == nil {
		t.Fatal("LoadAction succeeded; want error for unknown format")
	}
	// LoadAction returns a plain error today; this test only asserts the
	// failure mode, not the exact gRPC code, but the surrounding service
	// would translate it to InvalidArgument.
	if st, ok := status.FromError(err); ok && st.Code() != codes.Unknown && st.Code() != codes.InvalidArgument {
		t.Errorf("unexpected status code %v", st.Code())
	}
}

func TestLoadAction_InputRootAbsolutePath(t *testing.T) {
	tests := []struct {
		name      string
		platform  *repb.Platform
		want      string // expected InputRootAbsolutePath on Action
		wantEff   string // expected EffectiveInputRootAbsolutePath
		wantError bool
	}{
		{
			name:    "unset defaults to /mnt",
			want:    "",
			wantEff: "/mnt",
		},
		{
			name: "explicit absolute clean path",
			platform: &repb.Platform{Properties: []*repb.Platform_Property{
				{Name: "InputRootAbsolutePath", Value: "/build/work"},
			}},
			want:    "/build/work",
			wantEff: "/build/work",
		},
		{
			name: "rejects relative path",
			platform: &repb.Platform{Properties: []*repb.Platform_Property{
				{Name: "InputRootAbsolutePath", Value: "build/work"},
			}},
			wantError: true,
		},
		{
			name: "rejects unclean path",
			platform: &repb.Platform{Properties: []*repb.Platform_Property{
				{Name: "InputRootAbsolutePath", Value: "/build/../work"},
			}},
			wantError: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cas, err := blobstore.New(context.Background(), filepath.Join(t.TempDir(), "cas"), true)
			if err != nil {
				t.Fatalf("blobstore.New: %v", err)
			}
			d := putAction(t, cas, &repb.Command{
				Arguments: []string{"/bin/true"},
				Platform:  tc.platform,
			})
			a, err := model.LoadAction(d, cas)
			if tc.wantError {
				if err == nil {
					t.Fatal("LoadAction succeeded; want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadAction: %v", err)
			}
			if got := a.InputRootAbsolutePath; got != tc.want {
				t.Errorf("InputRootAbsolutePath = %q, want %q", got, tc.want)
			}
			if got := a.EffectiveInputRootAbsolutePath(); got != tc.wantEff {
				t.Errorf("EffectiveInputRootAbsolutePath() = %q, want %q", got, tc.wantEff)
			}
		})
	}
}

func TestLoadAction_RejectsMultipleInputRootAbsolutePath(t *testing.T) {
	cas, err := blobstore.New(context.Background(), filepath.Join(t.TempDir(), "cas"), true)
	if err != nil {
		t.Fatalf("blobstore.New: %v", err)
	}
	d := putAction(t, cas, &repb.Command{
		Arguments: []string{"/bin/true"},
		Platform: &repb.Platform{Properties: []*repb.Platform_Property{
			// Platform property names are sorted; identical names are allowed
			// by the proto, so two values must surface as a parse error.
			{Name: "InputRootAbsolutePath", Value: "/a"},
			{Name: "InputRootAbsolutePath", Value: "/b"},
		}},
	})
	if _, err := model.LoadAction(d, cas); err == nil {
		t.Fatal("LoadAction succeeded; want error for duplicate property")
	}
}
