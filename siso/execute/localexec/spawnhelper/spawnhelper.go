// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

// Package spawnhelper implements a small, long-lived "spawn helper" subprocess
// that fork+execs local build actions on behalf of Siso.
//
// Why: Go's os/exec on Darwin (and most Unix) uses fork()+execve(). Forking the
// main Siso process is expensive because Siso has a large (~20GB) heap: fork()
// copy-on-write marks the entire address space, and every subsequent write by
// Siso's own threads (GC, allocation, scandeps) takes a COW page fault. On
// macOS 26.4 those COW faults resolve through a contended kernel path
// (vm_object_collapse/vm_page_rename under a VM lock, mediated by SPTM), pinning
// the machine at ~90% system CPU and roughly doubling build wall time.
//
// The spawn helper is a tiny process (re-exec of the Siso binary with no large
// heap). Siso asks it to spawn local actions over a Unix socket, passing the
// child's stdio file descriptors via SCM_RIGHTS. The big Siso process therefore
// never fork()s, so its heap is never COW-marked and the regression is avoided.
// This is the "localexec-server" pattern Goma/gomax used (see the comment in
// hashfs/osfs/writefile_unix.go).
//
// The helper is started lazily on the first local action (see localexec) and
// lives for the rest of the build. It exits when its parent (Siso) dies: Launch
// passes it the read end of a pipe whose write end only Siso holds, so the read
// returns EOF as soon as Siso is gone (see WatchParentDeath). This means no
// explicit shutdown handshake is needed and the helper never outlives Siso.
//
// Console actions (interactive stdin, output teed to the terminal) are not
// routed through the helper; localexec runs those with a direct fork+exec. They
// are rare, so the COW cost is negligible and the console wiring stays simple.
//
// Prototype note / TODO: the helper binds a named Unix socket under $TMPDIR. A
// Cog workspace cannot host a Unix socket, but $TMPDIR is fine. A version that
// must work everywhere should instead pass a connected socketpair to the helper
// via an inherited fd and multiplex requests by ID (no filesystem path needed).
package spawnhelper

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// Request describes a local command to spawn. Three file descriptors
// (stdin, stdout, stderr) are passed out-of-band via SCM_RIGHTS.
type Request struct {
	// Path is the executable to run. os.StartProcess does not search PATH, so
	// the client resolves bare names via PATH before sending them (matching
	// exec.Command); a name that already contains a path separator is passed
	// through verbatim and resolved relative to Dir when the helper execs.
	Path string
	Argv []string
	Env  []string
	Dir  string
	// OOMScoreAdj, if non-nil, is written to the child's oom_score_adj after it
	// starts (Linux only; ignored on other platforms).
	OOMScoreAdj *int
}

// Rusage is a portable subset of syscall.Rusage carried over the wire.
type Rusage struct {
	MaxRSS     int64
	Majflt     int64
	Inblock    int64
	Oublock    int64
	UtimeNanos int64
	StimeNanos int64
}

// Result is the outcome of a spawned command.
type Result struct {
	// ExitCode is the process exit code, or -1 if it was terminated by a
	// signal or did not exit normally (matches os.ProcessState.ExitCode()).
	ExitCode int32
	Rusage   *Rusage
}

// wire messages.
type startReply struct {
	Pid int
	Err string
}

type waitReply struct {
	ExitCode int32
	Rusage   *Rusage
	Err      string
}

// ---------- helper (server) side ----------

// Serve accepts connections on lis and spawns a command per connection until
// ctx is cancelled or lis is closed. It is meant to run in the small helper
// process started by Launch.
func Serve(ctx context.Context, lis *net.UnixListener) error {
	go func() {
		<-ctx.Done()
		_ = lis.Close()
	}()
	for {
		conn, err := lis.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go handleConn(conn)
	}
}

func handleConn(conn *net.UnixConn) {
	defer conn.Close()
	req, files, err := recvRequest(conn)
	for _, f := range files {
		// Ensure we always drop our copies of the passed fds; the child keeps
		// its own dup'd copies after StartProcess.
		defer func(f *os.File) { _ = f.Close() }(f)
	}
	enc := json.NewEncoder(conn)
	if err != nil {
		_ = enc.Encode(startReply{Err: fmt.Sprintf("recv request: %v", err)})
		return
	}

	attr := &os.ProcAttr{
		Dir:   req.Dir,
		Env:   req.Env,
		Files: files, // [stdin, stdout, stderr]
	}
	argv0 := req.Path
	if argv0 == "" {
		argv0 = req.Argv[0]
	}
	proc, err := os.StartProcess(argv0, req.Argv, attr)
	if err != nil {
		_ = enc.Encode(startReply{Err: fmt.Sprintf("start %q: %v", req.Argv[0], err)})
		return
	}
	if req.OOMScoreAdj != nil {
		applyOOMScoreAdj(proc.Pid, *req.OOMScoreAdj)
	}
	if err := enc.Encode(startReply{Pid: proc.Pid}); err != nil {
		// Client went away; still reap to avoid a zombie.
		_, _ = proc.Wait()
		return
	}

	st, err := proc.Wait()
	if err != nil {
		_ = enc.Encode(waitReply{ExitCode: -1, Err: err.Error()})
		return
	}
	_ = enc.Encode(waitReply{
		ExitCode: int32(st.ExitCode()),
		Rusage:   rusageFrom(st),
	})
}

