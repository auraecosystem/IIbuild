// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package proto is a protocol buffer message for localexec.
package proto

//go:generate ../../../scripts/install-protoc-gen-go protoc -I. --go_out=. --go_opt=paths=source_relative --go-grpc_out=. --go-grpc_opt=paths=source_relative localexec.proto
