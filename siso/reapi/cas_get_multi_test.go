// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi_test

import (
	"testing"

	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/reapitest"
)

func TestGetMulti(t *testing.T) {
	ctx := t.Context()
	fake := &reapitest.Fake{}
	client := reapitest.New(ctx, t, fake)

	// Put test blobs into the fake CAS.
	blobs := make(map[string][]byte)
	var digests []digest.Digest
	for _, content := range []string{"hello", "world", "foo", "bar", "baz"} {
		data := []byte(content)
		d, err := fake.Put(ctx, data)
		if err != nil {
			t.Fatalf("Put(%q) failed: %v", content, err)
		}
		dd := digest.FromProto(d)
		digests = append(digests, dd)
		blobs[dd.Hash] = data
	}

	got, release, err := client.GetMulti(ctx, digests)
	defer release()
	if err != nil {
		t.Fatalf("GetMulti failed: %v", err)
	}
	if len(got) != len(digests) {
		t.Errorf("GetMulti returned %d blobs, want %d", len(got), len(digests))
	}
	for _, d := range digests {
		data, ok := got[d]
		if !ok {
			t.Errorf("GetMulti missing digest %s", d)
			continue
		}
		want := blobs[d.Hash]
		if string(data) != string(want) {
			t.Errorf("GetMulti[%s] = %q, want %q", d, data, want)
		}
	}
}

func TestGetMulti_Empty(t *testing.T) {
	ctx := t.Context()
	fake := &reapitest.Fake{}
	client := reapitest.New(ctx, t, fake)

	got, release, err := client.GetMulti(ctx, nil)
	defer release()
	if err != nil {
		t.Fatalf("GetMulti(nil) failed: %v", err)
	}
	if got != nil {
		t.Errorf("GetMulti(nil) = %v, want nil", got)
	}
}

func TestGetMulti_DedupDigests(t *testing.T) {
	ctx := t.Context()
	fake := &reapitest.Fake{}
	client := reapitest.New(ctx, t, fake)

	data := []byte("duplicate content")
	d, err := fake.Put(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	dd := digest.FromProto(d)
	got, release, err := client.GetMulti(ctx, []digest.Digest{dd, dd, dd})
	defer release()
	if err != nil {
		t.Fatalf("GetMulti failed: %v", err)
	}
	if string(got[dd]) != string(data) {
		t.Errorf("GetMulti[%s] = %q, want %q", dd, got[dd], data)
	}
}
