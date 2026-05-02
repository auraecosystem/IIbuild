// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package digest

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
)

func TestIsHex(t *testing.T) {
	tests := []struct {
		input    byte
		expected bool
	}{
		// Valid digits
		{'0', true},
		{'5', true},
		{'9', true},

		// Valid lowercase hex
		{'a', true},
		{'f', true},

		// Invalid characters
		{'A', false}, // Function specifically targets lowercase
		{'g', false},
		{':', false},
		{'/', false},
		{' ', false},
	}

	for _, tt := range tests {
		result := IsHex(tt.input)
		if result != tt.expected {
			t.Errorf("IsHex(%q) = %v; want %v", tt.input, result, tt.expected)
		}
	}
}

// emptySHA256 is sha256("") in hex; it is the canonical hash of the empty blob.
const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

func TestNew(t *testing.T) {
	const goodHash = "8d969eef6ecad3c29a3a629280e686cf0c3f5d5a86aff3ca12020c923adc6c92"

	tests := []struct {
		name      string
		hash      string
		size      int64
		wantErr   bool
		errSubstr string
	}{
		{name: "valid", hash: goodHash, size: 42},
		{name: "valid_zero_size", hash: goodHash, size: 0},
		{name: "valid_large_size", hash: goodHash, size: 1 << 40},
		{name: "negative_size", hash: goodHash, size: -1, wantErr: true, errSubstr: "non-negative size"},
		{name: "too_short", hash: strings.Repeat("a", 63), size: 1, wantErr: true, errSubstr: "invalid length"},
		{name: "too_long", hash: strings.Repeat("a", 65), size: 1, wantErr: true, errSubstr: "invalid length"},
		{name: "empty_hash", hash: "", size: 0, wantErr: true, errSubstr: "invalid length"},
		{name: "uppercase_hex", hash: strings.ToUpper(goodHash), size: 1, wantErr: true, errSubstr: "invalid character"},
		{name: "non_hex_g", hash: strings.Repeat("g", 64), size: 1, wantErr: true, errSubstr: "invalid character"},
		{name: "space", hash: strings.Repeat(" ", 64), size: 1, wantErr: true, errSubstr: "invalid character"},
		{name: "underscore", hash: strings.Repeat("_", 64), size: 1, wantErr: true, errSubstr: "invalid character"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, err := New(tt.hash, tt.size)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("New(%q, %d) succeeded, want error", tt.hash, tt.size)
				}
				if !strings.Contains(err.Error(), tt.errSubstr) {
					t.Fatalf("New error %q does not contain %q", err, tt.errSubstr)
				}
				if d != Empty {
					t.Fatalf("New on error returned %v, want Empty", d)
				}
				return
			}
			if err != nil {
				t.Fatalf("New(%q, %d) returned unexpected error: %v", tt.hash, tt.size, err)
			}
			if d.Hash != tt.hash || d.Size != tt.size {
				t.Fatalf("New returned %v, want hash=%q size=%d", d, tt.hash, tt.size)
			}
		})
	}
}

func TestNewFromProto_DelegatesToNew(t *testing.T) {
	const goodHash = "8d969eef6ecad3c29a3a629280e686cf0c3f5d5a86aff3ca12020c923adc6c92"

	d, err := NewFromProto(&repb.Digest{Hash: goodHash, SizeBytes: 7})
	if err != nil {
		t.Fatalf("NewFromProto valid: unexpected error: %v", err)
	}
	if d.Hash != goodHash || d.Size != 7 {
		t.Fatalf("NewFromProto returned %v, want %s/7", d, goodHash)
	}

	if _, err := NewFromProto(&repb.Digest{Hash: "nope", SizeBytes: 0}); err == nil {
		t.Fatalf("NewFromProto with short hash should fail")
	}
}

func TestEmpty_IsCanonicalEmptyBlob(t *testing.T) {
	if Empty.Hash != emptySHA256 {
		t.Fatalf("Empty.Hash = %q, want %q", Empty.Hash, emptySHA256)
	}
	if Empty.Size != 0 {
		t.Fatalf("Empty.Size = %d, want 0", Empty.Size)
	}
}

func TestFromBlob_KnownVectors(t *testing.T) {
	tests := []struct {
		name string
		blob []byte
	}{
		{name: "empty", blob: []byte{}},
		{name: "hello", blob: []byte("hello")},
		{name: "binary_zero", blob: []byte{0x00}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := FromBlob(tt.blob)
			sum := sha256.Sum256(tt.blob)
			wantHash := hex.EncodeToString(sum[:])
			if got.Hash != wantHash {
				t.Fatalf("FromBlob hash = %q, want %q", got.Hash, wantHash)
			}
			if got.Size != int64(len(tt.blob)) {
				t.Fatalf("FromBlob size = %d, want %d", got.Size, len(tt.blob))
			}
		})
	}
}

