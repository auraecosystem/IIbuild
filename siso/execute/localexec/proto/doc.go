// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package proto is a protocol buffer message for localexec.
package proto

//go:generate ../../../scripts/gen_protoc-gen-go
//go:generate ../../../scripts/copy_google_protobuf.sh
//go:generate protoc -I. --go_out=. --go_opt=paths=source_relative,Mgoogle/protobuf/timestamp.proto=google.golang.org/protobuf/types/known/timestamppb;timestamppb,Mgoogle/protobuf/duration.proto=google.golang.org/protobuf/types/known/durationpb;durationpb --go-grpc_out=. --go-grpc_opt=paths=source_relative localexec.proto
//go:generate rm -rf google
