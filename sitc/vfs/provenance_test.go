// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/hanwen/go-fuse/v2/fuse"
)

func digestXattr(t *testing.T, node *VirtualFileNode) string {
	t.Helper()
	buf := make([]byte, sha256.Size*2)
	n, errno := node.Getxattr(t.Context(), "user.sha256", buf)
	if errno != 0 {
		t.Fatalf("Getxattr: %v", errno)
	}
	return string(buf[:n])
}

// TestLocalLowerReadAfterGetxattr checks that hashing a local lower file via
// Getxattr does not make it look CAS-backed: a following read must still
// serve the lower bytes instead of trying to fetch the computed digest from
// the (absent) CAS.
func TestLocalLowerReadAfterGetxattr(t *testing.T) {
	lower := t.TempDir()
	content := []byte("local lower payload")
	relPath := "sub/loc.txt"
	if err := os.MkdirAll(filepath.Join(lower, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lower, relPath), content, 0644); err != nil {
		t.Fatal(err)
	}

	// No CAS client: any CAS fetch fails, so a read that wrongly treats the
	// node as CAS-backed cannot succeed.
	v := New(Config{LocalLower: lower})
	node := v.newFileNode(relPath, v.attrNow(syscall.S_IFREG|0644, uint64(len(content)), 1), "", int64(len(content)), false)

	// Getxattr computes and caches the content digest.
	buf := make([]byte, sha256.Size*2)
	if _, errno := node.Getxattr(t.Context(), "user.sha256", buf); errno != 0 {
		t.Fatalf("Getxattr: %v", errno)
	}
	node.mu.Lock()
	gotDigest, casBacked := node.digest, node.casBacked
	node.mu.Unlock()
	if gotDigest == "" {
		t.Fatalf("Getxattr did not cache a digest")
	}
	if casBacked {
		t.Fatalf("Getxattr made the local node CAS-backed")
	}

	fhAny, _, errno := node.Open(t.Context(), syscall.O_RDONLY)
	if errno != 0 {
		t.Fatalf("Open after Getxattr: %v", errno)
	}
	fh := fhAny.(*VirtualFileHandle)
	defer fh.Release(t.Context())
	dest := make([]byte, len(content))
	res, errno := fh.Read(t.Context(), dest, 0)
	if errno != 0 {
		t.Fatalf("Read after Getxattr: %v", errno)
	}
	got, _ := res.Bytes(dest)
	if string(got) != string(content) {
		t.Errorf("Read = %q, want %q", got, content)
	}
}

// TestUpdateRegistrationPromotesLocalToCAS checks that registering a digest
// that already equals a local file's computed hash still flips the node to
// CAS-backed and reports a change, so the reader switches to the CAS content.
func TestUpdateRegistrationPromotesLocalToCAS(t *testing.T) {
	v := New(Config{})
	content := []byte("promote me")
	sum := sha256.Sum256(content)
	dig := hex.EncodeToString(sum[:])

	node := v.newFileNode("prom.txt", v.attrNow(syscall.S_IFREG|0644, uint64(len(content)), 1), "", int64(len(content)), false)
	// Simulate Getxattr having cached the digest on the still-local node.
	node.mu.Lock()
	node.digest = dig
	node.mu.Unlock()

	attr := v.attrNow(syscall.S_IFREG|0644, uint64(len(content)), 1)
	if changed := node.updateRegistration(attr, dig, int64(len(content))); !changed {
		t.Errorf("updateRegistration on same-digest local file = false, want true (must promote to CAS-backed)")
	}
	node.mu.Lock()
	casBacked := node.casBacked
	node.mu.Unlock()
	if !casBacked {
		t.Errorf("node not CAS-backed after registration")
	}

	// A second identical registration is now a no-op.
	if changed := node.updateRegistration(attr, dig, int64(len(content))); changed {
		t.Errorf("second identical updateRegistration = true, want false")
	}
}

// TestMutationClearsProvenance checks that a size change (copy-up truncate)
// drops the CAS-backed provenance so later reads use the upper bytes.
func TestMutationClearsProvenance(t *testing.T) {
	upper := t.TempDir()
	content := []byte("cas content")
	sum := sha256.Sum256(content)
	dig := hex.EncodeToString(sum[:])

	v := New(Config{UpperDir: upper})
	node := v.newFileNode("m.txt", v.attrNow(syscall.S_IFREG|0644, uint64(len(content)), 1), dig, int64(len(content)), true)

	var out fuse.AttrOut
	in := &fuse.SetAttrIn{}
	in.Valid = fuse.FATTR_SIZE
	in.Size = 0
	if errno := node.Setattr(t.Context(), nil, in, &out); errno != 0 {
		t.Fatalf("Setattr truncate: %v", errno)
	}
	node.mu.Lock()
	casBacked, gotDigest := node.casBacked, node.digest
	node.mu.Unlock()
	if casBacked {
		t.Errorf("node still CAS-backed after truncate")
	}
	if gotDigest != "" {
		t.Errorf("digest = %q after truncate, want empty", gotDigest)
	}
}

