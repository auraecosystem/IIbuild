// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Binary sitc-tap traces the file accesses of a command via seccomp user
// notifications, similar to strace --trace=%file, and writes them as a JSON
// manifest (reads, writes, deletes).
//
// It is a standalone experiment and not wired into sitc-vfs yet; a future
// version could feed the Cartfs tap.proto session RPCs for builds that do
// not run on the FUSE mount. Linux x86-64 only.
package main

// TODO: fake file handling (in directory. handle dirfd, getdents64 etc?)

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"syscall"

	seccomp "github.com/seccomp/libseccomp-golang"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sys/unix"
)

// ErrNotifStale marks a notification whose target process is already gone.
var ErrNotifStale = errors.New("notification stale")

// errnoReply tells handleNotif to answer the notification with an errno
// instead of letting the syscall continue.
type errnoReply struct {
	errno unix.Errno
}

func (e errnoReply) Error() string {
	return fmt.Sprintf("reply errno %v", e.errno)
}

var (
	runAsSupervised = flag.Bool("supervised", false, "run as supervised")
	showFilter      = flag.Bool("show_filter", false, "show filter")
	showTrace       = flag.Bool("show_trace", false, "show trace")
	restricted      = flag.Bool("restricted", false, "restricted mode")
	verbose         = flag.Bool("verbose", false, "verbose logging")
	tapOutput       = flag.String("tap_output", "", "output of tapping")
)

func printTrace(format string, args ...any) {
	if *showTrace {
		fmt.Printf(format, args...)
	}
}

func newFilter() (*seccomp.ScmpFilter, error) {
	if !*restricted {
		return seccomp.NewFilter(seccomp.ActAllow)
	}
	filter, err := seccomp.NewFilter(seccomp.ActKillProcess)
	if err != nil {
		return nil, err
	}
	for _, sc := range []string{
		"arch_prctl",
		"brk",
		"clone",
		"close",
		"getrandom",
		"ioctl",
		"mmap",
		"mprotect",
		"munmap",
		"prctl",
		"pread64",
		"prlimit64",
		"pwrite64",
		"read",
		"rseq",
		"set_robust_list",
		"set_tid_address",
		"write",
	} {
		call, err := seccomp.GetSyscallFromName(sc)
		if err != nil {
			return nil, fmt.Errorf("syscall by name %q: %w", sc, err)
		}
		err = filter.AddRule(call, seccomp.ActAllow)
		if err != nil {
			return nil, fmt.Errorf("add rule: %w", err)
		}
	}
	return filter, nil
}

func installNotifyFilter() (seccomp.ScmpFd, error) {
	filter, err := newFilter()
	if err != nil {
		return 0, fmt.Errorf("newfilter: %w", err)
	}

	// TODO: add more syscalls for file trace?
	for _, sc := range []string{
		"access",
		"chdir",
		"creat",
		"execve",
		"fstat",
		"fstatfs",
		"getdents64",
		"getxattr",
		"mkdir",
		"newfstatat",
		"open",
		"openat",
		"rename",
		"statfs",
		"statx",

		// strace -trace=%file
		"setxattr",
		"lsetxattr",
		"lgetxattr",
		"listxattr",
		"llistxattr",
		"removexattr",
		"lremovexattr",
		"getcwd",
		"inotify_add_watch",
		"mknodat",
		"mkdirat",
		"unlink",
		"unlinkat",
		"symlinkat",
		"linkat",
		"renameat",
		"umount2",
		"mount",
		"pivot_root",
		"truncate",
		"faccessat",
		"faccessat2",
		"chroot",
		"fchmodat",
		"fchownat",
		"quotactl",
		"readlinkat",
		"utimensat",
		"swapon",
		"swapoff",
		"fanotify_mark",
		"name_to_handle_at",
		"renameat2",
		"execveat",
	} {
		call, err := seccomp.GetSyscallFromName(sc)
		if err != nil {
			return 0, fmt.Errorf("syscall by name %q: %w", sc, err)
		}
		err = filter.AddRule(call, seccomp.ActNotify)
		if err != nil {
			return 0, fmt.Errorf("add rule: %w", err)
		}
	}
	if *showFilter {
		filter.ExportPFC(os.Stdout)
	}
	err = filter.Load()
	if err != nil {
		return 0, fmt.Errorf("load: %w", err)
	}
	fd, err := filter.GetNotifFd()
	if err != nil {
		return 0, fmt.Errorf("notifFd: %w", err)
	}
	return fd, nil
}

