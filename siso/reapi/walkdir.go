// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"time"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	log "github.com/golang/glog"

	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/o11y/trace"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/retry"
)

// WalkDir walks the directory tree rooted identified by d,
// calling fn for each directory in the tree, including root.
func (c *Client) WalkDir(ctx context.Context, d digest.Digest, fn func(dname string, dir *rpb.Directory, err error) error) error {
	if c == nil {
		return fmt.Errorf("reapi is not configured")
	}
	ctx, span := trace.NewSpan(ctx, "reapi-walkdir")
	defer span.Close(nil)

	casClient := rpb.NewContentAddressableStorageClient(c.casConn)
	var pageToken string
	m := make(map[digest.Digest]string) // digest -> dname
	m[d] = ""
	var apiDur, cbDur time.Duration
	var nrecvs, ndirs int
	err := retry.Do(ctx, func() error {
		stream, err := casClient.GetTree(ctx, &rpb.GetTreeRequest{
			InstanceName: c.opt.Instance,
			RootDigest:   d.Proto(),
			PageToken:    pageToken,
		})
		if err != nil {
			return err
		}
		for {
			started := time.Now()
			resp, err := stream.Recv()
			dur := time.Since(started)
			apiDur += dur
			nrecvs++
			if errors.Is(err, io.EOF) {
				// all directories received.
				return nil
			}
			if err != nil {
				return err
			}
			if log.V(1) {
				clog.Infof(ctx, "recv %d %s", len(resp.Directories), dur)
			}
			for _, dir := range resp.Directories {
				dd, derr := digest.FromProtoMessage(dir)
				if err != nil {
					return derr
				}
				dname := m[dd.Digest()]
				for _, subdir := range dir.Directories {
					m[digest.FromProto(subdir.Digest)] = path.Join(dname, subdir.Name)
				}
				started = time.Now()
				err = fn(dname, dir, err)
				cbDur += time.Since(started)
				ndirs++
				if err != nil {
					return err
				}
			}
			pageToken = resp.NextPageToken
		}
	})
	var avgAPIDur time.Duration
	if nrecvs > 0 {
		avgAPIDur = apiDur / time.Duration(nrecvs)
	}
	var avgCBDur time.Duration
	if ndirs > 0 {
		avgCBDur = cbDur / time.Duration(ndirs)
	}
	clog.Infof(ctx, "walkdir %s api %d %s avg:%s dir %d cb %s avg:%s",
		d, nrecvs, apiDur, avgAPIDur, ndirs, cbDur, avgCBDur)
	return err
}
