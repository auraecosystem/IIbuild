// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

package localexec

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
)

// Wire protocol for the spawn helper.
//
// Siso (client) and the helper exchange length-prefixed frames over a single
// connected unix socketpair, multiplexed by a per-request id so many actions
// run concurrently over the one connection. Each frame is a fixed header
// followed by a body:
//
//	[1] type (frameStart | frameCancel | frameResult | frameError)
//	[8] id       (big-endian)
//	[4] bodyLen  (big-endian)
//	[bodyLen] body
//
// frameStart's body is a marshaled execute.proto SpawnRequest and additionally
// carries the action's stdout and stderr write ends as two fds via SCM_RIGHTS
// attached to the header. The child writes straight to those pipes, so action
// output never crosses this control channel. frameResult's body is a raw
// marshaled rpb.ActionResult; frameError's body is a UTF-8 error message.
const (
	// frameHeaderLen is type(1) + id(8) + bodyLen(4).
	frameHeaderLen = 13

	// maxFrameBody is a sanity bound on a body length so a corrupt length prefix
	// can't trigger a huge allocation; it is not a real size limit. The helper is
	// siso's own trusted re-exec, and a real argv+env can approach the OS
	// ARG_MAX (~2 MiB on Linux), so this is set well above ARG_MAX plus encoding
	// overhead rather than near the size of a typical command spec.
	maxFrameBody = 16 << 20 // 16 MiB

	// maxFrameFDs is the most fds a frame carries (a frameStart's stdout+stderr).
	maxFrameFDs = 2
)

const (
	frameStart  = 1 // client -> helper: SpawnRequest body + stdout/stderr fds
	frameCancel = 2 // client -> helper: cancel the action with this id (no body)
	frameResult = 3 // helper -> client: marshaled rpb.ActionResult body
	frameError  = 4 // helper -> client: UTF-8 error message body
)

// spawnConn is a framed, fd-passing message transport over a unix socket. One
// goroutine calls recv; send may be called concurrently and serializes writes
// so frames never interleave.
type spawnConn struct {
	c   *net.UnixConn
	wmu sync.Mutex

	// recvOOB is the scratch buffer for the SCM_RIGHTS control message. recv is
	// called by a single goroutine per connection (the client readLoop or the
	// server serve loop), so one reused buffer avoids a per-frame allocation.
	recvOOB []byte
}

func newSpawnConn(c *net.UnixConn) *spawnConn {
	return &spawnConn{c: c, recvOOB: make([]byte, syscall.CmsgSpace(maxFrameFDs*4))}
}

func (s *spawnConn) close() error { return s.c.Close() }

