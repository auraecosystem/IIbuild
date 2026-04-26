// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package localexec

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	errpb "google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/digest"
	"go.chromium.org/build/kajiya/execution/model"
)

// SandboxStrategy is an enum that defines the different sandbox strategies that can be used.
type SandboxStrategy int

const (
	// Files creates a sandbox directory for the input root. Each input file is copied into the
	// sandbox via clonefile (on macOS) or hardlink (on other OS). There is no protection
	// against modification of the input files. This strategy requires O(n+m) time with
	// n = number of input directories, m = number of input files.
	Files SandboxStrategy = iota

	// OverlayFS is similar to Files, but Kajiya will mount an overlayfs filesystem over the
	// sandbox to redirect any writes into a separate "upper" directory. This ensures that the
	// action cannot modify any files in the CAS.
	OverlayFS

	// NestedOverlayFS is an experimental strategy that materializes each directory of the input
	// root only once (even across actions) inside a tree repository and reuses them across
	// actions. It then mounts each input directory from the repository into the location inside
	// the sandbox as a separate overlayfs. This reduces the time needed for building the
	// sandbox to amortized O(n), with n = number of input directories, under the assumption
	// that most actions share the majority of their input dirs.
	NestedOverlayFS

	// FuseFS mounts a FUSE filesystem for the lifetime of the Kajiya process that serves
	// CAS files on demand as a virtual directory tree. For each action, the input tree is
	// registered as a dynamic subtree in the FUSE mount (no file materialization at all).
	// Overlayfs is mounted on top for write redirection, same as the OverlayFS strategy.
	FuseFS
)

// Sandbox manages the sandbox environment for an action.
type Sandbox struct {
	// The CAS to use.
	cas   *blobstore.ContentAddressableStorage
	trees *TreeRepository

	// The directory of the sandbox.
	sandboxDir string

	// Whether to use overlayfs for the sandbox.
	strategy        SandboxStrategy
	overlayLowerDir string
	overlayUpperDir string
	overlayWorkDir  string
	extraNsjailArgs []string

	// FuseFS-specific machinery. Nil for non-FUSE strategies.
	fuse          *fuseBackend
	fuseSandboxID string

	// Input tracing recorder. When non-nil, file opens through the FUSE
	// layer are recorded for reporting as auxiliary metadata.
	recorder *AccessRecorder
}

// Id returns a unique identifier for the mount point of a directory. This is used to construct
// mount paths in the overlay filesystem. We use the address of the directory as the identifier,
// because it's unique, cheap to compute, deterministic, and short enough to be used as a filename.
// It is not visible to the action itself, and the sandbox is deleted after each action, so it
// doesn't matter that these IDs aren't stable across Kajiya invocations.
func mountID(dir *model.KajiyaDirectory) string {
	// Drop the "0x". It's cleaner.
	return fmt.Sprintf("%p", dir)[2:]
}

