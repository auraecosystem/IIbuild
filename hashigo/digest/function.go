// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package digest

import (
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/twmb/murmur3"
	"github.com/zeebo/blake3"
	"google.golang.org/protobuf/proto"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"
)

// hasher describes how to compute digests for one REAPI digest function.
type hasher struct {
	fn         rpb.DigestFunction_Value // canonical enum value, never UNKNOWN.
	newHash    func() hash.Hash         // constructor for the underlying hash.
	hexLen     int                      // length of the hex-encoded hash.
	gitFraming bool                     // prepend "blob <size>\0" before content (GITSHA1).
	empty      Digest                   // digest of the empty blob, precomputed at init.
	emptyTree  Digest                   // digest of an empty Tree message, precomputed at init.
}

// registry maps each supported digest function to its hasher.
var registry = map[rpb.DigestFunction_Value]*hasher{
	rpb.DigestFunction_SHA256:  {fn: rpb.DigestFunction_SHA256, newHash: sha256.New, hexLen: 2 * sha256.Size},
	rpb.DigestFunction_SHA1:    {fn: rpb.DigestFunction_SHA1, newHash: sha1.New, hexLen: 2 * sha1.Size},
	rpb.DigestFunction_GITSHA1: {fn: rpb.DigestFunction_GITSHA1, newHash: sha1.New, hexLen: 2 * sha1.Size, gitFraming: true},
	rpb.DigestFunction_BLAKE3:  {fn: rpb.DigestFunction_BLAKE3, newHash: func() hash.Hash { return blake3.New() }, hexLen: 64},
	rpb.DigestFunction_MD5:     {fn: rpb.DigestFunction_MD5, newHash: md5.New, hexLen: 2 * md5.Size},
	rpb.DigestFunction_SHA384:  {fn: rpb.DigestFunction_SHA384, newHash: sha512.New384, hexLen: 2 * sha512.Size384},
	rpb.DigestFunction_SHA512:  {fn: rpb.DigestFunction_SHA512, newHash: sha512.New, hexLen: 2 * sha512.Size},
	// MurmurHash3 x64_128. The 16-byte digest is the library's canonical
	// serialization: the two 64-bit halves h1 then h2, each big-endian.
	rpb.DigestFunction_MURMUR3:    {fn: rpb.DigestFunction_MURMUR3, newHash: func() hash.Hash { return murmur3.New128() }, hexLen: 32},
	rpb.DigestFunction_VSO:        {fn: rpb.DigestFunction_VSO, newHash: func() hash.Hash { return newVSO() }, hexLen: 66},
	rpb.DigestFunction_SHA256TREE: {fn: rpb.DigestFunction_SHA256TREE, newHash: func() hash.Hash { return newSHA256Tree() }, hexLen: 64},
}

func init() {
	emptyTreeBytes, err := proto.Marshal(&rpb.Tree{Root: &rpb.Directory{}})
	if err != nil {
		panic(err)
	}
	for _, h := range registry {
		h.empty = Digest{Hash: h.sumBytes(nil)}
		h.emptyTree = Digest{Hash: h.sumBytes(emptyTreeBytes), SizeBytes: int64(len(emptyTreeBytes))}
	}
}

// Function is a handle to one supported REAPI digest function. It is a small
// comparable value; callers hold one (obtained via Lookup, ParseFunction, or
// the SHA256 default) and compute all digests through it. The zero value is
// invalid and panics on use.
type Function struct {
	h *hasher
}

// SHA256 is the default REAPI digest function.
var SHA256 = Function{registry[rpb.DigestFunction_SHA256]}

// canonical maps the zero value (UNKNOWN) to SHA-256 per the REAPI inference
// rules, leaving everything else unchanged.
func canonical(fn rpb.DigestFunction_Value) rpb.DigestFunction_Value {
	if fn == rpb.DigestFunction_UNKNOWN {
		return rpb.DigestFunction_SHA256
	}
	return fn
}

// Lookup returns the Function for a digest-function enum value. UNKNOWN is
// treated as SHA-256 per the REAPI inference rules. It returns an error for
// recognized-but-unsupported values.
func Lookup(v rpb.DigestFunction_Value) (Function, error) {
	h, ok := registry[canonical(v)]
	if !ok {
		return Function{}, fmt.Errorf("unsupported digest function %q", v)
	}
	return Function{h}, nil
}

// Supported reports whether v is a supported digest function. UNKNOWN is
// supported and treated as SHA-256.
func Supported(v rpb.DigestFunction_Value) bool {
	_, ok := registry[canonical(v)]
	return ok
}

// ParseFunction converts a digest-function name (case-insensitive, e.g.
// "sha256", "sha1", "blake3") to its Function. It rejects names that are
// unknown or not supported.
func ParseFunction(name string) (Function, error) {
	v, ok := rpb.DigestFunction_Value_value[strings.ToUpper(name)]
	if !ok {
		return Function{}, fmt.Errorf("unknown digest function %q", name)
	}
	h, ok := registry[rpb.DigestFunction_Value(v)]
	if !ok {
		return Function{}, fmt.Errorf("unsupported digest function %q", name)
	}
	return Function{h}, nil
}

