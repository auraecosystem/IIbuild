// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package fusemount

import "testing"

const sampleMountinfo = `21 26 0:20 / /proc rw,nosuid,nodev,noexec,relatime - proc proc rw
26 1 259:2 / / rw,noatime - ext4 /dev/nvme0n1p2 rw
613 26 0:52 / /home/user/ws/src rw,nosuid,nodev,relatime - fuse.sitc-vfs sitc-vfs rw,user_id=1000,group_id=1000
614 26 0:53 / /home/user/with\040space rw - fuse.sitc-vfs sitc-vfs rw
615 26 0:54 / /home/user/ext4dir rw - ext4 /dev/nvme0n1p3 rw
616 26 0:55 / /home/user/other rw - fuseblk /dev/sdb1 rw
broken line
617 26 bad / /home/user/badmajmin rw - fuse.sitc-vfs x rw
`

func TestConnMinorFromMountinfo(t *testing.T) {
	for _, tc := range []struct {
		mountpoint string
		wantMinor  int
		wantOK     bool
	}{
		{"/home/user/ws/src", 52, true},
		{"/home/user/with space", 53, true},
		{"/home/user/ext4dir", 0, false}, // not FUSE
		{"/home/user/not-mounted", 0, false},
		{"/home/user/badmajmin", 0, false}, // unparseable maj:min
		{"/proc", 0, false},                // not FUSE
	} {
		minor, ok := connMinorFromMountinfo([]byte(sampleMountinfo), tc.mountpoint)
		if got, want := ok, tc.wantOK; got != want {
			t.Errorf("connMinorFromMountinfo(%q) ok=%v; want %v", tc.mountpoint, got, want)
			continue
		}
		if ok {
			if got, want := minor, tc.wantMinor; got != want {
				t.Errorf("connMinorFromMountinfo(%q) minor=%d; want %d", tc.mountpoint, got, want)
			}
		}
	}
}

func TestUnescapeMountinfo(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`/plain/path`, `/plain/path`},
		{`/with\040space`, `/with space`},
		{`/tab\011here`, "/tab\there"},
		{`/back\134slash`, `/back\slash`},
		{`/trailing\04`, `/trailing\04`},
	} {
		if got, want := unescapeMountinfo(tc.in), tc.want; got != want {
			t.Errorf("unescapeMountinfo(%q) = %q; want %q", tc.in, got, want)
		}
	}
}
