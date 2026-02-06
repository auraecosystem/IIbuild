package hashfs_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.chromium.org/build/siso/hashfs"
	pb "go.chromium.org/build/siso/hashfs/proto"
	"go.chromium.org/build/siso/reapi/digest"
)

type mockDataSource struct {
	data map[string][]byte
}

type byteSource struct {
	name string
	b    []byte
}

func (b byteSource) Open(ctx context.Context) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(b.b)), nil
}

func (b byteSource) String() string {
	return b.name
}

func (m *mockDataSource) Source(ctx context.Context, d digest.Digest, name string) digest.Source {
	b, ok := m.data[d.Hash]
	if !ok {
		return nil
	}
	return byteSource{name: name, b: b}
}

func TestState_LazyDownload(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	content := []byte("lazy content")
	d := digest.FromBytes("lazy", content).Digest()

	ds := &mockDataSource{
		data: map[string][]byte{
			d.Hash: content,
		},
	}

	opts := hashfs.Option{
		StateFile:       filepath.Join(dir, ".siso_fs_state"),
		DataSource:      ds,
		OutputLocalLazy: true,
		OutputLocal: func(ctx context.Context, fname string) bool {
			return filepath.ToSlash(filepath.Base(fname)) == "out.txt"
		},
	}

	// Prepare a state with a file that is "missing" locally but known in state.
	// We simulate this by checking if SetState handles it correctly.
	// However, initialEntryStates logic relies on FS probing.
	// We need to ensure the file does NOT exist on disk.

	fstate := &pb.State{
		Entries: []*pb.Entry{
			{
				Id: &pb.FileID{
					ModTime: time.Now().UnixNano(),
				},
				Name: filepath.Join(dir, "out.txt"),
				Digest: &pb.Digest{
					Hash:      d.Hash,
					SizeBytes: d.SizeBytes,
				},
				// CmdHash is needed to be treated as generated file.
				CmdHash: []byte("cmdhash"),
			},
		},
	}

	hfs, err := hashfs.New(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer hfs.Close(ctx)

	// hashfs.New calls SetState in background.
	// Wait for it to finish to avoid race with the following SetState.
	err = hfs.WaitReady(ctx)
	if err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	err = hfs.SetState(ctx, fstate)
	if err != nil {
		t.Fatalf("SetState: %v", err)
	}

	err = hfs.WaitReady(ctx)
	if err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	// File should not exist immediately (or might effectively exist due to race if background is fast)
	// But we expect it to eventually exist.

	// Trigger background download manually since we moved logic to builder.go
	hfs.BackgroundDownload(ctx, dir, []string{"out.txt"})

	// Wait for background download
	start := time.Now()
	for {
		if time.Since(start) > 5*time.Second {
			t.Fatal("timeout waiting for lazy download")
		}
		_, err := os.Stat(filepath.Join(dir, "out.txt"))
		if err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	got, err := os.ReadFile(filepath.Join(dir, "out.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(content) {
		t.Errorf("got %q, want %q", got, content)
	}
}