func rusageFrom(st *os.ProcessState) *Rusage {
	u, ok := st.SysUsage().(*syscall.Rusage)
	if !ok {
		return nil
	}
	return &Rusage{
		MaxRSS:     int64(u.Maxrss),
		Majflt:     int64(u.Majflt),
		Inblock:    int64(u.Inblock),
		Oublock:    int64(u.Oublock),
		UtimeNanos: u.Utime.Nano(),
		StimeNanos: u.Stime.Nano(),
	}
}

// recvRequest reads a length-prefixed JSON Request plus up to three fds sent via
// SCM_RIGHTS on the first message.
func recvRequest(conn *net.UnixConn) (Request, []*os.File, error) {
	var lenbuf [4]byte
	oob := make([]byte, syscall.CmsgSpace(3*4))
	n, oobn, _, _, err := conn.ReadMsgUnix(lenbuf[:], oob)
	if err != nil {
		return Request{}, nil, err
	}
	if n != 4 {
		return Request{}, nil, fmt.Errorf("short length header: %d", n)
	}
	files := parseFiles(oob[:oobn])
	bodyLen := binary.BigEndian.Uint32(lenbuf[:])
	body := make([]byte, bodyLen)
	if _, err := io.ReadFull(conn, body); err != nil {
		return Request{}, files, fmt.Errorf("read body: %w", err)
	}
	var req Request
	if err := json.Unmarshal(body, &req); err != nil {
		return Request{}, files, fmt.Errorf("unmarshal: %w", err)
	}
	if len(req.Argv) == 0 {
		return Request{}, files, errors.New("empty argv")
	}
	return req, files, nil
}

func parseFiles(oob []byte) []*os.File {
	scms, err := syscall.ParseSocketControlMessage(oob)
	if err != nil || len(scms) == 0 {
		return nil
	}
	fds, err := syscall.ParseUnixRights(&scms[0])
	if err != nil {
		return nil
	}
	files := make([]*os.File, len(fds))
	for i, fd := range fds {
		files[i] = os.NewFile(uintptr(fd), fmt.Sprintf("passed-fd-%d", i))
	}
	return files
}

// ---------- Siso (client) side ----------

// Client talks to a running spawn helper.
type Client struct {
	socketPath string
}

// Run spawns req's command in the helper, wiring stdin/stdout/stderr to the
// given files (nil means /dev/null). It blocks until the command exits. If ctx
// is cancelled, the command is interrupted and then killed, mirroring the
// behaviour of localexec's direct path.
func (c *Client) Run(ctx context.Context, req Request, stdin, stdout, stderr *os.File) (Result, error) {
	files, cleanup, err := normalizeStdio(stdin, stdout, stderr)
	if err != nil {
		return Result{}, err
	}
	defer cleanup()

	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: c.socketPath, Net: "unix"})
	if err != nil {
		return Result{}, fmt.Errorf("dial spawn helper: %w", err)
	}
	defer conn.Close()

	if err := sendRequest(conn, req, files); err != nil {
		return Result{}, fmt.Errorf("send request: %w", err)
	}

	dec := json.NewDecoder(conn)
	var sr startReply
	if err := dec.Decode(&sr); err != nil {
		return Result{}, fmt.Errorf("read start reply: %w", err)
	}
	if sr.Err != "" {
		return Result{}, errors.New(sr.Err)
	}

	// Honour context cancellation by signalling the child by pid (the helper is
	// its parent and will reap it; the signal still reaches it since we share a
	// uid).
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-done:
		case <-ctx.Done():
			_ = syscall.Kill(sr.Pid, syscall.SIGINT)
			select {
			case <-done:
			case <-time.After(time.Second):
				_ = syscall.Kill(sr.Pid, syscall.SIGKILL)
			}
		}
	}()

	var wr waitReply
	if err := dec.Decode(&wr); err != nil {
		return Result{}, fmt.Errorf("read wait reply: %w", err)
	}
	if wr.Err != "" {
		return Result{}, errors.New(wr.Err)
	}
	return Result{ExitCode: wr.ExitCode, Rusage: wr.Rusage}, nil
}

func sendRequest(conn *net.UnixConn, req Request, files [3]*os.File) error {
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(body)))
	fds := []int{int(files[0].Fd()), int(files[1].Fd()), int(files[2].Fd())}
	rights := syscall.UnixRights(fds...)
	// The fds attach to the 4-byte length header (the first bytes of the stream).
	if _, _, err := conn.WriteMsgUnix(hdr[:], rights, nil); err != nil {
		return err
	}
	if _, err := conn.Write(body); err != nil {
		return err
	}
	return nil
}

