// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
	"fmt"
	"math/rand/v2"
	"testing"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/siso/reapi/digest"
)

// TestSingleBlobRequestSize verifies the wire-size math used by
// separateBlobs matches what proto.Size would report for the same
// equivalent message. The math replaced a 4 MB scratch allocation per
// call and must stay byte-accurate or separateBlobs will mis-bucket
// blobs near the limit.
func TestSingleBlobRequestSize(t *testing.T) {
	const instance = "projects/test/instances/default"
	headerCalc := singleBlobBatchHeaderSize(instance)
	headerProto := proto.Size(&rpb.BatchUpdateBlobsRequest{InstanceName: instance})
	if headerCalc != headerProto {
		t.Errorf("instance overhead: math=%d proto=%d", headerCalc, headerProto)
	}
	for _, n := range []int64{0, 1, 127, 128, 255, 256, 4096, 1 << 20, 4*1024*1024 - 1} {
		buf := make([]byte, n)
		d := digest.FromBytes(fmt.Sprintf("blob %d", n), buf).Digest()
		got := singleBlobRequestSize(d)
		full := &rpb.BatchUpdateBlobsRequest{
			InstanceName: instance,
			Requests: []*rpb.BatchUpdateBlobsRequest_Request{
				{Digest: d.Proto(), Data: buf},
			},
		}
		want := proto.Size(full) - headerProto
		if got != want {
			t.Errorf("size n=%d hash=%q: math=%d proto-derived=%d", n, d.Hash, got, want)
		}
	}
}

func TestCreateBatchUpdateBlobsRequests(t *testing.T) {
	ctx := t.Context()
	rnd := rand.NewChaCha8([32]byte{})
	ds := digest.NewStore()
	testdata := func(s string, n int64) digest.Data {
		buf := make([]byte, n)
		rnd.Read(buf)
		return digest.FromBytes(s, buf)
	}
	ds.Set(testdata("data 0", 512*1024))
	for i := 1; i < 15; i++ {
		ds.Set(testdata(fmt.Sprintf("data %d", i), 1024*1024))
	}
	uploadOps := make(map[digest.Digest]*uploadOp)
	for _, d := range ds.List() {
		uploadOps[d] = newUploadOp()
	}
	sizeLimit := int64(10 * 1024 * 1024)
	numLimit := 10
	blobsReqs, missingBlobs := blobsToUpload(ctx, ds.List(), ds, sizeLimit)
	batchReqs := createBatchUpdateBlobsRequests("projects/test/instances/default_instannce", blobsReqs, sizeLimit, numLimit)
	nBatches := 0
	for batchReq := range batchReqs {
		size := int64(proto.Size(batchReq))
		num := len(batchReq.Requests)
		t.Logf("size=%d num=%d", size, num)
		if size > sizeLimit || num > numLimit {
			t.Errorf("size=%d num=%d; exceeds limit size=%d num=%d", size, num, sizeLimit, numLimit)
		}
		nBatches++
	}
	if nBatches != 2 {
		t.Errorf("too many batch requests %d; want 2", nBatches)
	}
	if m := missingBlobs.Size(); m != 0 {
		t.Errorf("missingBlobs=%d; want=0", m)
	}
}