func sendfd(w *os.File, fd seccomp.ScmpFd) error {
	nconn, err := net.FileConn(w)
	if err != nil {
		return fmt.Errorf("fileconn: %w", err)
	}
	defer nconn.Close()
	w.Close()
	conn, ok := nconn.(*net.UnixConn)
	if !ok {
		return fmt.Errorf("not unix conn? %T", nconn)
	}
	oob := unix.UnixRights(int(fd))
	_, _, err = conn.WriteMsgUnix(nil, oob, nil)
	if err != nil {
		return fmt.Errorf("write: %w", err)
	}
	unix.Close(int(fd))
	return nil
}

func recvfd(r *os.File) (seccomp.ScmpFd, error) {
	slog.Debug("accepting notify fd")
	nconn, err := net.FileConn(r)
	if err != nil {
		return 0, fmt.Errorf("fileconn: %w", err)
	}
	defer nconn.Close()
	conn, ok := nconn.(*net.UnixConn)
	if !ok {
		return 0, fmt.Errorf("not unix conn? %T", nconn)
	}
	msg := make([]byte, 1024)
	oob := make([]byte, 1024)
	_, oobn, _, _, err := conn.ReadMsgUnix(msg, oob)
	if err != nil {
		return 0, fmt.Errorf("read: %w", err)
	}
	scms, err := unix.ParseSocketControlMessage(oob[:oobn])
	if err != nil {
		return 0, fmt.Errorf("parse control: %w", err)
	}
	for _, scm := range scms {
		fds, err := unix.ParseUnixRights(&scm)
		if err != nil {
			continue
		}
		return seccomp.ScmpFd(fds[0]), nil
	}
	return 0, fmt.Errorf("no notify fd")
}

// startTarget re-executes this binary as the supervised child, which
// installs the seccomp filter, passes the notify fd back over a socket pair
// and execs the target command.
func startTarget() (*exec.Cmd, seccomp.ScmpFd, error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		return nil, 0, fmt.Errorf("socketpair: %w", err)
	}
	rfd := os.NewFile(uintptr(fds[0]), "fdpassing.r")
	defer rfd.Close()
	wfd := os.NewFile(uintptr(fds[1]), "fdpassing.w")
	defer wfd.Close()

	args := []string{
		"--supervised",
		fmt.Sprintf("--show_filter=%t", *showFilter),
		fmt.Sprintf("--restricted=%t", *restricted),
	}
	cmd := exec.Command(os.Args[0], append(args, flag.Args()...)...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.ExtraFiles = []*os.File{wfd}
	err = cmd.Start()
	if err != nil {
		return nil, 0, err
	}
	fd, err := recvfd(rfd)
	if err != nil {
		return nil, 0, err
	}
	return cmd, fd, nil
}

func supervised(w *os.File) {
	err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0)
	if err != nil {
		fmt.Fprintf(os.Stderr, "prctl SET_NEW_PRIVS: %v\n", err)
		os.Exit(1)
	}
	binpath, err := exec.LookPath(flag.Arg(0))
	if err != nil {
		fmt.Fprintf(os.Stderr, "lookpath(%q): %v\n", flag.Arg(0), err)
		os.Exit(1)
	}
	fd, err := installNotifyFilter()
	if err != nil {
		fmt.Fprintf(os.Stderr, "install seccomp: %v\n", err)
		os.Exit(1)
	}
	err = sendfd(w, fd)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sendfd: %v\n", err)
		os.Exit(1)
	}
	err = unix.Exec(binpath, flag.Args(), os.Environ())
	if err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

