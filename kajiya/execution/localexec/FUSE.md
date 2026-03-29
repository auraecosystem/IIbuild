# FUSE Sandbox Performance Analysis

Date: 2026-03-29

## Summary

The FUSE sandbox strategy (`--sandbox=fuse`) is slower than OverlayFS
(`--sandbox=overlayfs`) for end-to-end builds due to kernel-userspace
round-trip overhead and lock contention under parallel load. This document
captures profiling results, identifies root causes, and documents the
optimizations applied.

## Observed slowdown (Chromium "base" + "base_unittests")

| Strategy | Wall time | Steps/sec |
|----------|-----------|-----------|
| overlay  | 1m40.71s  | 57.00/s   |
| fuse     | 2m13.08s  | 43.14/s   |

FUSE is ~1.32x slower end-to-end (5741 build steps).

## Benchmark

The benchmark lives in `execution/bench_test.go`. It exercises the full
gRPC Execute path via bufconn: `ExecuteRequest` -> service -> `LoadAction`
-> executor -> nsjail -> response stream. Each action:

- Has a tunable number of input files (100 / 1000 / 5000) spread across
  directories nested 3 levels deep, with 20 files per leaf directory.
- Reads **every input file** via `find src -type f -exec cat {} + > /dev/null`,
  forcing all reads through the FUSE layer (or the materialized hardlinks
  for overlay).
- Creates 4 output files of 100 KB each (dd from /dev/zero), exercising
  the output hash + CAS upload path.
- Runs in parallel (GOMAXPROCS goroutines) to simulate a real build.

### Reproducing

```sh
# Quick comparison (50 iterations, ~3s):
go test -bench=BenchmarkExecuteE2E -benchtime=50x ./execution/

# CPU profile for FUSE:
go test -bench='BenchmarkExecuteE2E/fuse/files=5000' \
    -benchtime=200x -cpuprofile=cpu_fuse.prof ./execution/
go tool pprof -top cpu_fuse.prof

# CPU profile for overlay:
go test -bench='BenchmarkExecuteE2E/overlay/files=5000' \
    -benchtime=200x -cpuprofile=cpu_overlay.prof ./execution/
go tool pprof -top cpu_overlay.prof

# Mutex contention profile:
go test -bench='BenchmarkExecuteE2E/fuse/files=5000' \
    -benchtime=200x -mutexprofile=mutex.prof ./execution/
go tool pprof -top mutex.prof

# FUSE passthrough benchmark (requires CAP_SYS_ADMIN):
./execution/bench_passthrough.sh -test.benchtime=200x
```

### Benchmark results (AMD Ryzen 9 9950X3D, 32 threads)

Without input file reads (no FUSE read traffic):

| Files | Overlay ns/op | FUSE ns/op | Ratio |
|-------|---------------|------------|-------|
| 100   | 935K          | 485K       | 0.52x |
| 1000  | 1,468K        | 864K       | 0.59x |
| 5000  | 6,033K        | 3,900K     | 0.65x |

FUSE is faster here because it skips file materialization (no hardlinks).

With input file reads (every input file read through FUSE/overlay):

| Files | Overlay ns/op | FUSE ns/op | Ratio  |
|-------|---------------|------------|--------|
| 100   | 1,198K        | 1,108K     | 0.92x  |
| 1000  | 1,737K        | 5,797K     | 3.34x  |
| 5000  | 7,590K        | 28,934K    | 3.81x  |

The slowdown grows with file count, confirming that per-file FUSE overhead
dominates at scale.

After optimizations (shared inodes, fd pooling, tuned mount options):

| Files | Overlay ns/op | FUSE ns/op | Ratio |
|-------|---------------|------------|-------|
| 100   | 611K          | 729K       | 1.19x |
| 1000  | 1,713K        | 4,232K     | 2.47x |
| 5000  | 7,934K        | 19,860K    | 2.50x |

The FUSE/overlay ratio improved from 3.81x to 2.50x at 5000 files.

## CPU profile analysis (FUSE, files=5000, 200 iterations)

Total CPU samples: 80.71s across 32 threads (6.77s wall time).

### Where time is spent

| Component | CPU time | % | Description |
|-----------|----------|---|-------------|
| `Server.readRequest` | 32.2s | 40% | Read each FUSE operation from /dev/fuse |
| `Server.write` | 28.2s | 35% | Write responses back to /dev/fuse |
| `Server.trySplice` | 10.0s | 12% | Splice CAS file data for read operations |
| `Mutex.lockSlow` | 5.7s | 7% | Lock spinning inside go-fuse and CASRoot |
| `RegisterSandbox` | 1.5s | 2% | Building the virtual inode tree |
| `treeToTrie` | 1.5s | 2% | Deserializing Directory protos from CAS |