// TestGetxattrDoesNotClobberRegisteredDigest checks the writeback guard: a
// registration that installs a CAS digest while Getxattr is hashing the local
// bytes must win. The Getxattr writeback must never overwrite it.
func TestGetxattrDoesNotClobberRegisteredDigest(t *testing.T) {
	lower := t.TempDir()
	local := []byte("local bytes hash to X")
	relPath := "race.txt"
	if err := os.WriteFile(filepath.Join(lower, relPath), local, 0644); err != nil {
		t.Fatal(err)
	}
	casContent := []byte("different registered content")
	casSum := sha256.Sum256(casContent)
	casDig := hex.EncodeToString(casSum[:])

	for range 200 {
		v := New(Config{LocalLower: lower})
		node := v.newFileNode(relPath, v.attrNow(syscall.S_IFREG|0644, uint64(len(local)), 1), "", int64(len(local)), false)

		var wg sync.WaitGroup
		wg.Go(func() {
			buf := make([]byte, sha256.Size*2)
			_, _ = node.Getxattr(t.Context(), "user.sha256", buf)
		})
		wg.Go(func() {
			attr := v.attrNow(syscall.S_IFREG|0644, uint64(len(casContent)), 1)
			node.updateRegistration(attr, casDig, int64(len(casContent)))
		})
		wg.Wait()

		node.mu.Lock()
		casBacked, gotDigest := node.casBacked, node.digest
		node.mu.Unlock()
		// The registration always overwrites, so the node ends CAS-backed
		// with the registered digest; the Getxattr writeback must not have
		// clobbered it back to the locally computed hash.
		if !casBacked || gotDigest != casDig {
			t.Fatalf("registration clobbered by Getxattr: casBacked=%v digest=%q, want true/%q", casBacked, gotDigest, casDig)
		}
	}
}

// TestGetxattrAfterMutationDoesNotJoinOldHash checks that a caller after a
// completed mutation does not wait for or reuse a hash of the old content.
func TestGetxattrAfterMutationDoesNotJoinOldHash(t *testing.T) {
	upper := t.TempDir()
	relPath := "race"
	path := filepath.Join(upper, relPath)
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}

	v := New(Config{UpperDir: upper})
	node := v.newFileNode(relPath, v.attrNow(syscall.S_IFREG|0644, 0, 1), "", 0, false)

	oldContent := []byte("old content")
	writerReady := make(chan error, 1)
	releaseWriter := make(chan struct{})
	go func() {
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		writerReady <- err
		if err != nil {
			return
		}
		<-releaseWriter
		_, _ = f.Write(oldContent)
		_ = f.Close()
	}()

	first := make(chan string, 1)
	go func() { first <- digestXattr(t, node) }()
	if err := <-writerReady; err != nil {
		t.Fatalf("open FIFO writer: %v", err)
	}

	newContent := []byte("new content")
	tmp := filepath.Join(upper, "new")
	if err := os.WriteFile(tmp, newContent, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	node.InvalidateDigest()

	second := make(chan string, 1)
	go func() { second <- digestXattr(t, node) }()
	newSum := sha256.Sum256(newContent)
	want := hex.EncodeToString(newSum[:])
	var secondDigest string
	var firstDigest string
	select {
	case secondDigest = <-second:
	case <-time.After(2 * time.Second):
		// Release the old hash before failing so its goroutines can exit.
		close(releaseWriter)
		firstDigest = <-first
		secondDigest = <-second
		t.Errorf("post-mutation Getxattr joined the old digest computation")
	}
	if secondDigest != want {
		t.Errorf("second Getxattr = %q, want %q", secondDigest, want)
	}

	if firstDigest == "" {
		close(releaseWriter)
		firstDigest = <-first
	}
	if firstDigest != want {
		t.Errorf("first Getxattr after concurrent mutation = %q, want %q", firstDigest, want)
	}
}

// TestRegisterFilesRejectsMalformedHash checks that a registration whose hash
// is not a SHA-256 hex string is reported as an error instead of building a
// CAS-backed node the store could never resolve.
func TestRegisterFilesRejectsMalformedHash(t *testing.T) {
	v := New(Config{})
	for _, hash := range []string{"", "deadbeef", strings.Repeat("A", 64), strings.Repeat("z", 64)} {
		res := v.RegisterFiles(t.Context(), []FileRegistration{{Path: "out.o", Hash: hash, Size: 4}})
		if res[0].Err == nil {
			t.Errorf("RegisterFiles(hash=%q) accepted a malformed hash, want an error", hash)
		}
		if res[0].Injected {
			t.Errorf("RegisterFiles(hash=%q) injected a node for a malformed hash", hash)
		}
	}
}

// TestGetxattrOnDigestlessCASNodeFails checks that a CAS-backed node with no
// digest reports EIO instead of retrying forever. Registration validation
// prevents this state; the guard keeps a future one from hanging a FUSE
// handler thread.
func TestGetxattrOnDigestlessCASNodeFails(t *testing.T) {
	lower := t.TempDir()
	if err := os.WriteFile(filepath.Join(lower, "f.txt"), []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}
	v := New(Config{LocalLower: lower})
	node := v.newFileNode("f.txt", v.attrNow(syscall.S_IFREG|0644, 4, 1), "", 4, true)

	done := make(chan syscall.Errno, 1)
	go func() {
		buf := make([]byte, 64)
		_, errno := node.Getxattr(t.Context(), "user.sha256", buf)
		done <- errno
	}()
	select {
	case errno := <-done:
		if errno != syscall.EIO {
			t.Errorf("Getxattr on a digestless CAS node = %v, want EIO", errno)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Getxattr did not return: infinite retry loop")
	}
}