const AT_FDCWD = -100

type fileDesc int32

func (f fileDesc) String() string {
	if f == AT_FDCWD {
		return "AT_FDCWD"
	}
	return fmt.Sprintf("%d", int32(f))
}

func strInTarget(pid uint32, ptr uint64) (string, error) {
	buf := make([]byte, 8192)
	lv := []unix.Iovec{
		{
			Base: &buf[0],
			Len:  uint64(len(buf)),
		},
	}
	rv := []unix.RemoteIovec{
		{
			Base: uintptr(ptr),
			Len:  len(buf),
		},
	}
	n, err := unix.ProcessVMReadv(int(pid), lv, rv, 0)
	if err != nil {
		if errors.Is(err, syscall.EPERM) {
			return "", fmt.Errorf("%w\nneed: sudo sysctl -w kernel.yama.ptrace_scope=1", err)
		}
		return "", err
	}
	buf = buf[:n]
	i := bytes.IndexByte(buf, 0)
	if i >= 0 {
		buf = buf[:i]
	}
	return string(buf), nil
}

type fop int

const (
	readOp fop = iota
	writeOp
	deleteOp
)

type supervisor struct {
	fops map[string]fop
}

// absname resolves fname relative to the target's cwd or an open dirfd.
func (s *supervisor) absname(pid uint32, atfd fileDesc, fname string) (string, error) {
	if filepath.IsAbs(fname) {
		return fname, nil
	}
	// TODO: cache?
	if atfd == AT_FDCWD {
		cwd, err := filepath.EvalSymlinks(fmt.Sprintf("/proc/%d/cwd", pid))
		if err != nil {
			return "", fmt.Errorf("failed to get cwd of %d: %w", pid, err)
		}
		return filepath.Join(cwd, fname), nil
	}
	dir, err := filepath.EvalSymlinks(fmt.Sprintf("/proc/%d/fd/%s", pid, atfd))
	if err != nil {
		return "", fmt.Errorf("failed to get fd %v of %d: %w", atfd, pid, err)
	}
	return filepath.Join(dir, fname), nil
}

// mark records a file operation for the manifest. A read never downgrades
// an earlier write.
func (s *supervisor) mark(op fop, pid uint32, atfd fileDesc, fname string) error {
	p, err := s.absname(pid, atfd, fname)
	if err != nil {
		return err
	}
	if op == readOp && s.fops[p] == writeOp {
		return nil
	}
	s.fops[p] = op
	return nil
}

func (s *supervisor) tapData() map[string][]string {
	m := make(map[string][]string)
	var reads, writes, deletes []string
	for k, v := range s.fops {
		switch v {
		case readOp:
			reads = append(reads, k)
		case writeOp:
			writes = append(writes, k)
		case deleteOp:
			deletes = append(deletes, k)
		}
	}
	sort.Strings(reads)
	if len(reads) > 0 {
		m["reads"] = reads
	}
	sort.Strings(writes)
	if len(writes) > 0 {
		m["writes"] = writes
	}
	sort.Strings(deletes)
	if len(deletes) > 0 {
		m["deletes"] = deletes
	}
	return m
}

func (s *supervisor) Run(fd seccomp.ScmpFd) error {
	for {
		req, err := seccomp.NotifReceive(fd)
		if err != nil {
			if errors.Is(err, unix.EINTR) || errors.Is(err, unix.ENOENT) {
				slog.Warn("receive failed, retrying", "err", err)
				continue
			}
			return fmt.Errorf("receive: %w", err)
		}
		slog.Debug("notification", "id", req.ID, "pid", req.Pid, "arch", req.Data.Arch)
		resp, err := s.handleNotif(fd, req)
		if err != nil {
			if errors.Is(err, ErrNotifStale) {
				slog.Warn("notification stale", "id", req.ID)
				continue
			}
			return fmt.Errorf("handle: %w", err)
		}
		if resp != nil {
			err = seccomp.NotifRespond(fd, resp)
			if err != nil {
				if errors.Is(err, unix.ENOENT) {
					slog.Warn("reply to stale notification", "id", req.ID, "err", err)
					continue
				}
				return fmt.Errorf("reply: %w", err)
			}
		}
	}
}

