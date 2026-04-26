// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package localexec_test

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/digest"
	"go.chromium.org/build/kajiya/execution/localexec"
	"go.chromium.org/build/kajiya/execution/model"
)

// TestExecuteKillsLongRunningAction runs an action that would otherwise
// sleep for 10 minutes and asserts that the executor's per-action timeout
// kills it within seconds, returning a *model.TimeoutError. This is the
// real load-bearing assertion: that exec.CommandContext actually kills the
// child process when the deadline fires, so a misbehaving action cannot
// pin an executor slot indefinitely.
func TestExecuteKillsLongRunningAction(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("localexec.New requires nsjail (Linux-only)")
	}
	if _, err := exec.LookPath("nsjail"); err != nil {
		t.Skip("nsjail not in PATH")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not in PATH (image repository requires it)")
	}

	ctx := context.Background()
	baseDir := t.TempDir()

	cas, err := blobstore.New(ctx, filepath.Join(baseDir, "cas"), true)
	if err != nil {
		t.Fatalf("create CAS: %v", err)
	}

	// 200ms default timeout. The action does not set Action.timeout, so
	// the executor's default applies.
	executor, err := localexec.New(filepath.Join(baseDir, "exec"), cas, localexec.OverlayFS, true, false, 200*time.Millisecond)
	if err != nil {
		t.Fatalf("create executor: %v", err)
	}
	t.Cleanup(func() { _ = executor.Close() })

	actionDigest := putSleepAction(t, cas, 600 /* seconds */, nil /* no Action.timeout */)
	action, err := model.LoadAction(actionDigest, cas)
	if err != nil {
		t.Fatalf("load action: %v", err)
	}

	start := time.Now()
	ar, err := executor.Execute(action, model.ExecuteOptions{})
	elapsed := time.Since(start)

	if ar != nil {
		t.Errorf("Execute returned a non-nil ActionResult on timeout; want nil with TimeoutError carrying the partial result")
	}
	var toErr *model.TimeoutError
	if !errors.As(err, &toErr) {
		t.Fatalf("Execute err = %v, want *model.TimeoutError", err)
	}
	if toErr.Result == nil {
		t.Errorf("TimeoutError.Result is nil; want partial ActionResult")
	}
	if toErr.Timeout != 200*time.Millisecond {
		t.Errorf("TimeoutError.Timeout = %s, want 200ms", toErr.Timeout)
	}
	// Generous upper bound: nsjail startup + sandbox prep on a slow CI
	// runner can add several hundred ms, but anything close to the 600s
	// the action would otherwise sleep for indicates the kill didn't fire.
	if elapsed > 30*time.Second {
		t.Errorf("Execute took %s; expected the timeout to kill the process much sooner", elapsed)
	}
}

// TestExecuteHonorsActionTimeout verifies that a per-Action timeout
// shorter than the executor default takes precedence: the action sets
// Action.timeout=200ms, executor default is 1h. We must still kill at
// 200ms, and the TimeoutError must report the Action's timeout.
func TestExecuteHonorsActionTimeout(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("localexec.New requires nsjail (Linux-only)")
	}
	if _, err := exec.LookPath("nsjail"); err != nil {
		t.Skip("nsjail not in PATH")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not in PATH (image repository requires it)")
	}

	ctx := context.Background()
	baseDir := t.TempDir()

	cas, err := blobstore.New(ctx, filepath.Join(baseDir, "cas"), true)
	if err != nil {
		t.Fatalf("create CAS: %v", err)
	}

	executor, err := localexec.New(filepath.Join(baseDir, "exec"), cas, localexec.OverlayFS, true, false, 1*time.Hour)
	if err != nil {
		t.Fatalf("create executor: %v", err)
	}
	t.Cleanup(func() { _ = executor.Close() })

	actionTimeout := durationpb.New(200 * time.Millisecond)
	actionDigest := putSleepAction(t, cas, 600, actionTimeout)
	action, err := model.LoadAction(actionDigest, cas)
	if err != nil {
		t.Fatalf("load action: %v", err)
	}

	start := time.Now()
	_, err = executor.Execute(action, model.ExecuteOptions{})
	elapsed := time.Since(start)

	var toErr *model.TimeoutError
	if !errors.As(err, &toErr) {
		t.Fatalf("Execute err = %v, want *model.TimeoutError", err)
	}
	if toErr.Timeout != 200*time.Millisecond {
		t.Errorf("TimeoutError.Timeout = %s, want 200ms (Action.timeout, not executor default)", toErr.Timeout)
	}
	if elapsed > 30*time.Second {
		t.Errorf("Execute took %s; expected Action.timeout to kill the process much sooner", elapsed)
	}
}

// TestNewRejectsNonPositiveDefaultTimeout: a zero or negative default
// timeout would silently mean "kill immediately"; reject it at construction
// so the misconfiguration surfaces at startup rather than on the first
// action.
func TestNewRejectsNonPositiveDefaultTimeout(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("localexec.New requires nsjail (Linux-only)")
	}
	if _, err := exec.LookPath("nsjail"); err != nil {
		t.Skip("nsjail not in PATH")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not in PATH (image repository requires it)")
	}

	ctx := context.Background()
	baseDir := t.TempDir()
	cas, err := blobstore.New(ctx, filepath.Join(baseDir, "cas"), true)
	if err != nil {
		t.Fatalf("create CAS: %v", err)
	}

	for _, d := range []time.Duration{0, -1 * time.Second} {
		if _, err := localexec.New(filepath.Join(baseDir, "exec"), cas, localexec.OverlayFS, true, false, d); err == nil {
			t.Errorf("localexec.New(defaultTimeout=%s) succeeded; want error", d)
		}
	}
}