75% of FUSE CPU time is spent on the /dev/fuse read/write syscalls -- the
cost of every kernel-to-userspace round-trip for each file operation (open,
read, readdir, flush, release).

### FUSE operations breakdown (from mutex profile)

Each file access generates multiple FUSE operations. For 5000 input files
read by `cat`, the kernel sends roughly:

- ReadDirPlus for each directory (populates dentry cache)
- Open + Read + Flush + Release for each file

With 32 parallel actions each reading 5000 files, that is ~640K+ FUSE
round-trips per benchmark iteration.

## Mutex contention analysis (FUSE, files=5000, 200 iterations)

Total mutex delay: 85s.

| Lock holder | Delay | % | Root cause |
|-------------|-------|---|------------|
| `CASRoot.RegisterSandbox` | 41.8s | 49% | Global `CASRoot.mu` held for entire trie walk |
| `rawBridge.inode` | 16.7s | 20% | go-fuse internal inode tree lock |
| `rawBridge.Open` | 10.2s | 12% | go-fuse per-file open lock |
| `rawBridge.Release` | 9.9s | 12% | go-fuse per-file release lock |
| `rawBridge.ReadDirPlus` | 7.3s | 9% | go-fuse directory listing lock |
| `rawBridge.Flush` | 5.7s | 7% | go-fuse flush lock |

`RegisterSandbox` is the single largest source of contention. It holds
`CASRoot.mu` while walking the entire input trie and creating persistent
inodes (thousands of `NewPersistentInode` + `AddChild` calls). All other
goroutines trying to register or unregister sandboxes are blocked.

The go-fuse internal locks (`rawBridge.inode`, etc.) are inherent to the
library's thread-safety model and contended because 32 goroutines drive
32 nsjail processes all doing file I/O through the single FUSE mount
simultaneously.

## Overlay profile for comparison (files=5000, 200 iterations)

Total CPU samples: 31.15s across 32 threads (1.57s wall time).

| Component | CPU time | % | Description |
|-----------|----------|---|-------------|
| `LinkTo` / `linkat` | 14.5s | 47% | Creating hardlinks from CAS to sandbox |
| `deleteSandbox` / `Unlinkat` | 13.6s | 44% | Removing sandbox after action |
| `treeToTrie` | 1.8s | 6% | Deserializing Directory protos from CAS |
| `filepath.Join` / `filepath.Clean` | 1.2s | 4% | Path construction |

Overlay spends all time in fast kernel syscalls (link/unlink) with **zero
lock contention** between goroutines -- each sandbox operates on independent
directories.

## Applied optimizations

### 1. Reduced RegisterSandbox lock scope (done)

Previously `CASRoot.mu` was held for the entire trie walk. Now the inode
subtree is built lock-free (each sandbox gets its own subtree), and the
lock is held only for the final `AddChild` + map update.

Impact: eliminates the 49% mutex contention in RegisterSandbox.

### 2. Shared file and directory inodes across sandboxes (done)

`CASRoot.fileInodes` (`sync.Map`) caches persistent inodes for CAS files
keyed by CAS path. `CASRoot.dirInodes` caches directory subtrees keyed by
REAPI directory digest. When multiple sandboxes share the same input files
(common in builds), they reuse the same inodes. This means:

- The kernel's page cache is shared (same inode = same cached pages).
- The dentry cache is shared (same directory inode = same readdir results).
- The FUSE passthrough backing ID is shared (same fd = same backing file).
- `RegisterSandbox` skips the entire subtree for cached directories.

The `fileInodes` cache uses `LoadOrStore` (not Load+Store) to avoid a
TOCTOU race where two goroutines could create duplicate inodes for the
same CAS path.

**Important:** go-fuse's `AddChild` API supports multiple parents for
both regular files (`S_IFREG`) and directories (`S_IFDIR`). The `AddChild`
path calls `children.set` -> `parents.add`, which accumulates parents.
This is different from the bridge's `setEntry` (kernel-initiated lookups)
which clears directory parents. The `dirInodes` caching is therefore
structurally sound.

### 3. fd pooling (done)