// handleNotif classifies one intercepted syscall. It always lets the
// syscall continue; the returned response only carries an error code when
// the syscall arguments could not be read from the target.
func (s *supervisor) handleNotif(fd seccomp.ScmpFd, req *seccomp.ScmpNotifReq) (*seccomp.ScmpNotifResp, error) {
	err := s.traceSyscall(fd, req)
	if err != nil {
		var reply errnoReply
		if errors.As(err, &reply) {
			return &seccomp.ScmpNotifResp{
				ID:    req.ID,
				Error: int32(reply.errno),
			}, nil
		}
		return nil, err
	}
	if err := seccomp.NotifIDValid(fd, req.ID); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, ErrNotifStale
		}
		slog.Error("failed to check id", "err", err)
		return &seccomp.ScmpNotifResp{
			ID:    req.ID,
			Error: int32(unix.EINVAL),
		}, nil
	}
	return &seccomp.ScmpNotifResp{
		ID:    req.ID,
		Error: 0,
		Val:   0,
		Flags: seccomp.NotifRespFlagContinue,
	}, nil
}

// traceSyscall records the file access of one intercepted syscall. An
// errnoReply error means the notification should be answered with that
// errno; ErrNotifStale means the target is gone.
func (s *supervisor) traceSyscall(fd seccomp.ScmpFd, req *seccomp.ScmpNotifReq) error {
	// strInReq copies a string syscall argument out of the target process
	// and re-validates the notification, so a recycled PID cannot make us
	// trace another process's memory.
	strInReq := func(i int) (string, error) {
		ptr := req.Data.Args[i]
		if ptr == 0 {
			return "", errnoReply{errno: unix.EFAULT}
		}
		str, err := strInTarget(req.Pid, ptr)
		if err != nil {
			if errors.Is(err, syscall.EFAULT) {
				return "", errnoReply{errno: unix.EFAULT}
			}
			sysName, errName := req.Data.Syscall.GetName()
			if errName != nil {
				sysName = fmt.Sprintf("syscall_%d", req.Data.Syscall)
			}
			slog.Error("failed to read string arg", "syscall", sysName, "arg", i, "pid", req.Pid, "err", err)
			return "", errnoReply{errno: unix.EINVAL}
		}
		if err := seccomp.NotifIDValid(fd, req.ID); err != nil {
			if errors.Is(err, unix.ENOENT) {
				return "", ErrNotifStale
			}
			return "", errnoReply{errno: unix.EINVAL}
		}
		return str, nil
	}

	syscallName, err := req.Data.Syscall.GetName()
	if err != nil {
		slog.Error("no name for syscall", "syscall", int(req.Data.Syscall), "err", err)
	}

	switch syscallName {
	case "access":
		fname, err := strInReq(0)
		if err != nil {
			return err
		}
		if err := s.mark(readOp, req.Pid, AT_FDCWD, fname); err != nil {
			return err
		}
		printTrace(" access(%q, %s)\n", fname, os.FileMode(req.Data.Args[1]))
	case "chdir":
		dname, err := strInReq(0)
		if err != nil {
			return err
		}
		if err := s.mark(readOp, req.Pid, AT_FDCWD, dname); err != nil {
			return err
		}
		printTrace(" chdir(%q)\n", dname)
	case "creat":
		fname, err := strInReq(0)
		if err != nil {
			return err
		}
		if err := s.mark(writeOp, req.Pid, AT_FDCWD, fname); err != nil {
			return err
		}
		printTrace(" creat(%q, %s)\n", fname, os.FileMode(req.Data.Args[1]))
	case "execve":
		fname, err := strInReq(0)
		if err != nil {
			return err
		}
		if err := s.mark(readOp, req.Pid, AT_FDCWD, fname); err != nil {
			return err
		}
		printTrace(" execve(%q, %v, %v)\n", fname, req.Data.Args[1], req.Data.Args[2])
	case "faccessat", "faccessat2":
		atfd := fileDesc(req.Data.Args[0])
		pathname, err := strInReq(1)
		if err != nil {
			return err
		}
		if err := s.mark(readOp, req.Pid, atfd, pathname); err != nil {
			return err
		}
		printTrace(" %s(%v, %q, %v, 0x%x)\n", syscallName, atfd, pathname, os.FileMode(req.Data.Args[2]), req.Data.Args[3])
	case "fstat":
		printTrace(" fstat(%d, 0x%x)\n", fileDesc(req.Data.Args[0]), uintptr(req.Data.Args[1]))
	case "fstatfs":
		printTrace(" fstatfs(%d, 0x%x)\n", fileDesc(req.Data.Args[0]), uintptr(req.Data.Args[1]))
	case "mkdir":
		dname, err := strInReq(0)
		if err != nil {
			return err
		}
		if err := s.mark(writeOp, req.Pid, AT_FDCWD, dname); err != nil {
			return err
		}
		printTrace(" mkdir(%q , 0o%o)\n", dname, req.Data.Args[1])
	case "newfstatat":
		atfd := fileDesc(req.Data.Args[0])
		fname, err := strInReq(1)
		if err != nil {
			return err
		}
		if err := s.mark(readOp, req.Pid, atfd, fname); err != nil {
			return err
		}
		printTrace(" newfstatat(%v, %q, 0x%x, 0x%x)\n", atfd, fname, req.Data.Args[2], req.Data.Args[3])
	case "open":
		pathname, err := strInReq(0)
		if err != nil {
			return err
		}
		op := readOp
		if (req.Data.Args[1] & uint64(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_APPEND|os.O_TRUNC)) != 0 {
			op = writeOp
		}
		if err := s.mark(op, req.Pid, AT_FDCWD, pathname); err != nil {
			return err
		}
		printTrace(" open(%q, 0x%x, %s)\n", pathname, req.Data.Args[1], os.FileMode(req.Data.Args[2]))
	case "openat":
		atfd := fileDesc(req.Data.Args[0])
		pathname, err := strInReq(1)
		if err != nil {
			return err
		}
		op := readOp
		if (req.Data.Args[2] & uint64(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_APPEND|os.O_TRUNC)) != 0 {
			op = writeOp
		}
		if err := s.mark(op, req.Pid, atfd, pathname); err != nil {
			return err
		}
		printTrace(" openat(%v, %q, 0x%x, %s)\n", atfd, pathname, req.Data.Args[2], os.FileMode(req.Data.Args[3]))
	case "readlinkat":
		atfd := fileDesc(req.Data.Args[0])
		pathname, err := strInReq(1)
		if err != nil {
			return err
		}
		if err := s.mark(readOp, req.Pid, atfd, pathname); err != nil {
			return err
		}
		printTrace(" readlinkat(%s, %q, 0x%x, %d)\n", atfd, pathname, req.Data.Args[2], req.Data.Args[3])
	case "rename":
		oldpath, err := strInReq(0)
		if err != nil {
			return err
		}
		newpath, err := strInReq(1)
		if err != nil {
			return err
		}
		if err := s.mark(deleteOp, req.Pid, AT_FDCWD, oldpath); err != nil {
			return err
		}
		if err := s.mark(writeOp, req.Pid, AT_FDCWD, newpath); err != nil {
			return err
		}
		printTrace(" rename(%q, %q)\n", oldpath, newpath)
	case "stat":
		pathname, err := strInReq(0)
		if err != nil {
			return err
		}
		if err := s.mark(readOp, req.Pid, AT_FDCWD, pathname); err != nil {
			return err
		}
		printTrace(" stat(%q, 0x%x)\n", pathname, req.Data.Args[1])
	case "statfs":
		pathname, err := strInReq(0)
		if err != nil {
			return err
		}
		if err := s.mark(readOp, req.Pid, AT_FDCWD, pathname); err != nil {
			return err
		}
		printTrace(" statfs(%q, 0x%x)\n", pathname, req.Data.Args[1])
	case "statx":
		atfd := fileDesc(req.Data.Args[0])
		pathname, err := strInReq(1)
		if err != nil {
			return err
		}
		if err := s.mark(readOp, req.Pid, atfd, pathname); err != nil {
			return err
		}
		printTrace(" statx(%v, %q, 0x%x, 0x%x, 0x%x)\n", atfd, pathname, req.Data.Args[2], req.Data.Args[3], req.Data.Args[4])
	case "unlink":
		pathname, err := strInReq(0)
		if err != nil {
			return err
		}
		if err := s.mark(deleteOp, req.Pid, AT_FDCWD, pathname); err != nil {
			return err
		}
		printTrace(" unlink(%q)\n", pathname)
	case "unlinkat":
		atfd := fileDesc(req.Data.Args[0])
		pathname, err := strInReq(1)
		if err != nil {
			return err
		}
		if err := s.mark(deleteOp, req.Pid, atfd, pathname); err != nil {
			return err
		}
		printTrace(" unlinkat(%v, %q)\n", atfd, pathname)
	case "getdents64":
		printTrace(" getdents64(%d, 0x%x, %d)\n", int32(req.Data.Args[0]), req.Data.Args[1], req.Data.Args[2])
	case "getxattr":
		pathname, err := strInReq(0)
		if err != nil {
			return err
		}
		if err := s.mark(readOp, req.Pid, AT_FDCWD, pathname); err != nil {
			return err
		}
		name, err := strInReq(1)
		if err != nil {
			return err
		}
		printTrace(" getxattr(%q, %q, 0x%x, %d)\n", pathname, name, req.Data.Args[2], req.Data.Args[3])
	default:
		printTrace(" %s(", syscallName)
		slog.Debug("unhandled syscall", "syscall", int(req.Data.Syscall), "name", syscallName)
		for i, arg := range req.Data.Args {
			printTrace("0x%x", arg)
			if i != len(req.Data.Args)-1 {
				printTrace(", ")
			}
		}
		printTrace(")\n")
	}
	return nil
}

