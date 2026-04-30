// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package actioncache

import (
	"context"
	"strings"
	"testing"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/digest"
)

// newServiceForTest spins up a CAS-backed ActionCache Service rooted in
// per-test temp directories. Tests get the live Service and CAS to seed and
// inspect.
func newServiceForTest(t *testing.T) (*Service, *blobstore.ContentAddressableStorage) {
	t.Helper()
	ctx := context.Background()
	cas, err := blobstore.New(ctx, t.TempDir(), false)
	if err != nil {
		t.Fatalf("blobstore.New: %v", err)
	}
	ac, err := New(ctx, t.TempDir(), cas)
	if err != nil {
		t.Fatalf("actioncache.New: %v", err)
	}
	return &Service{ac: ac, cas: cas}, cas
}

// putBlob marshals m, stores it in the CAS, and returns its digest.
func putBlob(t *testing.T, cas *blobstore.ContentAddressableStorage, m proto.Message) *repb.Digest {
	t.Helper()
	b, err := proto.Marshal(m)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	d, err := cas.Put(b)
	if err != nil {
		t.Fatalf("cas.Put: %v", err)
	}
	return d.ToProto()
}

// putBytes stores the given raw bytes in the CAS and returns the digest.
func putBytes(t *testing.T, cas *blobstore.ContentAddressableStorage, b []byte) *repb.Digest {
	t.Helper()
	d, err := cas.Put(b)
	if err != nil {
		t.Fatalf("cas.Put: %v", err)
	}
	return d.ToProto()
}

// fakeDigest returns a syntactically-valid digest for a blob that is NOT in
// the CAS. The hash matches a real SHA-256 (so digest parsing succeeds), but
// nothing was uploaded with that content.
func fakeDigest() *repb.Digest {
	return digest.FromBlob([]byte("not-uploaded")).ToProto()
}

// putAction uploads a minimal Action (any content) so we have a valid
// actionDigest pointing at a real CAS blob.
func putAction(t *testing.T, cas *blobstore.ContentAddressableStorage) *repb.Digest {
	t.Helper()
	return putBlob(t, cas, &repb.Action{})
}

// TestGetActionResult_HideHits verifies --simulate_action_cache_misses:
// GetActionResult returns NotFound even when the action is cached on disk,
// while the underlying ActionCache.Get still works for the execution
// service's internal cache check.
func TestGetActionResult_HideHits(t *testing.T) {
	svc, cas := newServiceForTest(t)
	svc.hideHits = true

	actionDigest := putAction(t, cas)
	stdoutDigest := putBytes(t, cas, []byte("stdout"))
	ar := &repb.ActionResult{StdoutDigest: stdoutDigest}

	// Seed the action cache directly so we know there's a real hit on disk.
	d, err := digest.NewFromProto(actionDigest)
	if err != nil {
		t.Fatalf("digest.NewFromProto: %v", err)
	}
	if err := svc.ac.Put(d, ar); err != nil {
		t.Fatalf("ac.Put: %v", err)
	}

	// GetActionResult should still return NotFound.
	_, err = svc.GetActionResult(context.Background(), &repb.GetActionResultRequest{
		ActionDigest: actionDigest,
	})
	if err == nil {
		t.Fatal("GetActionResult: got nil error, want NotFound")
	}
	if got, want := status.Code(err), codes.NotFound; got != want {
		t.Errorf("status = %v, want %v", got, want)
	}

	// But the underlying storage layer (used by execution.Service) still
	// finds it. That's the whole point: the client thinks "miss", the
	// execute path returns the cached result.
	got, err := svc.ac.Get(d)
	if err != nil {
		t.Fatalf("ac.Get: %v", err)
	}
	if !proto.Equal(got, ar) {
		t.Errorf("ac.Get returned %v, want %v", got, ar)
	}
}

func TestUpdateActionResult_HappyPath(t *testing.T) {
	svc, cas := newServiceForTest(t)
	actionDigest := putAction(t, cas)
	outDigest := putBytes(t, cas, []byte("hello"))
	stdoutDigest := putBytes(t, cas, []byte("stdout"))
	stderrDigest := putBytes(t, cas, []byte("stderr"))

	ar := &repb.ActionResult{
		OutputFiles: []*repb.OutputFile{{
			Path:   "out/result.txt",
			Digest: outDigest,
		}},
		StdoutDigest: stdoutDigest,
		StderrDigest: stderrDigest,
	}

	got, err := svc.UpdateActionResult(context.Background(), &repb.UpdateActionResultRequest{
		ActionDigest: actionDigest,
		ActionResult: ar,
	})
	if err != nil {
		t.Fatalf("UpdateActionResult: %v", err)
	}
	if !proto.Equal(got, ar) {
		t.Errorf("returned ActionResult differs:\n got = %v\nwant = %v", got, ar)
	}
}

// TestUpdateActionResult_TreeWithPresentFiles verifies the happy path of the
// transitive Tree validation: when every file digest inlined in the Tree blob
// is also in the CAS, UpdateActionResult accepts the entry.
func TestUpdateActionResult_TreeWithPresentFiles(t *testing.T) {
	svc, cas := newServiceForTest(t)
	actionDigest := putAction(t, cas)

	rootFileDigest := putBytes(t, cas, []byte("root file"))
	childFileDigest := putBytes(t, cas, []byte("child file"))
	tree := &repb.Tree{
		Root: &repb.Directory{
			Files: []*repb.FileNode{{Name: "root.txt", Digest: rootFileDigest}},
		},
		Children: []*repb.Directory{{
			Files: []*repb.FileNode{{Name: "child.txt", Digest: childFileDigest}},
		}},
	}
	treeDigest := putBlob(t, cas, tree)

	ar := &repb.ActionResult{
		OutputDirectories: []*repb.OutputDirectory{{
			Path:       "out",
			TreeDigest: treeDigest,
		}},
	}
	if _, err := svc.UpdateActionResult(context.Background(), &repb.UpdateActionResultRequest{
		ActionDigest: actionDigest,
		ActionResult: ar,
	}); err != nil {
		t.Fatalf("UpdateActionResult: %v", err)
	}
}

