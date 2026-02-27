// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi_test

import (
	"testing"

	"go.chromium.org/build/siso/auth/cred"
	"go.chromium.org/build/siso/reapi"
	"go.chromium.org/build/siso/reapi/native"
	"go.chromium.org/build/siso/reapi/reapiopts"
	"go.chromium.org/build/siso/reapi/reapitest"
	"go.chromium.org/build/siso/reapi/sdkclient"
)

func TestNew(t *testing.T) {
	ctx := t.Context()
	fake := &reapitest.Fake{}
	addr := reapitest.NewServerAddr(ctx, t, fake)
	opt := reapiopts.Option{
		Address:  addr,
		Instance: "projects/siso-test/instances/default_instance",
		Insecure: true,
	}

	t.Run("default", func(t *testing.T) {
		client, err := reapi.New(ctx, cred.Cred{}, opt)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		if _, ok := client.(*native.Client); !ok {
			t.Errorf("expected *native.Client, got %T", client)
		}
	})

	t.Run("sdk", func(t *testing.T) {
		sdkOpt := opt
		sdkOpt.UseSDKClient = true
		client, err := reapi.New(ctx, cred.Cred{}, sdkOpt)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		if _, ok := client.(*sdkclient.Client); !ok {
			t.Errorf("expected *sdkclient.Client, got %T", client)
		}
	})
}
