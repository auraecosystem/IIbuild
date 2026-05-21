// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package osfs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"

	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/firstbyte"
)

// stallingSource is a digest.Source whose Reader.Read blocks until the
// per-call ctx is cancelled. Models a wedged ByteStream Read where the
// server has accepted the stream but no DATA frames are arriving.
type stallingSource struct{}

func (stallingSource) Open(ctx context.Context) (io.ReadCloser, error) {
	return &stallingReader{ctx: ctx}, nil
}

func (stallingSource) String() string { return "stalling-source" }

type stallingReader struct {
	ctx context.Context
}

func (r *stallingReader) Read(_ []byte) (int, error) {
	<-r.ctx.Done()
	return 0, r.ctx.Err()
}

func (r *stallingReader) Close() error { return nil }

// promptSource returns the given content immediately on the first
// Read. Used to verify the pre-first-byte watchdog stands down once
// data starts flowing.
type promptSource struct{ body []byte }

func (p promptSource) Open(_ context.Context) (io.ReadCloser, error) {
	return &promptReader{body: p.body}, nil
}
func (promptSource) String() string { return "prompt-source" }

type promptReader struct {
	body []byte
	pos  int
}

func (r *promptReader) Read(buf []byte) (int, error) {
	if r.pos >= len(r.body) {
		return 0, io.EOF
	}
	n := copy(buf, r.body[r.pos:])
	r.pos += n
	return n, nil
}
func (r *promptReader) Close() error { return nil }

func TestWriteDigestData_FirstByteTimeout_Fires(t *testing.T) {
	setFirstByteTimeout(t, 100*time.Millisecond)
	ofs := New(context.Background(), "test", Option{})
	target := filepath.Join(t.TempDir(), "out.bin")

	// timeout=10s so the no-ops watchdog can't be the one to fire.
	err := ofs.WriteDigestData(context.Background(), target, stallingSource{}, 0o600, 10*time.Second)
	if err == nil {
		t.Fatalf("WriteDigestData: nil err on stalled source")
	}
	if !strings.Contains(err.Error(), "no first byte in 100ms") {
		t.Errorf("err did not name the pre-first-byte watchdog: %v", err)
	}
	st, ok := status.FromError(unwrap(err))
	if !ok {
		t.Fatalf("error is not a status: %v", err)
	}
	if st.Code() != codes.Aborted {
		t.Errorf("status code = %v, want Aborted (retryable)", st.Code())
	}
}

func TestWriteDigestData_FirstByteTimeout_DoesNotFireWhenDataFlows(t *testing.T) {
	setFirstByteTimeout(t, 50*time.Millisecond)
	ofs := New(context.Background(), "test", Option{})
	target := filepath.Join(t.TempDir(), "out.bin")
	body := []byte("hello world")
	err := ofs.WriteDigestData(context.Background(), target, promptSource{body: body}, 0o600, 10*time.Second)
	if err != nil {
		t.Fatalf("WriteDigestData: %v", err)
	}
}

// signalingSource fires firstbyte.Handler's InPayload inside Open
// (mimicking a decoder that observed the first DATA frame), then
// serves the body lazily.
type signalingSource struct{ body []byte }

func (s signalingSource) Open(ctx context.Context) (io.ReadCloser, error) {
	h := firstbyte.Handler
	rpcCtx := h.TagRPC(ctx, &stats.RPCTagInfo{FullMethodName: "/google.bytestream.ByteStream/Read"})
	h.HandleRPC(rpcCtx, &stats.InPayload{}) // closes firstbyte.Signal
	return io.NopCloser(bytes.NewReader(s.body)), nil
}

func (signalingSource) String() string { return "signaling-source" }

// Watchdog stands down on gRPC InPayload, not user-space Read; a
// source firing InPayload inside Open keeps it quiet.
func TestWriteDigestData_FirstByteSignal_StandsDownWatchdog(t *testing.T) {
	// FBT=25ms; signal fires inside Open, so watchdog must not fire.
	setFirstByteTimeout(t, 25*time.Millisecond)
	ofs := New(context.Background(), "test", Option{})
	target := filepath.Join(t.TempDir(), "out.bin")
	body := []byte("hello world")
	err := ofs.WriteDigestData(context.Background(), target, signalingSource{body: body}, 0o600, 10*time.Second)
	if err != nil {
		t.Fatalf("WriteDigestData: %v", err)
	}
}

// FirstByteTimeout=0 skips the pre-first-byte watchdog; the no-ops
// watchdog at the caller-supplied timeout is the only one armed.
func TestWriteDigestData_FirstByteTimeout_Disabled(t *testing.T) {
	setFirstByteTimeout(t, 0)
	ofs := New(context.Background(), "test", Option{})
	target := filepath.Join(t.TempDir(), "out.bin")
	err := ofs.WriteDigestData(context.Background(), target, stallingSource{}, 0o600, 100*time.Millisecond)
	if err == nil {
		t.Fatalf("WriteDigestData: nil err with both watchdogs nominally active")
	}
	if strings.Contains(err.Error(), "no first byte") {
		t.Errorf("FirstByteTimeout=0 but pre-first-byte watchdog fired anyway: %v", err)
	}
	if !strings.Contains(err.Error(), "no ops in 100ms") {
		t.Errorf("expected existing no-ops watchdog to fire, got: %v", err)
	}
}

// setFirstByteTimeout sets FirstByteTimeout and restores via t.Cleanup.
func setFirstByteTimeout(t *testing.T, v time.Duration) {
	t.Helper()
	old := FirstByteTimeout
	FirstByteTimeout = v
	t.Cleanup(func() { FirstByteTimeout = old })
}

func unwrap(err error) error {
	for {
		u := errors.Unwrap(err)
		if u == nil {
			return err
		}
		err = u
	}
}

var _ = digest.Digest{}