// Prepare creates the directories and files in the sandbox for the given DirectoryTrie.
func (sb *Sandbox) Prepare(action *model.Action) (err error) {
	switch sb.strategy {
	case NestedOverlayFS:
		// Ensure that we have all directories required to build our sandbox.
		if err = sb.trees.EnsureDirectory(action.InputTrie); err != nil {
			return err
		}
		fallthrough
	case OverlayFS:
		// Create the lower, upper, work directories required by overlayfs.
		sb.overlayLowerDir = filepath.Join(sb.sandboxDir, "lower")
		if err = os.Mkdir(sb.overlayLowerDir, 0755); err != nil {
			return fmt.Errorf("failed to create overlay lower directory: %w", err)
		}
		sb.overlayUpperDir = filepath.Join(sb.sandboxDir, "upper")
		if err = os.Mkdir(sb.overlayUpperDir, 0755); err != nil {
			return fmt.Errorf("failed to create overlay upper directory: %w", err)
		}
		sb.overlayWorkDir = filepath.Join(sb.sandboxDir, "work")
		if err = os.Mkdir(sb.overlayWorkDir, 0755); err != nil {
			return fmt.Errorf("failed to create overlay work directory: %w", err)
		}
	case FuseFS:
		// Create upper and work directories for overlayfs. The lower directory
		// is served by the FUSE filesystem, so no materialization is needed.
		sb.overlayUpperDir = filepath.Join(sb.sandboxDir, "upper")
		if err = os.Mkdir(sb.overlayUpperDir, 0755); err != nil {
			return fmt.Errorf("failed to create overlay upper directory: %w", err)
		}
		sb.overlayWorkDir = filepath.Join(sb.sandboxDir, "work")
		if err = os.Mkdir(sb.overlayWorkDir, 0755); err != nil {
			return fmt.Errorf("failed to create overlay work directory: %w", err)
		}

		// Register the input tree with the FUSE filesystem. This creates the
		// entire directory tree as virtual inodes backed by CAS -- no files
		// are materialized on disk.
		sb.fuseSandboxID = filepath.Base(sb.sandboxDir)
		sb.overlayLowerDir, err = sb.fuse.RegisterSandbox(
			sb.fuseSandboxID, action.InputTrie, sb.cas, sb.recorder)
		if err != nil {
			return fmt.Errorf("failed to register sandbox with FUSE: %w", err)
		}

		// Create output parent directories in the overlayfs upper layer.
		// The FUSE lower layer only serves immutable CAS content; output
		// directory structure is per-action and belongs in the upper layer.
		action.InputTrie.Root().Walk(func(k []byte, dir *model.KajiyaDirectory) bool {
			if len(dir.Outputs) == 0 {
				return false
			}
			dirPath := filepath.Join(sb.overlayUpperDir, string(k))
			if err = os.MkdirAll(dirPath, 0755); err != nil {
				err = fmt.Errorf("failed to create output parent in upper layer: %w", err)
				return true
			}
			if err = CreateOutputDirectories(dirPath, dir); err != nil {
				return true
			}
			return false
		})
		if err != nil {
			return err
		}

	}

	// The input tree is mounted at action.EffectiveInputRootAbsolutePath()
	// inside the sandbox. By default that's "/mnt", but the client can ask
	// for a different absolute path via the "InputRootAbsolutePath"
	// Platform property when its tools have absolute paths baked in.
	inputRootMount := action.EffectiveInputRootAbsolutePath()

	// FuseFS handles the entire input tree via FUSE inodes, so we skip
	// the materialization walk.
	if sb.strategy != FuseFS {
		action.InputTrie.Root().Walk(func(k []byte, dir *model.KajiyaDirectory) bool {
			// Create the directory in the sandbox.
			switch sb.strategy {
			case Files:
				dirPath := filepath.Join(sb.sandboxDir, string(k))
				if err = MaterializeDirectory(sb.cas, dirPath, dir, true); err != nil {
					return true
				}
			case OverlayFS:
				dirPath := filepath.Join(sb.overlayLowerDir, string(k))
				if err = MaterializeDirectory(sb.cas, dirPath, dir, true); err != nil {
					return true
				}
			case NestedOverlayFS:
				mntTarget := filepath.Join(inputRootMount, string(k))
				mntLowerDir := sb.trees.Path(dir.Digest)
				mntUpperDir := filepath.Join(sb.overlayUpperDir, mountID(dir))
				if err = os.Mkdir(mntUpperDir, 0755); err != nil {
					return true
				}
				mntWorkDir := filepath.Join(sb.overlayWorkDir, mountID(dir))
				if err = os.Mkdir(mntWorkDir, 0755); err != nil {
					return true
				}

				sb.extraNsjailArgs = append(
					sb.extraNsjailArgs,
					"--mount",
					fmt.Sprintf("overlay:%s:overlay:lowerdir=%s,upperdir=%s,workdir=%s,userxattr,index=off,xino=off,volatile",
						mntTarget,
						mntLowerDir,
						mntUpperDir,
						mntWorkDir,
					),
				)
			}

			return false
		})

		if err != nil {
			return err
		}
	}

	switch sb.strategy {
	case Files:
		sb.extraNsjailArgs = append(
			sb.extraNsjailArgs,
			"--bindmount",
			fmt.Sprintf("%s:%s", sb.sandboxDir, inputRootMount),
		)
	case OverlayFS, FuseFS:
		sb.extraNsjailArgs = append(
			sb.extraNsjailArgs,
			"--mount",
			fmt.Sprintf("overlay:%s:overlay:lowerdir=%s,upperdir=%s,workdir=%s,userxattr,index=off,xino=off,volatile",
				inputRootMount,
				sb.overlayLowerDir,
				sb.overlayUpperDir,
				sb.overlayWorkDir,
			),
		)
	}

	return nil
}

