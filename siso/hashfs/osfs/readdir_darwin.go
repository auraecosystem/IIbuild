// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build darwin

package osfs

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// fsobj_type_t values from <sys/vnode.h>. Returned by ATTR_CMN_OBJTYPE.
const (
	vnon  = 0
	vreg  = 1
	vdir  = 2
	vblk  = 3
	vchr  = 4
	vlnk  = 5
	vsock = 6
	vfifo = 7
)

// Per-entry layout in the getattrlistbulk response buffer, given the
// attribute set we request below. Offsets are relative to the start of
// the entry. Each entry begins with a 4-byte total length; the remaining
// fixed-size attributes follow attribute-bit order packed back-to-back
// (no natural-alignment padding — the kernel relies on the caller to
// perform unaligned reads). Variable-length data (the name) is pointed
// to by the attrreference_t and may live anywhere inside the entry.
//
//	[0:4)    u32  length        (total bytes for this entry, 8-byte aligned)
//	[4:24)   attribute_set_t returned_attrs  (5 × u32)   // ATTR_CMN_RETURNED_ATTRS
//	[24:32)  attrreference_t name            (i32 off, u32 len) // ATTR_CMN_NAME
//	[32:36)  u32 obj_type                                // ATTR_CMN_OBJTYPE
//	[36:52)  struct timespec modtime (i64 sec, i64 nsec) // ATTR_CMN_MODTIME
//	[52:56)  u32 accessmask                              // ATTR_CMN_ACCESSMASK
//	[56:64)  u64 data_length                             // ATTR_FILE_DATALENGTH
//	[...:length) name bytes (NUL-terminated) — location given by name attrreference
const (
	offLength     = 0
	offNameRef    = 24
	offObjType    = 32
	offModTime    = 36
	offAccessMask = 52
	offDataLen    = 56
	fixedAttrsLen = 64
)

const (
	commonattrRequested uint32 = unix.ATTR_CMN_RETURNED_ATTRS |
		unix.ATTR_CMN_NAME |
		unix.ATTR_CMN_OBJTYPE |
		unix.ATTR_CMN_MODTIME |
		unix.ATTR_CMN_ACCESSMASK
	fileattrRequested uint32 = unix.ATTR_FILE_DATALENGTH
	bulkOptions       uint64 = unix.FSOPT_NOFOLLOW | unix.FSOPT_PACK_INVAL_ATTRS
	bulkBufSize              = 64 * 1024
)

var bulkBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, bulkBufSize)
		return &b
	},
}

// ReadDirAttrs reads directory entries at dname along with the subset of
// per-entry attributes hashfs needs (name, type, perm bits, size, mtime),
// using a single getattrlistbulk syscall per batch instead of the usual
// fdopendir + readdir_r + per-file Lstat sequence. On the profiled
// Chromium incremental build, this replaces tens of thousands of Lstat
// syscalls with tens of bulk reads.
//
// Returns errors.ErrUnsupported if the underlying filesystem does not
// support getattrlistbulk (e.g., some network mounts). The caller should
// fall back to the stdlib readdir + Lstat path in that case.
func (ofs *OSFS) ReadDirAttrs(ctx context.Context, dname string) ([]DirEntryInfo, error) {
	started := time.Now()
	fd, err := unix.Open(dname, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		ofs.OpsDone(err)
		return nil, err
	}
	defer unix.Close(fd)

	al := unix.Attrlist{
		Bitmapcount: unix.ATTR_BIT_MAP_COUNT,
		Commonattr:  commonattrRequested,
		Fileattr:    fileattrRequested,
	}

	bufp := bulkBufPool.Get().(*[]byte)
	defer bulkBufPool.Put(bufp)
	buf := *bufp

	var entries []DirEntryInfo
	for {
		r1, _, errno := syscall.Syscall6(
			unix.SYS_GETATTRLISTBULK,
			uintptr(fd),
			uintptr(unsafe.Pointer(&al)),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(len(buf)),
			uintptr(bulkOptions),
			0,
		)
		if errno != 0 {
			ofs.OpsDone(errno)
			if errno == syscall.EINVAL || errno == syscall.ENOTSUP {
				return nil, errors.ErrUnsupported
			}
			return nil, errno
		}
		n := int(r1)
		if n == 0 {
			break
		}
		offset := 0
		for i := 0; i < n; i++ {
			if offset+fixedAttrsLen > len(buf) {
				return nil, fmt.Errorf("getattrlistbulk %s: truncated entry at offset %d", dname, offset)
			}
			entryLen := int(binary.LittleEndian.Uint32(buf[offset+offLength:]))
			if entryLen < fixedAttrsLen || offset+entryLen > len(buf) {
				return nil, fmt.Errorf("getattrlistbulk %s: invalid entry length %d at offset %d", dname, entryLen, offset)
			}
			// ATTR_CMN_NAME attrreference_t: dataoffset is measured from
			// the start of the attrreference itself.
			nameDataOff := int32(binary.LittleEndian.Uint32(buf[offset+offNameRef:]))
			nameLen := int(binary.LittleEndian.Uint32(buf[offset+offNameRef+4:]))
			nameStart := offset + offNameRef + int(nameDataOff)
			if nameLen > 0 && nameStart >= 0 && nameStart+nameLen <= offset+entryLen {
				// attr_length includes the trailing NUL.
				name := string(buf[nameStart : nameStart+nameLen-1])
				if name != "." && name != ".." {
					objType := binary.LittleEndian.Uint32(buf[offset+offObjType:])
					mtSec := int64(binary.LittleEndian.Uint64(buf[offset+offModTime:]))
					mtNsec := int64(binary.LittleEndian.Uint64(buf[offset+offModTime+8:]))
					access := binary.LittleEndian.Uint32(buf[offset+offAccessMask:])
					dataLen := int64(binary.LittleEndian.Uint64(buf[offset+offDataLen:]))
					if mode := modeFromObjAndAccess(objType, access); mode != 0 {
						entries = append(entries, DirEntryInfo{
							Name:    name,
							Mode:    mode,
							Size:    dataLen,
							ModTime: time.Unix(mtSec, mtNsec),
						})
					}
				}
			}
			offset += entryLen
		}
	}
	ofs.OpsDone(nil)
	if dur := time.Since(started); dur > 1*time.Minute {
		logSlow(ctx, dname, dur, nil)
	}
	return entries, nil
}

// modeFromObjAndAccess converts a Darwin vnode type and access mask into
// an fs.FileMode. Returns 0 for unknown/unsupported types (e.g. VBAD),
// which instructs the caller to drop the entry.
func modeFromObjAndAccess(objType, access uint32) fs.FileMode {
	perm := fs.FileMode(access) & fs.ModePerm
	switch objType {
	case vreg:
		return perm
	case vdir:
		return perm | fs.ModeDir
	case vlnk:
		return perm | fs.ModeSymlink
	case vfifo:
		return perm | fs.ModeNamedPipe
	case vsock:
		return perm | fs.ModeSocket
	case vblk:
		return perm | fs.ModeDevice
	case vchr:
		return perm | fs.ModeDevice | fs.ModeCharDevice
	default:
		return 0
	}
}