func TestFromBlob_RandomLargeBlob(t *testing.T) {
	blob := make([]byte, 1<<20) // 1 MiB
	if _, err := rand.Read(blob); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	got := FromBlob(blob)
	sum := sha256.Sum256(blob)
	if got.Hash != hex.EncodeToString(sum[:]) {
		t.Fatalf("FromBlob hash mismatch on 1 MiB random blob")
	}
	if got.Size != int64(len(blob)) {
		t.Fatalf("FromBlob size = %d, want %d", got.Size, len(blob))
	}
}

func TestFromFile_MatchesFromBlob(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "blob")
	blob := []byte("the quick brown fox jumps over the lazy dog")
	if err := os.WriteFile(path, blob, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	fileD, err := FromFile(path)
	if err != nil {
		t.Fatalf("FromFile: %v", err)
	}
	blobD := FromBlob(blob)
	if fileD != blobD {
		t.Fatalf("FromFile = %v, FromBlob = %v", fileD, blobD)
	}
}

func TestFromFile_LargerThanBuffer(t *testing.T) {
	// The internal copy buffer is 32 KiB; cross several buffer fills to exercise
	// CopyBuffer beyond a single read.
	blob := make([]byte, 100*1024)
	for i := range blob {
		blob[i] = byte(i)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "big")
	if err := os.WriteFile(path, blob, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	got, err := FromFile(path)
	if err != nil {
		t.Fatalf("FromFile: %v", err)
	}
	want := FromBlob(blob)
	if got != want {
		t.Fatalf("FromFile/FromBlob mismatch on 100 KiB: %v vs %v", got, want)
	}
}

func TestFromFile_Missing(t *testing.T) {
	d, err := FromFile(filepath.Join(t.TempDir(), "does-not-exist"))
	if err == nil {
		t.Fatalf("FromFile on missing path: expected error")
	}
	if d != Empty {
		t.Fatalf("FromFile on error returned %v, want Empty", d)
	}
}

func TestFromMessage_Deterministic(t *testing.T) {
	m1 := &repb.Digest{Hash: strings.Repeat("a", 64), SizeBytes: 5}
	m2 := &repb.Digest{Hash: strings.Repeat("a", 64), SizeBytes: 5}

	d1, err := FromMessage(m1)
	if err != nil {
		t.Fatalf("FromMessage m1: %v", err)
	}
	d2, err := FromMessage(m2)
	if err != nil {
		t.Fatalf("FromMessage m2: %v", err)
	}
	if d1 != d2 {
		t.Fatalf("FromMessage not deterministic: %v vs %v", d1, d2)
	}

	m2.SizeBytes = 6
	d3, err := FromMessage(m2)
	if err != nil {
		t.Fatalf("FromMessage m2 changed: %v", err)
	}
	if d3 == d1 {
		t.Fatalf("FromMessage produced equal digests for distinct messages")
	}
}

func TestToProto_RoundTrip(t *testing.T) {
	const h = "8d969eef6ecad3c29a3a629280e686cf0c3f5d5a86aff3ca12020c923adc6c92"
	original, err := New(h, 99)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	roundTrip, err := NewFromProto(original.ToProto())
	if err != nil {
		t.Fatalf("NewFromProto: %v", err)
	}
	if roundTrip != original {
		t.Fatalf("round trip: %v -> %v", original, roundTrip)
	}
}

func TestString(t *testing.T) {
	if got := (Digest{}).String(); got != "" {
		t.Fatalf("zero Digest String() = %q, want \"\"", got)
	}
	d := Digest{Hash: "abc", Size: 7}
	if got, want := d.String(), "abc/7"; got != want {
		t.Fatalf("Digest.String() = %q, want %q", got, want)
	}
}

// Benchmarks

const validSHA = "8d969eef6ecad3c29a3a629280e686cf0c3f5d5a86aff3ca12020c923adc6c92"

var sha256Regexp = regexp.MustCompile(`^[a-f0-9]{64}$`)

func simpleDigestValidation(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		if !IsHex(s[i]) {
			return false
		}
	}
	return true
}

func regexDigestValidation(s string) bool {
	return sha256Regexp.MatchString(s)
}

func BenchmarkSimpleLoop(b *testing.B) {
	for b.Loop() {
		if !simpleDigestValidation(validSHA) {
			b.Error("expected true, got false")
		}
	}
}

func BenchmarkRegexp(b *testing.B) {
	for b.Loop() {
		if !regexDigestValidation(validSHA) {
			b.Error("expected true, got false")
		}
	}
}