// buildMerkleTree recursively walks through the given directory and builds a
// Merkle tree. It returns the root Directory and a flat slice of all
// descendant Directory protos, ordered such that any Directory referenced by
// another Directory appears before its referrer (post-order DFS / leaves
// first). This is the order REAPI calls "topologically sorted" on
// OutputDirectory.is_topologically_sorted: it lets a streaming client process
// each Directory as soon as it arrives, since by then every Directory it
// references has already been seen.
func (sb *Sandbox) buildMerkleTree(path string) (*repb.Directory, []*repb.Directory, error) {
	dir := &repb.Directory{}
	var descendants []*repb.Directory

	dirEntries, err := os.ReadDir(path)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read directory: %w", err)
	}

	for _, dirEntry := range dirEntries {
		// TODO: Add symlink support?
		if dirEntry.IsDir() {
			subRoot, subDescendants, err := sb.buildMerkleTree(filepath.Join(path, dirEntry.Name()))
			if err != nil {
				return nil, nil, fmt.Errorf("failed to build merkle tree: %w", err)
			}
			d, err := digest.FromMessage(subRoot)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to get digest: %w", err)
			}
			dir.Directories = append(dir.Directories, &repb.DirectoryNode{
				Name:   dirEntry.Name(),
				Digest: d.ToProto(),
			})
			// Append the subtree's descendants first, then the subtree's
			// root: that keeps the post-order invariant (each Directory
			// precedes anything that references it).
			descendants = append(descendants, subDescendants...)
			descendants = append(descendants, subRoot)
		} else {
			d, err := digest.FromFile(filepath.Join(path, dirEntry.Name()))
			if err != nil {
				return nil, nil, fmt.Errorf("failed to get digest: %w", err)
			}
			fi, err := dirEntry.Info()
			if err != nil {
				return nil, nil, fmt.Errorf("failed to get file info: %w", err)
			}
			fileNode := &repb.FileNode{
				Name:         dirEntry.Name(),
				Digest:       d.ToProto(),
				IsExecutable: fi.Mode()&0111 != 0,
			}
			err = sb.cas.Adopt(d, filepath.Join(path, dirEntry.Name()))
			if err != nil {
				return nil, nil, fmt.Errorf("failed to move file into CAS: %w", err)
			}
			dir.Files = append(dir.Files, fileNode)
		}
	}

	dirBytes, err := proto.Marshal(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to marshal directory: %w", err)
	}
	if _, err = sb.cas.Put(dirBytes); err != nil {
		return nil, nil, err
	}

	return dir, descendants, nil
}

// outputFullPath returns the on-disk location of an output named `name` in
// directory `k` (relative to the input root) for the current sandbox
// strategy. Each strategy stores writable output files in a different
// place: Files writes directly into the sandbox dir, OverlayFS/FuseFS into
// the shared overlay upper dir, and NestedOverlayFS into a per-directory
// overlay upper dir keyed by mountID.
func (sb *Sandbox) outputFullPath(k []byte, dir *model.KajiyaDirectory, name string) string {
	switch sb.strategy {
	case Files:
		return filepath.Join(sb.sandboxDir, string(k), name)
	case OverlayFS, FuseFS:
		return filepath.Join(sb.overlayUpperDir, string(k), name)
	case NestedOverlayFS:
		return filepath.Join(sb.overlayUpperDir, mountID(dir), name)
	}
	return ""
}

// shapeViolation builds a PreconditionFailure violation describing an
// output whose on-disk shape does not match what the action declared.
func shapeViolation(subject, format string, args ...any) *errpb.PreconditionFailure_Violation {
	return &errpb.PreconditionFailure_Violation{
		Type:        "INVALID_ARGUMENT",
		Subject:     subject,
		Description: fmt.Sprintf(format, args...),
	}
}

