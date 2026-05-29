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
	"sync"
)

// Wire protocol for the spawn helper: length-prefixed frames over one unix
// socketpair, multiplexed by per-request id. Each frame is a fixed header + body:
//
//	[1] type (frameStart | frameCancel | frameResult | frameError)
//	[8] id       (big-endian)
//	[4] bodyLen  (big-endian)
//	[bodyLen] body
//
// frameStart carries a SpawnRequest body; frameResult carries an rpb.ActionResult
// (including the child's captured stdout/stderr); frameError a UTF-8 message.
const (
	// frameHeaderLen is type(1) + id(8) + bodyLen(4).
	frameHeaderLen = 13

	// maxFrameBody bounds body length so a corrupt prefix can't trigger a huge
	// allocation. It must hold both captured output streams (each capped at
	// maxOutputBytes) plus the SpawnRequest's argv+env (~ARG_MAX), so keep ample
	// headroom over 2*maxOutputBytes.
	maxFrameBody = 64 << 20 // 64 MiB
)

const (
	frameStart  = 1 // client -> helper: SpawnRequest body
	frameCancel = 2 // client -> helper: cancel the action with this id (no body)
	frameResult = 3 // helper -> client: marshaled rpb.ActionResult body
	frameError  = 4 // helper -> client: UTF-8 error message body
)

// spawnConn is a framed transport over a unix socket. recv is called by one
// goroutine; send may be concurrent and serializes writes.
type spawnConn struct {
	c   *net.UnixConn
	wmu sync.Mutex
}

func newSpawnConn(c *net.UnixConn) *spawnConn {
	return &spawnConn{c: c}
}

func (s *spawnConn) close() error { return s.c.Close() }

// send writes one frame: the fixed header followed by the body. Concurrent sends
// serialize on wmu so frames never interleave on the stream.
func (s *spawnConn) send(typ byte, id uint64, body []byte) error {
	if len(body) > maxFrameBody {
		return fmt.Errorf("spawn: frame body too large: %d (max %d)", len(body), maxFrameBody)
	}
	var hdr [frameHeaderLen]byte
	hdr[0] = typ
	binary.BigEndian.PutUint64(hdr[1:], id)
	binary.BigEndian.PutUint32(hdr[9:], uint32(len(body)))
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if _, err := s.c.Write(hdr[:]); err != nil {
		return err
	}
	if len(body) > 0 {
		if _, err := s.c.Write(body); err != nil {
			return err
		}
	}
	return nil
}

// recv reads one frame, returning its type, id, and body.
func (s *spawnConn) recv() (typ byte, id uint64, body []byte, err error) {
	var hdr [frameHeaderLen]byte
	if _, err := io.ReadFull(s.c, hdr[:]); err != nil {
		return 0, 0, nil, err
	}
	typ = hdr[0]
	id = binary.BigEndian.Uint64(hdr[1:])
	bodyLen := binary.BigEndian.Uint32(hdr[9:])
	if bodyLen > maxFrameBody {
		return 0, 0, nil, fmt.Errorf("spawn: body too large: %d (max %d)", bodyLen, maxFrameBody)
	}
	if bodyLen > 0 {
		body = make([]byte, bodyLen)
		if _, err := io.ReadFull(s.c, body); err != nil {
			return 0, 0, nil, err
		}
	}
	return typ, id, body, nil
}
