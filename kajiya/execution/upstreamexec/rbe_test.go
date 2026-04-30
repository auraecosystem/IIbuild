// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package upstreamexec_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/kajiya/actioncache"
	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/digest"
	"go.chromium.org/build/kajiya/execution/model"
	"go.chromium.org/build/kajiya/execution/upstreamexec"
)

// TestUpstreamExec_RBE verifies the proxy executor against a real upstream
// REAPI service, typically Google RBE.
//
// Defaults to the Chromium public RBE instance and a Chromium siso-chromium
// container image. Override any of them via KAJIYA_TEST_RBE_ENDPOINT,
// KAJIYA_TEST_RBE_INSTANCE, KAJIYA_TEST_RBE_CONTAINER_IMAGE. Skipped unless
// KAJIYA_TEST_RBE=1 (so it never runs in CI without explicit opt-in).
//
// Run manually with:
//
//	luci-auth login -scopes "https://www.googleapis.com/auth/cloud-platform"
//	KAJIYA_TEST_RBE=1 go test -run TestUpstreamExec_RBE -v ./execution/upstreamexec/
func TestUpstreamExec_RBE(t *testing.T) {
	if os.Getenv("KAJIYA_TEST_RBE") == "" {
		t.Skip("set KAJIYA_TEST_RBE=1 to run this test against a real upstream REAPI service")
	}
	endpoint := envOr("KAJIYA_TEST_RBE_ENDPOINT", "remotebuildexecution.googleapis.com:443")
	instance := envOr("KAJIYA_TEST_RBE_INSTANCE", "projects/rbe-chromium-untrusted/instances/default_instance")
	image := envOr("KAJIYA_TEST_RBE_CONTAINER_IMAGE", "docker://gcr.io/chops-public-images-prod/rbe/siso-chromium/linux:latest")
	image, err := resolveContainerImage(image)
	if err != nil {
		t.Fatalf("resolve container image %q: %v", image, err)
	}

	ctx := context.Background()
	baseDir := t.TempDir()

	conn, err := upstreamexec.Dial(endpoint, false)
	if err != nil {
		t.Fatalf("dial RBE: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	cas, err := blobstore.New(ctx, filepath.Join(baseDir, "cas"), true)
	if err != nil {
		t.Fatalf("create CAS: %v", err)
	}
	ac, err := actioncache.New(ctx, filepath.Join(baseDir, "ac"), cas)
	if err != nil {
		t.Fatalf("create AC: %v", err)
	}

	executor, err := upstreamexec.New(ctx, conn, cas, instance)
	if err != nil {
		t.Fatalf("create executor: %v", err)
	}

	// Build a trivial RBE-compatible action with the user-supplied container
	// image. The shell command writes "hello" into out/result.txt.
	actionDigest := putHelloActionWithImage(t, cas, image)

	action, err := model.LoadAction(actionDigest, cas)
	if err != nil {
		t.Fatalf("load action: %v", err)
	}

	// First call: forwards to RBE, returns the result, populates local CAS.
	ar1, err := executor.Execute(action, model.ExecuteOptions{})
	if err != nil {
		t.Fatalf("first Execute against RBE: %v", err)
	}
	if ar1.ExitCode != 0 {
		t.Fatalf("first call: exit code = %d, want 0", ar1.ExitCode)
	}
	if len(ar1.OutputFiles) != 1 || ar1.OutputFiles[0].Path != "out/result.txt" {
		t.Fatalf("unexpected output files: %+v", ar1.OutputFiles)
	}
	outDigest, err := digest.NewFromProto(ar1.OutputFiles[0].Digest)
	if err != nil {
		t.Fatalf("parse output digest: %v", err)
	}
	got, err := cas.Get(outDigest)
	if err != nil {
		t.Fatalf("read output from local CAS: %v", err)
	}
	if want := "hello\n"; string(got) != want {
		t.Errorf("output content = %q, want %q", string(got), want)
	}

	// Cache the result locally (mirrors what execution.Service does after
	// the executor returns).
	if err := ac.Put(actionDigest, ar1); err != nil {
		t.Fatalf("put result into local AC: %v", err)
	}

	// Verify the local action cache validation accepts what we just stored —
	// this exercises the round-trip that the localexec/actioncache fixes enable.
	ar2, err := ac.Get(actionDigest)
	if err != nil {
		t.Fatalf("read back from local AC: %v", err)
	}
	if !proto.Equal(ar1, ar2) {
		t.Errorf("ActionResult does not round-trip through local AC")
	}
}

// envOr returns os.Getenv(key) if non-empty, otherwise fallback.
func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// resolveContainerImage rewrites a tag-based "docker://<registry>/<repo>:<tag>"
// reference to its current digest-pinned form
// "docker://<registry>/<repo>@sha256:<hex>" by querying the registry's v2
// manifest endpoint. Already-pinned references and non-docker:// references
// are returned unchanged. RBE's command validator rejects tag references, so
// callers must pin to a digest before submitting an action.
func resolveContainerImage(image string) (string, error) {
	const prefix = "docker://"
	if !strings.HasPrefix(image, prefix) {
		return image, nil
	}
	rest := image[len(prefix):]
	if strings.Contains(rest, "@sha256:") {
		return image, nil
	}
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		return "", fmt.Errorf("missing registry component")
	}
	registry, repoAndTag := rest[:slash], rest[slash+1:]
	tagSep := strings.LastIndexByte(repoAndTag, ':')
	if tagSep < 0 {
		return "", fmt.Errorf("missing tag component")
	}
	repo, tag := repoAndTag[:tagSep], repoAndTag[tagSep+1:]

	url := fmt.Sprintf("https://%s/v2/%s/manifests/%s", registry, repo, tag)
	req, err := http.NewRequest(http.MethodHead, url, nil)
	if err != nil {
		return "", fmt.Errorf("build manifest request: %w", err)
	}
	req.Header.Set("Accept", strings.Join([]string{
		"application/vnd.docker.distribution.manifest.v2+json",
		"application/vnd.docker.distribution.manifest.list.v2+json",
		"application/vnd.oci.image.manifest.v1+json",
		"application/vnd.oci.image.index.v1+json",
	}, ","))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch manifest: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("manifest HEAD %s: status %s", url, resp.Status)
	}
	d := resp.Header.Get("Docker-Content-Digest")
	if d == "" {
		return "", fmt.Errorf("manifest response missing Docker-Content-Digest header")
	}
	return fmt.Sprintf("%s%s/%s@%s", prefix, registry, repo, d), nil
}

