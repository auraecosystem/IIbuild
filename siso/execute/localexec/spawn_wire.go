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
// followed by a JSON body:
//
//	[1] version
//	[1] type (frameStart | frameCancel | frameResult)
//	[8] id       (big-endian)
//	[4] bodyLen  (big-endian)
//	[bodyLen] body (JSON)
//
// A frameStart additionally carries the action's stdout and stderr write ends
// as two fds via SCM_RIGHTS, attached to the header. The child writes straight
// to those pipes, so action output never crosses this control channel.
const (
	// spawnProtocolVersion is the first header byte. The helper and siso are
	// always the same binary, so a mismatch means a bug or a stray connection.
	spawnProtocolVersion = 1

	// frameHeaderLen is version(1) + type(1) + id(8) + bodyLen(4).
	frameHeaderLen = 14

	// maxFrameBody bounds a JSON body: a command spec (argv+env) is tens of KB,
	// a result frame is tiny. This rejects a corrupt length prefix before alloc.
	maxFrameBody = 1 << 20 // 1 MiB
)

const (
	frameStart  = 1 // client -> helper: spawnRequest body + stdout/stderr fds
	frameCancel = 2 // client -> helper: cancel the action with this id (no body)
	frameResult = 3 // helper -> client: spawnResult body
)

// spawnRequest is the JSON body of a frameStart: the command to run. stdin is
// always /dev/null (console actions never use the helper, see runLocalViaHelper)
// and is supplied by run() on the helper side.
type spawnRequest struct {
	ID          string
	Args        []string
	Env         []string
	Dir         string
	OOMScoreAdj *int
}

// spawnResult is the JSON body of a frameResult. Result is a marshaled
// rpb.ActionResult (without stdout/stderr, which streamed over the pipes); Err
// is set for a non-exit failure (spawn error or cancellation), mirroring run().
type spawnResult struct {
	Err    string
	Result []byte
}

// spawnConn is a framed, fd-passing message transport over a unix socket. One
// goroutine calls recv; send may be called concurrently and serializes writes
// so frames never interleave.
type spawnConn struct {
	c   *net.UnixConn
	wmu sync.Mutex
}

func newSpawnConn(c *net.UnixConn) *spawnConn { return &spawnConn{c: c} }

func (s *spawnConn) close() error { return s.c.Close() }

// send writes one frame. fds (if any) are passed via SCM_RIGHTS on the header.
func (s *spawnConn) send(typ byte, id uint64, body []byte, fds []int) error {
	if len(body) > maxFrameBody {
		return fmt.Errorf("spawn: frame body too large: %d (max %d)", len(body), maxFrameBody)
	}
	var hdr [frameHeaderLen]byte
	hdr[0] = spawnProtocolVersion
	hdr[1] = typ
	binary.BigEndian.PutUint64(hdr[2:], id)
	binary.BigEndian.PutUint32(hdr[10:], uint32(len(body)))
	var oob []byte
	if len(fds) > 0 {
		oob = syscall.UnixRights(fds...)
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	// The fds attach to the header bytes; the body follows on the same locked
	// connection. Sending the fds with the header also creates a record
	// boundary, so recv reads exactly the header (and its fds) in one ReadMsg.
	if _, _, err := s.c.WriteMsgUnix(hdr[:], oob, nil); err != nil {
		return err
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
	oob := make([]byte, syscall.CmsgSpace(3*4)) // room for up to 3 fds
	n, oobn, _, _, err := s.c.ReadMsgUnix(hdr[:], oob)
	// Parse fds before checking err so the caller can always close them.
	files = parseFiles(oob[:oobn])
	if err != nil {
		return 0, 0, nil, files, err
	}
	// A small header normally arrives in one ReadMsgUnix; if it was split, read
	// the remainder as plain bytes (the fds already came with the first chunk).
	if n < frameHeaderLen {
		if _, err := io.ReadFull(s.c, hdr[n:]); err != nil {
			return 0, 0, nil, files, err
		}
	}
	if hdr[0] != spawnProtocolVersion {
		return 0, 0, nil, files, fmt.Errorf("spawn: bad protocol version %d", hdr[0])
	}
	typ = hdr[1]
	id = binary.BigEndian.Uint64(hdr[2:])
	bodyLen := binary.BigEndian.Uint32(hdr[10:])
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