func main() {
	flag.Parse()
	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))
	if *runAsSupervised {
		supervised(os.NewFile(3, "fdpassing"))
		fmt.Printf("supervised exit\n")
		return
	}
	cmd, fd, err := startTarget()
	if err != nil {
		log.Fatalf("target: %v", err)
	}
	slog.Debug("supervisor started", "notify_fd", int(fd))

	s := &supervisor{fops: make(map[string]fop)}
	var eg errgroup.Group
	var cmdErr error
	eg.Go(func() error {
		defer unix.Close(int(fd))
		return s.Run(fd)
	})
	eg.Go(func() error {
		cmdErr = cmd.Wait()
		unix.Close(int(fd))
		return cmdErr
	})
	err = eg.Wait()
	slog.Debug("done", "err", err)
	if *tapOutput != "" {
		buf, berr := json.MarshalIndent(s.tapData(), "", " ")
		if berr != nil {
			slog.Warn("marshal failed", "err", berr)
		}
		berr = os.WriteFile(*tapOutput, buf, 0644)
		if berr != nil {
			slog.Warn("save failed", "path", *tapOutput, "err", berr)
		}
	}
	if cmdErr != nil {
		if cmd.ProcessState != nil {
			code := cmd.ProcessState.ExitCode()
			if code != 0 {
				os.Exit(code)
			}
		}
		os.Exit(1)
	}
}
