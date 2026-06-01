// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build !windows

package localexec

import (
	"os"
	"syscall"
	"time"

	pb "go.chromium.org/build/siso/execute/localexec/proto"
	"google.golang.org/protobuf/types/known/durationpb"
)

func setUsageMetadata(state *os.ProcessState, md *pb.LocalExecMetadata) {
	if state == nil {
		return
	}
	usage, ok := state.SysUsage().(*syscall.Rusage)
	if !ok || usage == nil {
		return
	}
	md.Utime = durationpb.New(time.Duration(usage.Utime.Nano()))
	md.Stime = durationpb.New(time.Duration(usage.Stime.Nano()))
	md.MaxRss = int64(usage.Maxrss)
}
