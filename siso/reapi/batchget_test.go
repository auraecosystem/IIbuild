// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi_test

import (
	"bytes"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.chromium.org/build/hashigo/digest"

	"go.chromium.org/build/siso/reapi/reapitest"
)

func TestBatchGet(t *testing.T) {
	ctx := t.Context()
	fakere := &reapitest.Fake{}
	cl := reapitest.New(ctx, t, fakere)

	blobA := []byte("blob A content")
	blobB := bytes.Repeat([]byte("blob B content "), 100)
	da, err := fakere.CAS.Put(digest.SHA256, blobA)
	if err != nil {
		t.Fatal(err)
	}
	db, err := fakere.CAS.Put(digest.SHA256, blobB)
	if err != nil {
		t.Fatal(err)
	}
	missing := digest.SHA256.FromBytes([]byte("never uploaded"))
	empty := digest.SHA256.FromBytes(nil)

	blobs := []digest.Digest{da, db, missing, empty, da}
	results, err := cl.BatchGet(ctx, blobs, "test")
	if err != nil {
		t.Fatalf("BatchGet: %v", err)
	}
	if got, want := len(results), len(blobs); got != want {
		t.Fatalf("len(results)=%d; want %d", got, want)
	}
	if got, want := results[0].Data, blobA; !bytes.Equal(got, want) || results[0].Err != nil {
		t.Errorf("results[0]=%q,%v; want %q,nil", got, results[0].Err, want)
	}
	if got, want := results[1].Data, blobB; !bytes.Equal(got, want) || results[1].Err != nil {
		t.Errorf("results[1]=%q,%v; want %q,nil", got, results[1].Err, want)
	}
	if got, want := status.Code(results[2].Err), codes.NotFound; got != want {
		t.Errorf("results[2] code=%v (%v); want %v", got, results[2].Err, want)
	}
	if results[3].Err != nil || len(results[3].Data) != 0 {
		t.Errorf("results[3]=%q,%v; want empty,nil", results[3].Data, results[3].Err)
	}
	if got, want := results[4].Data, blobA; !bytes.Equal(got, want) || results[4].Err != nil {
		t.Errorf("results[4]=%q,%v; want %q,nil (duplicate digest)", got, results[4].Err, want)
	}
}