// putHelloActionWithImage uploads a REAPI action that runs
// `/bin/sh -c "echo hello > out/result.txt"` with platform.container-image
// pinned to the given image. Returns the action digest.
func putHelloActionWithImage(t *testing.T, cas *blobstore.ContentAddressableStorage, image string) digest.Digest {
	t.Helper()

	putProto := func(m proto.Message) *repb.Digest {
		t.Helper()
		b, err := proto.Marshal(m)
		if err != nil {
			t.Fatalf("marshal proto: %v", err)
		}
		d, err := cas.Put(b)
		if err != nil {
			t.Fatalf("put proto: %v", err)
		}
		return d.ToProto()
	}

	outDirDigest := putProto(&repb.Directory{})
	rootDigest := putProto(&repb.Directory{
		Directories: []*repb.DirectoryNode{
			{Name: "out", Digest: outDirDigest},
		},
	})
	platform := &repb.Platform{
		Properties: []*repb.Platform_Property{
			{Name: "container-image", Value: image},
		},
	}
	cmdDigest := putProto(&repb.Command{
		Arguments:   []string{"/bin/sh", "-c", "echo hello > out/result.txt"},
		OutputFiles: []string{"out/result.txt"},
		OutputPaths: []string{"out/result.txt"},
		Platform:    platform,
	})
	actionPb := putProto(&repb.Action{
		CommandDigest:   cmdDigest,
		InputRootDigest: rootDigest,
		Platform:        platform,
	})
	ad, err := digest.NewFromProto(actionPb)
	if err != nil {
		t.Fatalf("parse action digest: %v", err)
	}
	return ad
}
