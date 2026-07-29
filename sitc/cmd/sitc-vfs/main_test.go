// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"os"
	"testing"
)

func TestCheckDigestFunction(t *testing.T) {
	for _, tc := range []struct {
		name    string
		wantErr bool
	}{
		{"", false},       // empty means the reapi default, sha256
		{"sha256", false}, // explicitly sha256
		{"blake3", true},
		{"sha1", true},
		{"SHA256", true}, // case-sensitive: reapi uses the lowercase name
	} {
		err := checkDigestFunction(tc.name)
		if (err != nil) != tc.wantErr {
			t.Errorf("checkDigestFunction(%q) err = %v, wantErr = %v", tc.name, err, tc.wantErr)
		}
	}
}

func TestStartupGate(t *testing.T) {
	for _, tc := range []struct {
		name    string
		data    []byte
		wantErr bool
	}{
		{"release", []byte{1}, false},
		{"EOF", nil, true},
		{"wrong byte", []byte{2}, true},
		{"extra byte", []byte{1, 1}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(tc.data); err != nil {
				t.Fatal(err)
			}
			_ = w.Close()
			err = waitStartupGate(int(r.Fd()))
			if (err != nil) != tc.wantErr {
				t.Errorf("waitStartupGate = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}