// normalizeStdio replaces nil files with /dev/null and returns a cleanup that
// closes only the files this function opened.
func normalizeStdio(stdin, stdout, stderr *os.File) (files [3]*os.File, cleanup func(), err error) {
	var opened []*os.File
	cleanup = func() {
		for _, f := range opened {
			_ = f.Close()
		}
	}
	get := func(f *os.File, flag int) (*os.File, error) {
		if f != nil {
			return f, nil
		}
		dn, err := os.OpenFile(os.DevNull, flag, 0)
		if err != nil {
			return nil, err
		}
		opened = append(opened, dn)
		return dn, nil
	}
	if files[0], err = get(stdin, os.O_RDONLY); err != nil {
		cleanup()
		return files, func() {}, err
	}
	if files[1], err = get(stdout, os.O_WRONLY); err != nil {
		cleanup()
		return files, func() {}, err
	}
	if files[2], err = get(stderr, os.O_WRONLY); err != nil {
		cleanup()
		return files, func() {}, err
	}
	return files, cleanup, nil
}

// ---------- launching the helper ----------

// deathFd is the child fd the helper inherits as the read end of the
// parent-death pipe (fd 0,1,2 are stdio; ExtraFiles[0] lands at fd 3).
const deathFd = 3

// deathPipes pins the death-pipe write ends so their os.File finalizers never
// close the underlying fds for the life of the process. See Launch.
var (
	deathPipesMu sync.Mutex
	deathPipes   []*os.File
)

func pinDeathPipe(f *os.File) {
	deathPipesMu.Lock()
	deathPipes = append(deathPipes, f)
	deathPipesMu.Unlock()
}

// Launch starts the spawn helper by re-exec'ing the given executable (the Siso
// binary) as `<executable> spawn-helper -socket <path> -death-fd <n>`. It should
// be called while the parent's heap is still small, so this single fork is
// cheap. The helper lives for the rest of the process: it exits when the
// parent-death pipe's write end closes, which happens when Siso exits.
func Launch(executable string) (*Client, error) {
	dir, err := os.MkdirTemp("", "siso-spawn-helper")
	if err != nil {
		return nil, err
	}
	sock := filepath.Join(dir, "spawn.sock")

	// Parent-death pipe: the helper inherits deathR and watches it; the parent
	// keeps deathW. When the parent dies, deathW closes and the helper's read
	// returns EOF, so the helper cleans up and exits (see WatchParentDeath).
	deathR, deathW, err := os.Pipe()
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}

	cmd := exec.Command(executable, "spawn-helper", "-socket", sock, "-death-fd", fmt.Sprint(deathFd))
	cmd.Stdout = os.Stderr // helper diagnostics go to siso's stderr
	cmd.Stderr = os.Stderr
	cmd.ExtraFiles = []*os.File{deathR} // becomes deathFd in the child
	if err := cmd.Start(); err != nil {
		_ = deathR.Close()
		_ = deathW.Close()
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("start spawn helper: %w", err)
	}
	// The parent does not need the read end after handing it to the child.
	_ = deathR.Close()

	// Wait for the helper to bind the socket (it is ready once we can dial).
	deadline := time.Now().Add(10 * time.Second)
	for {
		conn, derr := net.Dial("unix", sock)
		if derr == nil {
			_ = conn.Close()
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = deathW.Close()
			_ = os.RemoveAll(dir)
			return nil, fmt.Errorf("spawn helper did not become ready: %w", derr)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// The helper is up. Pin deathW so it stays open for the whole process
	// lifetime: otherwise GC could finalize this (now caller-unreferenced)
	// os.File and close the fd, making the helper see a spurious EOF and exit
	// mid-build. The kernel closes deathW on process exit, the signal we want.
	pinDeathPipe(deathW)
	return &Client{socketPath: sock}, nil
}

// Listen creates the helper's listening socket at path. It is used by the
// spawn-helper subcommand.
func Listen(path string) (*net.UnixListener, error) {
	lis, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	return lis.(*net.UnixListener), nil
}

// WatchParentDeath blocks reading the inherited death-pipe fd and returns once
// the parent (Siso) has exited, i.e. the read sees EOF. The spawn-helper
// subcommand calls this and then removes the socket and exits.
func WatchParentDeath(fd int) {
	// The fd was inherited without O_CLOEXEC (Go clears it for ExtraFiles), so
	// set it now; otherwise every local action the helper spawns would inherit
	// this death-pipe read end. (A few actions started in the brief window before
	// this runs would inherit a harmless read-only fd.)
	syscall.CloseOnExec(fd)
	f := os.NewFile(uintptr(fd), "parent-death")
	if f == nil {
		return
	}
	defer f.Close()
	var buf [1]byte
	for {
		// Any non-EOF error (e.g. EINTR) is retried; EOF/closed means the parent
		// is gone. A successful read is unexpected (nothing is written) but also
		// treated as "keep waiting".
		_, err := f.Read(buf[:])
		if err == io.EOF || errors.Is(err, os.ErrClosed) {
			return
		}
		if err != nil && !errors.Is(err, syscall.EINTR) {
			return
		}
	}
}