// UploadOutputs moves all outputs declared in the Command into the CAS and
// updates the OutputDirectories, OutputFiles, and OutputSymlinks attributes
// of actionResult with metadata about them. Per-output shape mismatches are
// dispatched to dedicated helpers based on lstat: regular file → file
// helper, directory → directory helper, symlink → symlink helper.
//
// Hard I/O errors (CAS write failures, lstat failures other than not-exists)
// are returned as plain errors. Shape mismatches between the produced output
// and the declared OutputPath type are accumulated and returned together as
// a *model.OutputShapeViolationError so the service layer can translate the
// full set into a single FailedPrecondition status.
func (sb *Sandbox) UploadOutputs(action *model.Action, actionResult *repb.ActionResult) (err error) {
	var violations []*errpb.PreconditionFailure_Violation
	action.InputTrie.Root().Walk(func(k []byte, dir *model.KajiyaDirectory) bool {
		for _, outputPath := range dir.Outputs {
			fullPath := sb.outputFullPath(k, dir, outputPath.Name)
			var pathFromWorkDir string
			pathFromWorkDir, err = filepath.Rel(action.WorkingDir, filepath.Join(string(k), outputPath.Name))
			if err != nil {
				slog.Error("failed to get relative path", "error", err)
				return true
			}

			var lfi os.FileInfo
			lfi, err = os.Lstat(fullPath)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					// Ignore non-existing output files. Suppress the log for
					// clang-crashreports, which is almost never present.
					if filepath.Base(outputPath.Name) != "clang-crashreports" {
						slog.Warn("ignoring missing output", "path", fullPath)
					}
					err = nil
					continue
				}
				return true
			}

			var v *errpb.PreconditionFailure_Violation
			switch {
			case lfi.Mode()&os.ModeSymlink != 0:
				fi, serr := os.Stat(fullPath)
				if serr != nil {
					// Ignore dangling symlinks.
					slog.Warn("ignoring dangling symlink output", "path", fullPath)
					continue
				}
				v = sb.collectOutputSymlink(pathFromWorkDir, fi, outputPath.Type, actionResult)
			case lfi.IsDir():
				v, err = sb.collectOutputDirectory(fullPath, pathFromWorkDir, outputPath.Type, action.OutputDirectoryFormat, actionResult)
			case lfi.Mode().IsRegular():
				v, err = sb.collectOutputFile(fullPath, pathFromWorkDir, lfi, outputPath.Type, actionResult)
			default:
				v = shapeViolation(pathFromWorkDir, "output %q is a special file (mode: %q), which is not supported", pathFromWorkDir, lfi.Mode().String())
			}
			if err != nil {
				return true
			}
			if v != nil {
				violations = append(violations, v)
			}
		}
		return false
	})
	if err != nil {
		return err
	}
	if len(violations) > 0 {
		return &model.OutputShapeViolationError{Violations: violations}
	}
	return nil
}

// collectOutputFile uploads a regular-file output to the CAS and appends an
// OutputFile entry to ar. Returns a violation (and nil error) if the
// declared output type expected a directory.
func (sb *Sandbox) collectOutputFile(fullPath, pathFromWorkDir string, lfi os.FileInfo, decl model.FileType, ar *repb.ActionResult) (*errpb.PreconditionFailure_Violation, error) {
	if decl == model.Directory {
		return shapeViolation(pathFromWorkDir, "output %q is a file, but was expected to be a directory", pathFromWorkDir), nil
	}
	d, err := digest.FromFile(fullPath)
	if err != nil {
		return nil, err
	}
	if err := sb.cas.Adopt(d, fullPath); err != nil {
		return nil, err
	}
	ar.OutputFiles = append(ar.OutputFiles, &repb.OutputFile{
		Path:         pathFromWorkDir,
		Digest:       d.ToProto(),
		IsExecutable: lfi.Mode()&0111 != 0,
	})
	return nil, nil
}

// collectOutputDirectory builds a Merkle tree from a directory output,
// uploads it in the requested shape (TREE_ONLY / DIRECTORY_ONLY / both),
// and appends an OutputDirectory entry to ar. Returns a violation (and nil
// error) if the declared output type expected a file.
func (sb *Sandbox) collectOutputDirectory(fullPath, pathFromWorkDir string, decl model.FileType, format repb.Command_OutputDirectoryFormat, ar *repb.ActionResult) (*errpb.PreconditionFailure_Violation, error) {
	if decl == model.File {
		return shapeViolation(pathFromWorkDir, "output %q is a directory, but was expected to be a file", pathFromWorkDir), nil
	}
	od, err := sb.uploadOutputDirectory(fullPath, pathFromWorkDir, format)
	if err != nil {
		return nil, err
	}
	ar.OutputDirectories = append(ar.OutputDirectories, od)
	return nil, nil
}