// FunctionByName resolves a ByteStream resource-name segment (the lowercase
// enum name, e.g. "sha1") to a Function. recognized reports whether name is a
// digest-function enum name at all, so resource-name parsers can tell "not a
// function segment, keep parsing" (false, nil) apart from "recognized but
// unsupported function" (true, error).
func FunctionByName(name string) (fn Function, recognized bool, err error) {
	v, ok := rpb.DigestFunction_Value_value[strings.ToUpper(name)]
	if !ok || rpb.DigestFunction_Value(v) == rpb.DigestFunction_UNKNOWN {
		return Function{}, false, nil
	}
	h, ok := registry[rpb.DigestFunction_Value(v)]
	if !ok {
		return Function{}, true, fmt.Errorf("unsupported digest function %q", name)
	}
	return Function{h}, true, nil
}

// SupportedFunctions returns the supported digest functions, with SHA-256 first.
func SupportedFunctions() []rpb.DigestFunction_Value {
	return []rpb.DigestFunction_Value{
		rpb.DigestFunction_SHA256,
		rpb.DigestFunction_SHA1,
		rpb.DigestFunction_GITSHA1,
		rpb.DigestFunction_BLAKE3,
		rpb.DigestFunction_MD5,
		rpb.DigestFunction_SHA384,
		rpb.DigestFunction_SHA512,
		rpb.DigestFunction_MURMUR3,
		rpb.DigestFunction_VSO,
		rpb.DigestFunction_SHA256TREE,
	}
}

// Functions returns the supported digest functions as handles, in the same
// order as SupportedFunctions.
func Functions() []Function {
	vs := SupportedFunctions()
	fns := make([]Function, len(vs))
	for i, v := range vs {
		fns[i] = Function{registry[v]}
	}
	return fns
}

// FunctionFor resolves the digest function conveyed by a request enum for a
// digest with the given hash: UNKNOWN (an omitted field or resource-name
// segment) is inferred from the hash length per the REAPI rules (see
// InferOmitted). It returns an error for recognized-but-unsupported values.
func FunctionFor(v rpb.DigestFunction_Value, hash string) (Function, error) {
	if v == rpb.DigestFunction_UNKNOWN {
		return InferOmitted(len(hash)), nil
	}
	return Lookup(v)
}

// omittedFunctions lists the digest functions whose REAPI resource-name segment
// is omitted, in the preference order used to resolve hash-length collisions.
// MD5 precedes MURMUR3 because both produce 16-byte hashes and kajiya advertises
// both; an omitted 32-hex name is inferred as MD5. SHA256 precedes the other
// 64-hex functions, but BLAKE3 and SHA256TREE never reach inference because they
// always carry an explicit segment.
var omittedFunctions = []rpb.DigestFunction_Value{
	rpb.DigestFunction_SHA256,
	rpb.DigestFunction_SHA1,
	rpb.DigestFunction_MD5,
	rpb.DigestFunction_MURMUR3,
	rpb.DigestFunction_SHA384,
	rpb.DigestFunction_SHA512,
	rpb.DigestFunction_VSO,
}

// InferOmitted maps a hex hash length to the digest function a client meant
// when it omitted the {digest_function} resource-name segment. A spec-compliant
// resource name omits the segment for MD5, MURMUR3, SHA1, SHA256, SHA384,
// SHA512, and VSO, leaving the server to infer the function from the hash
// length and its advertised functions. GITSHA1, BLAKE3, and SHA256TREE always
// carry an explicit segment, so their shared 40/64-char lengths resolve to the
// legacy function. The lengths are distinct except for MD5 and MURMUR3 (both
// 32 hex); the inherent collision is resolved in favor of MD5. Lengths that
// match no omittable function fall back to SHA-256, leaving Validate to reject
// an invalid hash.
func InferOmitted(hexLen int) Function {
	for _, fn := range omittedFunctions {
		if registry[fn].hexLen == hexLen {
			return Function{registry[fn]}
		}
	}
	return SHA256
}

// IsZero reports whether f is the invalid zero value.
func (f Function) IsZero() bool {
	return f.h == nil
}

// Value returns the digest-function enum value.
func (f Function) Value() rpb.DigestFunction_Value {
	return f.h.fn
}

// String returns the lowercase digest-function name (e.g. "sha256").
func (f Function) String() string {
	return strings.ToLower(f.h.fn.String())
}

// HexLen returns the length of the hex-encoded hash.
func (f Function) HexLen() int {
	return f.h.hexLen
}

// Matches reports whether v (with UNKNOWN meaning SHA-256 per the REAPI
// inference rules) is this digest function. It is used to decide whether
// persisted digests are still valid under the function in use.
func (f Function) Matches(v rpb.DigestFunction_Value) bool {
	return canonical(v) == f.h.fn
}

