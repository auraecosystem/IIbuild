// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package server

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.chromium.org/build/hashigo/digest"
	"go.chromium.org/build/siso/blob"
	"go.chromium.org/build/siso/path"
	"go.chromium.org/build/siso/reapi/merkletree"
	"go.chromium.org/build/siso/toolsupport/cartfsutil"
	pb "go.chromium.org/build/siso/toolsupport/cartfsutil/proto/server"
)

// stubCartfs answers GetState and RegisterFiles without any VFS behind it.
// RegisterFiles echoes an error entry per file so the response size scales
// with the request, giving the storm real volume in both directions.
type stubCartfs struct {
	pb.UnimplementedCartfsServer
	mountPoint string
	// delay simulates slow handlers (treeMu contention, FUSE traffic, GC
	// pauses on a machine saturated by the build). Slow consumption lets
	// unread request bytes pile up to the flow-control windows, which is
	// what fills the socket buffers in the real hang.
	delay time.Duration
}

func (s *stubCartfs) GetState(ctx context.Context, req *pb.GetStateRequest) (*pb.GetStateResponse, error) {
	return &pb.GetStateResponse{MountPoint: s.mountPoint}, nil
}

func (s *stubCartfs) RegisterFiles(ctx context.Context, req *pb.RegisterFilesRequest) (*pb.RegisterFilesResponse, error) {
	if s.delay > 0 {
		time.Sleep(s.delay)
	}
	resp := &pb.RegisterFilesResponse{}
	for _, reg := range req.Registrations {
		resp.Errors = append(resp.Errors, &pb.RegistrationError{
			Path:         reg.Path,
			ErrorMessage: "stub: not registered",
		})
	}
	return resp, nil
}

// TestTransportWedgeUnderStorm reproduces the RegisterFiles build hang: a
// storm of concurrent unary RPCs in both directions over a unix socket must
// keep making progress. With gRPC's default BDP-grown flow-control windows
// the HTTP/2 transport can deadlock against the small unix socket buffers
// (both loopy writers block on a full socket, both readers throttle on the
// control-frame limit), which showed up as siso hanging in RegisterFiles.
//
// The deadlock window depends on control frames queueing up behind a blocked
// writer, so the storm runs in a child process with gRPC's control-buffer
// throttle limit lowered from 100 to 2. That makes the reader throttle on
// the slightest backlog and turns an intermittent production hang into a
// reliable failure. The fix must hold even at this setting: it keeps the
// writer from ever blocking, so the queue always drains.
func TestTransportWedgeUnderStorm(t *testing.T) {
	if testing.Short() {
		t.Skip("storm test; skipped in short mode")
	}
	if os.Getenv("SITC_WEDGE_STORM_CHILD") == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestTransportWedgeUnderStorm$", "-test.v")
		cmd.Env = append(os.Environ(),
			"SITC_WEDGE_STORM_CHILD=1",
			"GRPC_GO_EXPERIMENTAL_CONTROL_BUFFER_THROTTLE_LIMIT=2")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("storm child failed: %v\n%s", err, out)
		}
		return
	}
	// The socket path must stay under the unix limit of ~108 bytes;
	// t.TempDir() under /tmp is short enough.
	sockDir := t.TempDir()
	sockPath := filepath.Join(sockDir, "s")

	lis, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	grpcServer := NewGRPCServer()
	pb.RegisterCartfsServer(grpcServer, &stubCartfs{mountPoint: sockDir, delay: 10 * time.Millisecond})
	go func() { _ = grpcServer.Serve(lis) }()
	defer grpcServer.Stop()

	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	client, err := cartfsutil.New(ctx, "unix://"+sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	var calls atomic.Int64
	storm := func(workers, batch int, d time.Duration) error {
		sctx, scancel := context.WithCancel(ctx)
		defer scancel()
		var wg sync.WaitGroup
		errc := make(chan error, workers)
		for w := range workers {
			wg.Go(func() {
				for i := 0; sctx.Err() == nil; i++ {
					entries := make([]*cartfsutil.Registration, batch)
					for j := range batch {
						name := fmt.Sprintf("out/gen/w%d/i%d/f%d.o", w, i, j)
						entries[j] = &cartfsutil.Registration{
							Entry: merkletree.Entry{
								Name: path.Path(name),
								Data: blob.FromBytes(digest.SHA256, name, fmt.Appendf(nil, "%d/%d/%d", w, i, j)),
							},
							Urgency: cartfsutil.UrgencyOnAccess,
						}
					}
					// The stub fails every file; only transport errors matter.
					if err := client.RegisterFiles(sctx, sockDir, entries); err != nil && sctx.Err() == nil {
						errc <- err
						return
					}
					calls.Add(1)
				}
			})
		}
		// Progress watchdog: the storm must never stop completing calls.
		deadline := time.After(d)
		last := calls.Load()
		wedged := time.Duration(0)
	loop:
		for {
			select {
			case err := <-errc:
				scancel()
				wg.Wait()
				return err
			case <-time.After(time.Second):
				cur := calls.Load()
				if cur != last {
					last, wedged = cur, 0
					continue
				}
				wedged += time.Second
				if wedged >= 8*time.Second {
					buf := make([]byte, 1<<20)
					n := runtime.Stack(buf, true)
					t.Logf("client goroutines at wedge:\n%s", buf[:n])
					scancel()
					wg.Wait()
					return fmt.Errorf("no RegisterFiles completed for %v (total %d): transport wedged", wedged, cur)
				}
			case <-deadline:
				break loop
			}
		}
		scancel()
		wg.Wait()
		return nil
	}

	// Mimics the real hang profile: thousands of tiny concurrent RPCs
	// (siso registers outputs in batches of ~2), then fewer, larger batches
	// that put hundreds of KB in flight in both directions at once.
	phases := []struct {
		name    string
		workers int
		batch   int
		d       time.Duration
	}{
		{"tiny-batch", 2000, 2, 15 * time.Second},
		{"big-batch", 256, 500, 15 * time.Second},
		{"bulk", 512, 5000, 15 * time.Second},
	}
	for _, ph := range phases {
		before := calls.Load()
		t0 := time.Now()
		if err := storm(ph.workers, ph.batch, ph.d); err != nil {
			t.Fatalf("%s storm: %v", ph.name, err)
		}
		t.Logf("%s: %d calls in %v", ph.name, calls.Load()-before, time.Since(t0).Round(time.Millisecond))
	}
}