// collectOutputSymlink classifies a symlink output by what its target's
// stat resolves to (file, directory, or special) and appends the
// appropriate OutputSymlink/OutputFileSymlink/OutputDirectorySymlink entry
// to ar. Returns a violation when the declared output type contradicts the
// link target's shape (e.g., declared File but target is a directory).
func (sb *Sandbox) collectOutputSymlink(pathFromWorkDir string, fi os.FileInfo, decl model.FileType, ar *repb.ActionResult) *errpb.PreconditionFailure_Violation {
	target := fi.Name()
	switch {
	case fi.Mode().IsDir():
		switch decl {
		case model.File:
			return shapeViolation(pathFromWorkDir, "output %q links to directory, but was expected to link to a file", pathFromWorkDir)
		case model.Directory:
			ar.OutputDirectorySymlinks = append(ar.OutputDirectorySymlinks, &repb.OutputSymlink{ //nolint:staticcheck
				Path:   pathFromWorkDir,
				Target: target,
			})
		case model.Unknown:
			ar.OutputSymlinks = append(ar.OutputSymlinks, &repb.OutputSymlink{
				Path:   pathFromWorkDir,
				Target: target,
			})
		}
	case fi.Mode().IsRegular():
		switch decl {
		case model.File:
			ar.OutputFileSymlinks = append(ar.OutputFileSymlinks, &repb.OutputSymlink{ //nolint:staticcheck
				Path:   pathFromWorkDir,
				Target: target,
			})
		case model.Directory:
			return shapeViolation(pathFromWorkDir, "output %q links to a file, but was expected to link to a directory", pathFromWorkDir)
		case model.Unknown:
			ar.OutputSymlinks = append(ar.OutputSymlinks, &repb.OutputSymlink{
				Path:   pathFromWorkDir,
				Target: target,
			})
		}
	default:
		return shapeViolation(pathFromWorkDir, "output %q links to a special file (mode: %q), which is not supported", pathFromWorkDir, fi.Mode().String())
	}
	return nil
}

// uploadOutputDirectory walks an output directory on disk, uploads it to the
// CAS in the shape requested by the Command, and returns the populated
// OutputDirectory message:
//
//   - TREE_ONLY (default): Tree blob only, OutputDirectory.tree_digest set.
//   - DIRECTORY_ONLY: per-Directory blobs only, OutputDirectory.root_directory_digest set.
//   - TREE_AND_DIRECTORY: both blob shapes, both digests set.
//
// Storing each Directory blob individually (when requested) lets the local
// action cache validate references transitively from RootDirectoryDigest
// later; otherwise a TREE_ONLY result is verified shallowly via the Tree
// blob's presence alone.
func (sb *Sandbox) uploadOutputDirectory(fullPath, pathFromWorkDir string, format repb.Command_OutputDirectoryFormat) (*repb.OutputDirectory, error) {
	root, descendants, err := sb.buildMerkleTree(fullPath)
	if err != nil {
		return nil, err
	}

	wantTree := format != repb.Command_DIRECTORY_ONLY
	wantRootDir := format != repb.Command_TREE_ONLY

	od := &repb.OutputDirectory{
		Path: pathFromWorkDir,
		// buildMerkleTree returns descendants in post-order DFS, so any
		// Directory in tree.Children precedes anything that references it.
		// Setting this lets streaming clients skip a full materialisation
		// pass when consuming the Tree blob.
		IsTopologicallySorted: true,
	}

	if wantRootDir {
		rootBytes, err := proto.Marshal(root)
		if err != nil {
			return nil, err
		}
		rootDigest, err := sb.cas.Put(rootBytes)
		if err != nil {
			return nil, err
		}
		for _, dir := range descendants {
			dirBytes, err := proto.Marshal(dir)
			if err != nil {
				return nil, err
			}
			if _, err := sb.cas.Put(dirBytes); err != nil {
				return nil, err
			}
		}
		od.RootDirectoryDigest = rootDigest.ToProto()
	}

	if wantTree {
		tree := repb.Tree{Root: root, Children: descendants}
		treeBytes, err := proto.Marshal(&tree)
		if err != nil {
			return nil, err
		}
		d, err := sb.cas.Put(treeBytes)
		if err != nil {
			return nil, err
		}
		od.TreeDigest = d.ToProto()
	}

	return od, nil
}
