// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
	"context"

	"google.golang.org/protobuf/proto"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/reapi/digest"
)

// FetchTree fetches trees at dirname identified by digest into digest store and returns its root directory.
func (c *Client) FetchTree(ctx context.Context, dirname string, d digest.Digest, ds *digest.Store) (*rpb.Directory, error) {
	b, err := c.Get(ctx, d, dirname)
	if err != nil {
		return nil, err
	}
	return ParseTree(ctx, b, ds)
}

// ParseTree unmarshals a serialized rpb.Tree, registers each of its child
// directories in ds, and returns the root directory. It is the
// client-independent core of FetchTree: callers that obtain the tree
// bytes through some other source (e.g. a hashfs.DataSource on the
// output-recording path) reuse the same setup so the tree can be handed
// to merkletree.Traverse.
func ParseTree(ctx context.Context, b []byte, ds *digest.Store) (*rpb.Directory, error) {
	tree := &rpb.Tree{}
	if err := proto.Unmarshal(b, tree); err != nil {
		return nil, err
	}
	for _, c := range tree.Children {
		d, err := digest.FromProtoMessage(c)
		if err != nil {
			clog.Errorf(ctx, "digest for children %s: %v", c, err)
			continue
		}
		ds.Set(d)
	}
	return tree.Root, nil
}