func TestUpdateActionResult_RejectsMissingBlobs(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(t *testing.T, cas *blobstore.ContentAddressableStorage, ar *repb.ActionResult)
		wantSub string // substring expected in the error message
	}{
		{
			name: "missing output file",
			mutate: func(t *testing.T, _ *blobstore.ContentAddressableStorage, ar *repb.ActionResult) {
				ar.OutputFiles = []*repb.OutputFile{{
					Path:   "out/missing.txt",
					Digest: fakeDigest(),
				}}
			},
		},
		{
			name: "missing stdout",
			mutate: func(t *testing.T, _ *blobstore.ContentAddressableStorage, ar *repb.ActionResult) {
				ar.StdoutDigest = fakeDigest()
			},
		},
		{
			name: "missing stderr",
			mutate: func(t *testing.T, _ *blobstore.ContentAddressableStorage, ar *repb.ActionResult) {
				ar.StderrDigest = fakeDigest()
			},
		},
		{
			name: "missing tree digest",
			mutate: func(t *testing.T, _ *blobstore.ContentAddressableStorage, ar *repb.ActionResult) {
				ar.OutputDirectories = []*repb.OutputDirectory{{
					Path:       "out",
					TreeDigest: fakeDigest(),
				}}
			},
		},
		{
			name: "missing nested file under root directory",
			mutate: func(t *testing.T, cas *blobstore.ContentAddressableStorage, ar *repb.ActionResult) {
				// Build a Directory that references a file digest that
				// was never uploaded. The Directory blob itself is in
				// the CAS; the leaf file is not.
				rootDir := &repb.Directory{
					Files: []*repb.FileNode{{
						Name:   "missing.txt",
						Digest: fakeDigest(),
					}},
				}
				rootDigest := putBlob(t, cas, rootDir)
				ar.OutputDirectories = []*repb.OutputDirectory{{
					Path:                "out",
					RootDirectoryDigest: rootDigest,
				}}
			},
		},
		{
			name: "missing file inlined inside Tree.Root",
			mutate: func(t *testing.T, cas *blobstore.ContentAddressableStorage, ar *repb.ActionResult) {
				// The Tree blob is in the CAS, but the file digest it
				// references inline is not — the old shallow check would
				// have accepted this.
				tree := &repb.Tree{
					Root: &repb.Directory{
						Files: []*repb.FileNode{{
							Name:   "missing.txt",
							Digest: fakeDigest(),
						}},
					},
				}
				treeDigest := putBlob(t, cas, tree)
				ar.OutputDirectories = []*repb.OutputDirectory{{
					Path:       "out",
					TreeDigest: treeDigest,
				}}
			},
		},
		{
			name: "missing file inlined inside Tree.Children",
			mutate: func(t *testing.T, cas *blobstore.ContentAddressableStorage, ar *repb.ActionResult) {
				tree := &repb.Tree{
					Root: &repb.Directory{},
					Children: []*repb.Directory{{
						Files: []*repb.FileNode{{
							Name:   "missing.txt",
							Digest: fakeDigest(),
						}},
					}},
				}
				treeDigest := putBlob(t, cas, tree)
				ar.OutputDirectories = []*repb.OutputDirectory{{
					Path:       "out",
					TreeDigest: treeDigest,
				}}
			},
		},
		{
			name: "output directory with neither digest set",
			mutate: func(t *testing.T, _ *blobstore.ContentAddressableStorage, ar *repb.ActionResult) {
				ar.OutputDirectories = []*repb.OutputDirectory{{Path: "out"}}
			},
			wantSub: "neither TreeDigest nor RootDirectoryDigest",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			svc, cas := newServiceForTest(t)
			actionDigest := putAction(t, cas)

			ar := &repb.ActionResult{}
			tc.mutate(t, cas, ar)

			_, err := svc.UpdateActionResult(context.Background(), &repb.UpdateActionResultRequest{
				ActionDigest: actionDigest,
				ActionResult: ar,
			})
			if err == nil {
				t.Fatalf("UpdateActionResult succeeded; want error")
			}
			st, ok := status.FromError(err)
			if !ok {
				t.Fatalf("error is not a gRPC status: %v", err)
			}
			// The "neither digest set" case is a malformed request, not a missing
			// blob — it surfaces as InvalidArgument. Everything else is NOT_FOUND.
			wantCode := codes.NotFound
			if tc.wantSub != "" {
				wantCode = codes.InvalidArgument
				if !strings.Contains(st.Message(), tc.wantSub) {
					t.Errorf("error message %q does not contain %q", st.Message(), tc.wantSub)
				}
			}
			if st.Code() != wantCode {
				t.Errorf("status code = %s, want %s (msg: %s)", st.Code(), wantCode, st.Message())
			}
		})
	}
}

func TestUpdateActionResult_ActionDigestNotInCAS(t *testing.T) {
	svc, _ := newServiceForTest(t)

	_, err := svc.UpdateActionResult(context.Background(), &repb.UpdateActionResultRequest{
		ActionDigest: fakeDigest(),
		ActionResult: &repb.ActionResult{},
	})
	if err == nil {
		t.Fatalf("UpdateActionResult succeeded; want error")
	}
	if got, want := status.Code(err), codes.NotFound; got != want {
		t.Errorf("status code = %s, want %s", got, want)
	}
}