// TestExecutePopulatesTimingMetadata runs a trivial action and asserts that
// the result's ExecutedActionMetadata is filled in with a non-empty worker
// name, the queued_timestamp the caller passed in, and a plausibly-ordered
// chain of phase timestamps. This is what BES timing dashboards consume.
func TestExecutePopulatesTimingMetadata(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("localexec.New requires nsjail (Linux-only)")
	}
	if _, err := exec.LookPath("nsjail"); err != nil {
		t.Skip("nsjail not in PATH")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not in PATH (image repository requires it)")
	}

	ctx := context.Background()
	baseDir := t.TempDir()

	cas, err := blobstore.New(ctx, filepath.Join(baseDir, "cas"), true)
	if err != nil {
		t.Fatalf("create CAS: %v", err)
	}

	executor, err := localexec.New(filepath.Join(baseDir, "exec"), cas, localexec.OverlayFS, true, false, time.Minute)
	if err != nil {
		t.Fatalf("create executor: %v", err)
	}
	t.Cleanup(func() { _ = executor.Close() })

	// /bin/true exits immediately with code 0; perfect for asserting on
	// metadata without dragging in test fixtures.
	actionDigest := putTrueAction(t, cas)
	action, err := model.LoadAction(actionDigest, cas)
	if err != nil {
		t.Fatalf("load action: %v", err)
	}

	queuedAt := time.Now()
	ar, err := executor.Execute(action, model.ExecuteOptions{QueuedTimestamp: queuedAt})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if ar.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0", ar.ExitCode)
	}

	md := ar.ExecutionMetadata
	if md == nil {
		t.Fatal("ExecutionMetadata is nil")
	}
	if md.Worker == "" {
		t.Error("Worker is empty; want a non-empty worker identifier")
	}

	// queued_timestamp should round-trip what the caller supplied.
	if md.QueuedTimestamp == nil {
		t.Fatal("QueuedTimestamp is nil")
	}
	if got, want := md.QueuedTimestamp.AsTime(), queuedAt; !got.Equal(want) {
		t.Errorf("QueuedTimestamp = %s, want %s", got, want)
	}

	// All phase boundaries must be set and weakly monotonically increasing.
	stamps := []struct {
		name string
		t    time.Time
	}{
		{"queued", md.QueuedTimestamp.AsTime()},
		{"worker_start", asTime(t, md.WorkerStartTimestamp)},
		{"input_fetch_start", asTime(t, md.InputFetchStartTimestamp)},
		{"input_fetch_completed", asTime(t, md.InputFetchCompletedTimestamp)},
		{"execution_start", asTime(t, md.ExecutionStartTimestamp)},
		{"execution_completed", asTime(t, md.ExecutionCompletedTimestamp)},
		{"output_upload_start", asTime(t, md.OutputUploadStartTimestamp)},
		{"output_upload_completed", asTime(t, md.OutputUploadCompletedTimestamp)},
		{"worker_completed", asTime(t, md.WorkerCompletedTimestamp)},
	}
	for i := 1; i < len(stamps); i++ {
		prev, cur := stamps[i-1], stamps[i]
		if cur.t.Before(prev.t) {
			t.Errorf("%s (%s) is before %s (%s)", cur.name, cur.t, prev.name, prev.t)
		}
	}
}

// asTime fails the test if ts is nil; otherwise returns ts.AsTime().
func asTime(t *testing.T, ts *timestamppb.Timestamp) time.Time {
	t.Helper()
	if ts == nil {
		t.Fatal("timestamp is nil")
	}
	return ts.AsTime()
}

// putTrueAction stores a self-contained Action that runs `/bin/true` (exits
// immediately with status 0) with no inputs or outputs. Returns the action
// digest.
func putTrueAction(t *testing.T, cas *blobstore.ContentAddressableStorage) digest.Digest {
	t.Helper()
	put := func(m proto.Message) *repb.Digest {
		t.Helper()
		b, err := proto.Marshal(m)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		d, err := cas.Put(b)
		if err != nil {
			t.Fatalf("put: %v", err)
		}
		return d.ToProto()
	}

	rootDigest := put(&repb.Directory{})
	cmdDigest := put(&repb.Command{Arguments: []string{"/bin/true"}})
	actionPb := put(&repb.Action{
		CommandDigest:   cmdDigest,
		InputRootDigest: rootDigest,
	})
	d, err := digest.NewFromProto(actionPb)
	if err != nil {
		t.Fatalf("parse action digest: %v", err)
	}
	return d
}

// putSleepAction stores a self-contained Action that runs `/bin/sleep <n>`
// on the host, with optional Action.timeout. Returns the action digest.
func putSleepAction(t *testing.T, cas *blobstore.ContentAddressableStorage, sleepSeconds int, timeout *durationpb.Duration) digest.Digest {
	t.Helper()
	put := func(m proto.Message) *repb.Digest {
		t.Helper()
		b, err := proto.Marshal(m)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		d, err := cas.Put(b)
		if err != nil {
			t.Fatalf("put: %v", err)
		}
		return d.ToProto()
	}

	rootDigest := put(&repb.Directory{})
	cmdDigest := put(&repb.Command{
		Arguments: []string{"/bin/sleep", strconv.Itoa(sleepSeconds)},
	})
	actionPb := put(&repb.Action{
		CommandDigest:   cmdDigest,
		InputRootDigest: rootDigest,
		Timeout:         timeout,
	})
	d, err := digest.NewFromProto(actionPb)
	if err != nil {
		t.Fatalf("parse action digest: %v", err)
	}
	return d
}

