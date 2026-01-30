// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package daemonize

import (
	"bytes"
	"encoding/binary"
	"io"
	"reflect"
	"syscall"
	"testing"
)

func TestReadWriteMsg_RoundTrip(t *testing.T) {
	tests := []struct {
		name string
		msg  interface{}
	}{
		{
			name: "runRequest",
			msg: &runRequest{
				Version: "test",
				Request: []byte("hello world"),
				Pid:     123,
			},
		},
		{
			name: "runStarting",
			msg: &runStarting{
				VersionMismatch: false,
				Owner:           123,
			},
		},
		{
			name: "runComplete",
			msg: &runComplete{
				ReturnCode: 1,
			},
		},
		{
			name: "signalRequest",
			msg: &signalRequest{
				Signal: syscall.SIGINT,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buf := new(bytes.Buffer)

			if err := WriteMsg(buf, tt.msg); err != nil {
				t.Fatalf("WriteMsg(%v) failed: %v", tt.msg, err)
			}

			received, err := ReadMsg(buf)
			if err != nil {
				t.Fatalf("ReadMsg after WriteMsg(%v) failed: %v", tt.msg, err)
			}

			if !reflect.DeepEqual(received, tt.msg) {
				t.Errorf("ReadMsg got %v, want %v", received, tt.msg)
			}

			// Check for unexpected EOF
			_, err = ReadMsg(buf)
			if err != io.EOF {
				t.Errorf("Expected io.EOF after reading message, got %v", err)
			}
		})
	}
}

func TestReadMsg_UnknownType(t *testing.T) {
	buf := new(bytes.Buffer)
	unknownType := messageType(999)
	if err := binary.Write(buf, binary.LittleEndian, unknownType); err != nil {
		t.Fatalf("Failed to write unknown type: %v", err)
	}

	_, err := ReadMsg(buf)
	if err == nil {
		t.Errorf("Expected error for unknown message type, got nil")
	}
}

func TestWriteMsg_UnsupportedType(t *testing.T) {
	buf := new(bytes.Buffer)
	unsupported := struct{ Name string }{Name: "test"}
	if err := WriteMsg(buf, &unsupported); err == nil {
		t.Errorf("Expected error for unsupported message type, got nil")
	}
}
