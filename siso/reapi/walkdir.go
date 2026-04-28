// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
	"context"
	"fmt"
	"io"
	"path"
	"time"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/retry"
)

func (c *Client) WalkDir(ctx context.Context, d digest.Digest, fn func(dname string, dir *rpb.Directory, err error) error) error {
	casClient := rpb.NewContentAddressableStorageClient(c.casConn)
	var pageToken string
	m := make(map[digest.Digest]string) // digest -> dname
	m[d] = ""
	var dur time.Duration
	var ncb int
	err := retry.Do(ctx, func() error {
		started := time.Now()
		stream, err := casClient.GetTree(ctx, &rpb.GetTreeRequest{
			InstanceName: c.opt.Instance,
			RootDigest:   d.Proto(),
			PageToken:    pageToken,
		})
		if err != nil {
			return err
		}
		fmt.Printf("GetTree %s\n", time.Since(started))
		for {
			started = time.Now()
			resp, err := stream.Recv()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			rdur := time.Since(started)
			fmt.Printf("resp %d in %s avg:%s\n", len(resp.Directories), rdur, rdur/time.Duration(len(resp.Directories)))
			started = time.Now()
			for _, dir := range resp.Directories {
				dd, derr := digest.FromProtoMessage(dir)
				if err != nil {
					return derr
				}
				dname := m[dd.Digest()]
				for _, subdir := range dir.Directories {
					m[digest.FromProto(subdir.Digest)] = path.Join(dname, subdir.Name)
				}
				ncb++
				err = fn(dname, dir, err)
				if err != nil {
					return err
				}
			}
			dur += time.Since(started)
			pageToken = resp.NextPageToken
		}
	})
	fmt.Printf("callback %d %s avg:%s\n", ncb, dur, dur/time.Duration(ncb))
	return err
}