`fdPool` caches open file descriptors for CAS files. Since CAS files are
immutable, a single master fd is opened once and `dup()`'d for each
`Open` call, avoiding repeated path lookups. The pool uses `LoadOrStore`
to prevent fd leaks when concurrent goroutines race to open the same file.

### 4. Tuned mount options (done)

- `AttrTimeout` / `EntryTimeout` / `NegativeTimeout`: increased from 1s
  to 1 hour. CAS content is immutable, so cached entries never go stale.
- `DirectMount`: uses `syscall.Mount` instead of the `fusermount` helper,
  avoiding subprocess overhead.
- `EnableSymlinkCaching`: caches `Readlink` results indefinitely.
- `DisableXAttrs`: returns `ENOSYS` once so the kernel skips all future
  xattr queries (avoids overlayfs checking `user.overlay.opaque`).
- `MaxWrite` / `MaxReadAhead`: increased to 1 MiB to reduce round-trips
  for large file reads.
- `MaxBackground`: increased to 512 to allow more concurrent async I/O.
- `FOPEN_KEEP_CACHE`: keeps page cache between opens (CAS files are
  immutable).

### 5. FUSE passthrough for file reads (done)

`casFileHandle.PassthroughFd()` returns the CAS file descriptor so the
kernel can read directly from the backing file, bypassing FUSE userspace
entirely. Requires Linux 6.9+ with `FUSE_PASSTHROUGH` support and
`CAP_SYS_ADMIN`. On older kernels the kernel ignores this and falls back
to the `Read` method with splice-based zero-copy reads.

Use `bench_passthrough.sh` to benchmark with passthrough enabled (it
grants `CAP_SYS_ADMIN` via `setcap`).

### 6. Output directories moved to upper layer (done)

Output parent directories (created by `createOutputInodes`) were
previously added to shared cached directory inodes in the FUSE layer,
causing per-action output directories to leak across sandboxes. Output
directory creation was moved to the overlayfs upper layer in
`Sandbox.Prepare()`, using the existing `CreateOutputDirectories`
function. The FUSE layer now serves only immutable CAS content.

### 7. casSymlink.Getattr Owner fix (done)

`casSymlink.Getattr` was missing `Owner = fuseOwner`, unlike `casFile`
and `casDir`. Inside nsjail's user namespace (which maps only the process
UID/GID), symlinks reporting UID/GID 0 could cause overlayfs copy-up to
fail with `EOVERFLOW`.

## Input access tracing (--trace_inputs)

When `--trace_inputs` is enabled (FuseFS only), each action's file opens
through the FUSE layer are recorded and reported back as auxiliary
metadata in the `ActionResult`.

### How it works

Each `casFile` inode carries an optional `*AccessRecorder` and its
input-root-relative path. When `Open()` is called, it records the path:

```go
func (f *casFile) Open(ctx context.Context, flags uint32) (...) {
    if f.recorder != nil {
        f.recorder.Record(f.inputPath)
    }
    // ... fd acquisition unchanged
}
```

When tracing is enabled, `RegisterSandbox` creates per-sandbox file
inodes (skipping `fileInodes` and `dirInodes` caches) so each inode has
an unambiguous recorder and path. The `fdPool` is still shared.

After execution, the sorted list of observed input paths is attached to
`ActionResult.ExecutionMetadata.AuxiliaryMetadata` as a
`google.protobuf.Struct`:

```json
{
  "observed_inputs": ["include/header.h", "src/main.cc"]
}
```

This survives action cache lookups, enabling dependency pruning by
clients like Bazel.

### Performance impact

Tracing is off by default. When disabled, the only hot-path change is a
nil check (`if f.recorder != nil`) which the branch predictor eliminates.

When enabled, the cost is creating per-sandbox file inodes instead of
sharing them:

| Files | Tracing off | Tracing on | Delta |
|-------|-------------|------------|-------|
| 100   | 729µs       | 941µs      | +29%  |
| 1000  | 4,232µs     | 6,058µs    | +43%  |
| 5000  | 19,860µs    | 30,621µs   | +54%  |

The overhead comes from more `NewPersistentInode` + `AddChild` calls
(~53% more allocs). The `fdPool` is still shared, and on Linux 6.9+ with
FUSE passthrough, the kernel page cache is shared through the backing
file's inode (not the FUSE inode).

## Remaining optimization opportunities

### 1. Investigate go-fuse internal lock granularity

The `rawBridge.inode` lock accounts for 20% of mutex delay. This is
internal to go-fuse and may require upstream changes or a different FUSE
library to improve.
