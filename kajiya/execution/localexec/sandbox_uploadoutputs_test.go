// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package localexec

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	iradix "github.com/hashicorp/go-immutable-radix/v2"

	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/execution/model"
)

// makeTrie wraps KajiyaDirectory entries in an already-keyed DirectoryTrie.
func makeTrie(kds map[string]*model.KajiyaDirectory) *model.DirectoryTrie {
	tx := iradix.New[*model.KajiyaDirectory]().Txn()
	for path, kd := range kds {
		tx.Insert([]byte(path), kd)
	}
	return tx.Commit()
}

// newFilesSandboxForTest builds a minimal Sandbox using the Files strategy:
// a CAS in a temp dir and a sandbox dir on disk. UploadOutputs only needs
// these for the Files strategy — no overlay or FUSE machinery required.
func newFilesSandboxForTest(t *testing.T) *Sandbox {
	t.Helper()
	cas, err := blobstore.New(t.Context(), filepath.Join(t.TempDir(), "cas"), true)
	if err != nil {
		t.Fatalf("blobstore.New: %v", err)
	}
	return &Sandbox{
		cas:        cas,
		sandboxDir: t.TempDir(),
		strategy:   Files,
	}
}

// actionWithOutputs builds a model.Action whose root KajiyaDirectory declares
// the given outputs. WorkingDir is "." so pathFromWorkDir == output name.
func actionWithOutputs(outputs []model.KajiyaOutput) *model.Action {
	root := &model.KajiyaDirectory{Outputs: outputs}
	return &model.Action{
		WorkingDir: ".",
		InputTrie:  makeTrie(map[string]*model.KajiyaDirectory{"": root}),
	}
}

// asViolationError unwraps the typed shape-violation error or fails the test.
func asViolationError(t *testing.T, err error) *model.OutputShapeViolationError {
	t.Helper()
	if err == nil {
		t.Fatalf("UploadOutputs: got nil error, want *OutputShapeViolationError")
	}
	var verr *model.OutputShapeViolationError
	if !errors.As(err, &verr) {
		t.Fatalf("UploadOutputs: got %T (%v), want *OutputShapeViolationError", err, err)
	}
	return verr
}