// send writes one frame. fds (if any) are passed via SCM_RIGHTS on the header.
func (s *spawnConn) send(typ byte, id uint64, body []byte, fds []int) error {
	if len(body) > maxFrameBody {
		return fmt.Errorf("spawn: frame body too large: %d (max %d)", len(body), maxFrameBody)
	}
	var hdr [frameHeaderLen]byte
	hdr[0] = typ
	binary.BigEndian.PutUint64(hdr[1:], id)
	binary.BigEndian.PutUint32(hdr[9:], uint32(len(body)))
	var oob []byte
	if len(fds) > 0 {
		oob = syscall.UnixRights(fds...)
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	// The fds attach to the header bytes; the body follows on the same locked
	// connection. recv reads the header with an exactly-header-sized buffer, so
	// the fds (which the kernel attaches to the first byte of the next read) are
	// never coalesced with the following body.
	//
	// WriteMsgUnix loops only on EINTR/EAGAIN, not on a partial data write, so a
	// short header write would desync the multiplexed stream. We can't recover:
	// the SCM_RIGHTS fds are already attached to this first chunk and can't be
	// re-sent. Fail hard instead (consistent with the no-fallback model).
	n, _, err := s.c.WriteMsgUnix(hdr[:], oob, nil)
	if err != nil {
		return err
	}
	if n != len(hdr) {
		return fmt.Errorf("spawn: short header write: %d of %d bytes", n, len(hdr))
	}
	if len(body) > 0 {
		if _, err := s.c.Write(body); err != nil {
			return err
		}
	}
	return nil
}

// recv reads one frame, returning its type, id, body, and any passed fds. The
// caller owns the returned files and must close them, even on error.
func (s *spawnConn) recv() (typ byte, id uint64, body []byte, files []*os.File, err error) {
	var hdr [frameHeaderLen]byte
	oob := s.recvOOB
	n, oobn, err := s.recvMsg(hdr[:], oob)
	// Parse fds before checking err so the caller can always close them.
	files = parseFiles(oob[:oobn])
	if err != nil {
		return 0, 0, nil, files, err
	}
	// A small header normally arrives in one recvmsg; if it was split, read the
	// remainder as plain bytes (the fds already came with the first chunk).
	if n < frameHeaderLen {
		if _, err := io.ReadFull(s.c, hdr[n:]); err != nil {
			return 0, 0, nil, files, err
		}
	}
	typ = hdr[0]
	id = binary.BigEndian.Uint64(hdr[1:])
	bodyLen := binary.BigEndian.Uint32(hdr[9:])
	if bodyLen > maxFrameBody {
		return 0, 0, nil, files, fmt.Errorf("spawn: body too large: %d (max %d)", bodyLen, maxFrameBody)
	}
	if bodyLen > 0 {
		body = make([]byte, bodyLen)
		if _, err := io.ReadFull(s.c, body); err != nil {
			return 0, 0, nil, files, err
		}
	}
	return typ, id, body, files, nil
}

// recvMsg performs one recvmsg into buf, returning the data byte count and the
// out-of-band byte count. Any fds passed via SCM_RIGHTS are made close-on-exec
// while holding syscall.ForkLock, so a concurrent fork+exec in this process
// cannot inherit (leak) them: darwin and other platforms lack MSG_CMSG_CLOEXEC,
// so net would otherwise clear CLOEXEC in a separate, unlocked step that races
// the helper's own fork+execs. The blocking wait for readability happens in the
// runtime poller, outside the lock.
func (s *spawnConn) recvMsg(buf, oob []byte) (n, oobn int, err error) {
	rc, err := s.c.SyscallConn()
	if err != nil {
		return 0, 0, err
	}
	var recvErr error
	ctrlErr := rc.Read(func(fd uintptr) bool {
		syscall.ForkLock.RLock()
		defer syscall.ForkLock.RUnlock()
		n, oobn, _, _, recvErr = syscall.Recvmsg(int(fd), buf, oob, 0)
		if recvErr == syscall.EAGAIN || recvErr == syscall.EWOULDBLOCK || recvErr == syscall.EINTR {
			return false // not ready / interrupted: wait for readability and retry
		}
		if recvErr == nil && oobn > 0 {
			setCloseOnExec(oob[:oobn])
		}
		return true
	})
	if ctrlErr != nil {
		return 0, 0, ctrlErr
	}
	if recvErr != nil {
		return 0, 0, recvErr
	}
	if n == 0 && oobn == 0 {
		return 0, 0, io.EOF // peer closed
	}
	return n, oobn, nil
}

// setCloseOnExec sets FD_CLOEXEC on every fd in the SCM_RIGHTS control message.
// The caller must hold syscall.ForkLock so no fork+exec runs between the fds
// arriving and becoming close-on-exec.
func setCloseOnExec(oob []byte) {
	scms, err := syscall.ParseSocketControlMessage(oob)
	if err != nil {
		return
	}
	for i := range scms {
		if scms[i].Header.Level != syscall.SOL_SOCKET || scms[i].Header.Type != syscall.SCM_RIGHTS {
			continue
		}
		fds, err := syscall.ParseUnixRights(&scms[i])
		if err != nil {
			continue
		}
		for _, fd := range fds {
			syscall.CloseOnExec(fd)
		}
	}
}

// parseFiles turns the SCM_RIGHTS control message in oob into *os.File handles.
func parseFiles(oob []byte) []*os.File {
	if len(oob) == 0 {
		return nil
	}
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
		files[i] = os.NewFile(uintptr(fd), fmt.Sprintf("spawn-fd-%d", i))
	}
	return files
}
