// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package osfs

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.chromium.org/build/siso/reapi/digest"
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
	// Tighten the per-call thresholds so the test runs fast.
	setFirstByteTimeout(t, 100*time.Millisecond)
	ofs := New(context.Background(), "test", Option{})
	target := filepath.Join(t.TempDir(), "out.bin")

	// timeout=10s for the existing no-ops watchdog so it can't be the
	// thing that fires; we want to assert specifically that the new
	// pre-first-byte watchdog cancels.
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
	// Pre-first-byte timeout is 50ms; the prompt source returns data
	// immediately, so the timeout must NOT fire and the write must
	// complete normally.
	setFirstByteTimeout(t, 50*time.Millisecond)
	ofs := New(context.Background(), "test", Option{})
	target := filepath.Join(t.TempDir(), "out.bin")
	body := []byte("hello world")
	err := ofs.WriteDigestData(context.Background(), target, promptSource{body: body}, 0o600, 10*time.Second)
	if err != nil {
		t.Fatalf("WriteDigestData: %v", err)
	}
}

func TestWriteDigestData_FirstByteTimeout_Disabled(t *testing.T) {
	// FirstByteTimeout=0 must skip the pre-first-byte watchdog
	// entirely. A stalled source then falls back to the existing
	// no-ops watchdog at the caller-supplied timeout.
	setFirstByteTimeout(t, 0)
	ofs := New(context.Background(), "test", Option{})
	target := filepath.Join(t.TempDir(), "out.bin")
	err := ofs.WriteDigestData(context.Background(), target, stallingSource{}, 0o600, 100*time.Millisecond)
	if err == nil {
		t.Fatalf("WriteDigestData: nil err with both watchdogs nominally active")
	}
	// With FirstByteTimeout disabled, the existing watchdog should
	// be the one that fires, not the new one.
	if strings.Contains(err.Error(), "no first byte") {
		t.Errorf("FirstByteTimeout=0 but pre-first-byte watchdog fired anyway: %v", err)
	}
	if !strings.Contains(err.Error(), "no ops in 100ms") {
		t.Errorf("expected existing no-ops watchdog to fire, got: %v", err)
	}
}

// setFirstByteTimeout sets the package-level FirstByteTimeout and
// schedules its restoration via t.Cleanup.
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

// Silence unused-import warnings if the digest import isn't referenced
// transitively through the test sources above.
var _ = digest.Digest{}