// TestUploadOutputs_ShapeViolations covers each branch in UploadOutputs
// where an on-disk output disagrees with its declared OutputPath type, plus
// a mixed-batch case ensuring that a single bad output does not stop us
// from recording the good ones.
func TestUploadOutputs_ShapeViolations(t *testing.T) {
	tests := []struct {
		name        string
		decl        model.FileType
		outputName  string
		setup       func(t *testing.T, fullPath string)
		wantSubstr  string
		wantSubject string
	}{
		{
			name:       "file where directory was declared",
			decl:       model.Directory,
			outputName: "out",
			setup: func(t *testing.T, fullPath string) {
				if err := os.WriteFile(fullPath, []byte("hi"), 0o644); err != nil {
					t.Fatalf("WriteFile: %v", err)
				}
			},
			wantSubstr:  "is a file, but was expected to be a directory",
			wantSubject: "out",
		},
		{
			name:       "directory where file was declared",
			decl:       model.File,
			outputName: "out",
			setup: func(t *testing.T, fullPath string) {
				if err := os.Mkdir(fullPath, 0o755); err != nil {
					t.Fatalf("Mkdir: %v", err)
				}
			},
			wantSubstr:  "is a directory, but was expected to be a file",
			wantSubject: "out",
		},
		{
			name:       "symlink to dir, declared as file",
			decl:       model.File,
			outputName: "out",
			setup: func(t *testing.T, fullPath string) {
				target := filepath.Join(filepath.Dir(fullPath), "target_dir")
				if err := os.Mkdir(target, 0o755); err != nil {
					t.Fatalf("Mkdir target: %v", err)
				}
				if err := os.Symlink(target, fullPath); err != nil {
					t.Fatalf("Symlink: %v", err)
				}
			},
			wantSubstr:  "links to directory, but was expected to link to a file",
			wantSubject: "out",
		},
		{
			name:       "symlink to file, declared as directory",
			decl:       model.Directory,
			outputName: "out",
			setup: func(t *testing.T, fullPath string) {
				target := filepath.Join(filepath.Dir(fullPath), "target_file")
				if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
					t.Fatalf("WriteFile target: %v", err)
				}
				if err := os.Symlink(target, fullPath); err != nil {
					t.Fatalf("Symlink: %v", err)
				}
			},
			wantSubstr:  "links to a file, but was expected to link to a directory",
			wantSubject: "out",
		},
		{
			name:       "special file (FIFO)",
			decl:       model.File,
			outputName: "out",
			setup: func(t *testing.T, fullPath string) {
				if err := syscall.Mkfifo(fullPath, 0o644); err != nil {
					t.Fatalf("Mkfifo: %v", err)
				}
			},
			wantSubstr:  "is a special file",
			wantSubject: "out",
		},
		{
			name:       "symlink to special file",
			decl:       model.File,
			outputName: "out",
			setup: func(t *testing.T, fullPath string) {
				target := filepath.Join(filepath.Dir(fullPath), "fifo_target")
				if err := syscall.Mkfifo(target, 0o644); err != nil {
					t.Fatalf("Mkfifo target: %v", err)
				}
				if err := os.Symlink(target, fullPath); err != nil {
					t.Fatalf("Symlink: %v", err)
				}
			},
			wantSubstr:  "links to a special file",
			wantSubject: "out",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sb := newFilesSandboxForTest(t)
			action := actionWithOutputs([]model.KajiyaOutput{{Name: tc.outputName, Type: tc.decl}})
			tc.setup(t, filepath.Join(sb.sandboxDir, tc.outputName))

			ar := &repb.ActionResult{}
			err := sb.UploadOutputs(action, ar)
			verr := asViolationError(t, err)

			if got, want := len(verr.Violations), 1; got != want {
				t.Fatalf("Violations: got %d, want %d (%v)", got, want, verr.Violations)
			}
			v := verr.Violations[0]
			if v.Type != "INVALID_ARGUMENT" {
				t.Errorf("Type = %q, want %q", v.Type, "INVALID_ARGUMENT")
			}
			if v.Subject != tc.wantSubject {
				t.Errorf("Subject = %q, want %q", v.Subject, tc.wantSubject)
			}
			if !strings.Contains(v.Description, tc.wantSubstr) {
				t.Errorf("Description = %q, want substring %q", v.Description, tc.wantSubstr)
			}
		})
	}
}

// TestUploadOutputs_MixedBatch confirms that a single shape violation does
// not abort processing of the other outputs: the good output ends up in the
// ActionResult, and the violation appears in the returned slice. This is the
// behavior the service layer relies on so the FailedPrecondition error
// reports every bad output the action produced, not just the first one.
func TestUploadOutputs_MixedBatch(t *testing.T) {
	sb := newFilesSandboxForTest(t)

	// Outputs must be sorted in declaration order for addOutputsToTrie's
	// invariants; pick names that sort with the good output first to verify
	// that processing continues past it into the bad one.
	action := actionWithOutputs([]model.KajiyaOutput{
		{Name: "good.txt", Type: model.File},
		{Name: "wrong_kind", Type: model.Directory},
	})
	if err := os.WriteFile(filepath.Join(sb.sandboxDir, "good.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatalf("WriteFile good: %v", err)
	}
	// "wrong_kind" was declared as a directory output but the action
	// produced a regular file at that path — the mismatch we want surfaced.
	if err := os.WriteFile(filepath.Join(sb.sandboxDir, "wrong_kind"), []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile wrong_kind: %v", err)
	}

	ar := &repb.ActionResult{}
	err := sb.UploadOutputs(action, ar)
	verr := asViolationError(t, err)

	if got, want := len(verr.Violations), 1; got != want {
		t.Fatalf("Violations: got %d, want %d (%v)", got, want, verr.Violations)
	}
	if got, want := verr.Violations[0].Subject, "wrong_kind"; got != want {
		t.Errorf("violation subject = %q, want %q", got, want)
	}

	// The good output must still have been recorded in ar.OutputFiles —
	// UploadOutputs does not bail out at the first violation, it accumulates
	// them so the caller sees the complete picture.
	if got, want := len(ar.OutputFiles), 1; got != want {
		t.Fatalf("OutputFiles: got %d, want %d", got, want)
	}
	if got, want := ar.OutputFiles[0].Path, "good.txt"; got != want {
		t.Errorf("recorded output path = %q, want %q", got, want)
	}
}