// ResourceNameSegment returns the ByteStream resource-name {digest_function}
// path segment (e.g. "gitsha1", "blake3"), or "" when the segment is omitted.
// Per the REAPI grammar the {digest_function} component MUST be omitted for
// MD5, MURMUR3, SHA1, SHA256, SHA384, SHA512, and VSO; the server infers the
// function from the hash length and its advertised capabilities. The remaining
// functions (GITSHA1, BLAKE3, SHA256TREE) each share a hash length with one of
// those and are only distinguishable by the explicit segment, so they keep it.
func (f Function) ResourceNameSegment() string {
	switch f.h.fn {
	case rpb.DigestFunction_MD5,
		rpb.DigestFunction_MURMUR3,
		rpb.DigestFunction_SHA1,
		rpb.DigestFunction_SHA256,
		rpb.DigestFunction_SHA384,
		rpb.DigestFunction_SHA512,
		rpb.DigestFunction_VSO:
		return ""
	default:
		return f.String()
	}
}

// Empty returns the digest of the empty blob.
func (f Function) Empty() Digest {
	return f.h.empty
}

// EmptyTree returns the digest of an empty tree (Tree message with empty root
// directory).
func (f Function) EmptyTree() Digest {
	return f.h.emptyTree
}

// IsHex reports whether c is a lowercase hexadecimal digit.
func IsHex(c byte) bool {
	return (c-'0' <= 9) || (c-'a' <= 5)
}

// Validate creates a Digest from a hash string and size, validating the hash
// length and characters against the function.
func (f Function) Validate(hash string, size int64) (Digest, error) {
	if size < 0 {
		return Digest{}, fmt.Errorf("expected non-negative size, got %d", size)
	}
	if len(hash) != f.h.hexLen {
		return Digest{}, fmt.Errorf("hash %q has invalid length %d, expected %d for %s", hash, len(hash), f.h.hexLen, f.h.fn)
	}
	for i := range len(hash) {
		if !IsHex(hash[i]) {
			return Digest{}, fmt.Errorf("hash %q contains invalid character %q at position %d", hash, hash[i], i)
		}
	}
	return Digest{
		Hash:      hash,
		SizeBytes: size,
	}, nil
}

// FromProto converts a rpb.Digest into a Digest, validating it against the
// function.
func (f Function) FromProto(d *rpb.Digest) (Digest, error) {
	return f.Validate(d.GetHash(), d.GetSizeBytes())
}

// gitHeader returns the git object header that GITSHA-1 prepends to the content.
func gitHeader(size int64) []byte {
	return []byte("blob " + strconv.FormatInt(size, 10) + "\x00")
}

// sumBytes computes the hex digest of in-memory content.
func (h *hasher) sumBytes(b []byte) string {
	hh := h.newHash()
	if h.gitFraming {
		hh.Write(gitHeader(int64(len(b))))
	}
	hh.Write(b)
	return hex.EncodeToString(hh.Sum(nil))
}

// NewContentHasher returns a hash.Hash for streaming content of the given
// size. For git-framing functions (GITSHA-1) it pre-writes the "blob <size>\0"
// header, so size must be the final content size; size is ignored for other
// functions.
func (f Function) NewContentHasher(size int64) hash.Hash {
	hh := f.h.newHash()
	if f.h.gitFraming {
		hh.Write(gitHeader(size))
	}
	return hh
}

// FromBytes computes the digest of in-memory content.
func (f Function) FromBytes(b []byte) Digest {
	return Digest{
		Hash:      f.h.sumBytes(b),
		SizeBytes: int64(len(b)),
	}
}

// FromReader computes the digest of content read from r. size is the content
// size; it is required for git-framing digest functions (GITSHA-1) and may be
// -1 (unknown) otherwise.
func (f Function) FromReader(r io.Reader, size int64) (Digest, error) {
	if f.h.gitFraming && size < 0 {
		return Digest{}, fmt.Errorf("digest function %s requires a known content size", f.h.fn)
	}
	hh := f.NewContentHasher(size)
	bufp := copyBufPool.Get().(*[]byte)
	n, err := io.CopyBuffer(hh, r, *bufp)
	copyBufPool.Put(bufp)
	if err != nil {
		return Digest{}, err
	}
	if f.h.gitFraming && n != size {
		return Digest{}, fmt.Errorf("content size mismatch: expected %d, read %d", size, n)
	}
	return Digest{
		Hash:      hex.EncodeToString(hh.Sum(nil)),
		SizeBytes: n,
	}, nil
}

// FromFile computes the digest of a file.
func (f Function) FromFile(path string) (Digest, error) {
	fh, err := os.Open(path)
	if err != nil {
		return Digest{}, err
	}
	defer fh.Close()

	size := int64(-1)
	if f.h.gitFraming {
		fi, err := fh.Stat()
		if err != nil {
			return Digest{}, err
		}
		size = fi.Size()
	}
	return f.FromReader(fh, size)
}

// FromMessage computes the digest of a proto message.
func (f Function) FromMessage(m proto.Message) (Digest, error) {
	mb, err := proto.Marshal(m)
	if err != nil {
		return Digest{}, err
	}
	return f.FromBytes(mb), nil
}
