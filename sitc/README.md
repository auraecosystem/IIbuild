# sitc

sitc is a FUSE-based virtual workspace for Chromium builds. It implements
the server side of Siso's Cartfs protocol
(`siso/toolsupport/cartfsutil/proto/server/cartfs.proto`): stock siso already
ships the client and talks to it via `siso ninja --cartfs_endpoint=...`.

The name is short for "src in the cloud": sitc serves a lazily fetched
Chromium src checkout from a remote CAS, in the spirit of Google's CitC
(Clients in the Cloud) workspaces.

The idea is "checkout and build without bytes": file contents live in RBE
CAS and are only downloaded when something actually reads them. Build
outputs are registered with the filesystem by digest instead of being
written back to disk.

sitc builds Chromium (`chrome` and `all`) against both a local Kajiya
backend and production RBE. The filesystem, the blob cache and the Cartfs
server are covered by tests and are ready to use. What is still missing is
listed under "Known limitations" below; the two that matter most for daily
work are that memory grows with the number of files a build touches, and
that the gRPC socket relies on file permissions for access control.

## Layout

- `vfs/` - the FUSE filesystem: a three-layer union of a writable upper
  directory, an optional read-only local checkout (lower) and a virtual
  tree served from RBE CAS. `vfs/vfstest` mounts it for tests.
- `cas/` - the local content-addressed store: a sharded on-disk blob
  cache filled on demand from RBE CAS, with request batching, a
  background tree prefetcher and optional startup garbage collection.
- `server/` - the Cartfs gRPC service on top of a mounted VFS.
- `metrics/` - per-operation counters and latency histograms.
- `internal/fusemount` - mount helpers, including recovery of wedged
  FUSE mounts left behind by a crashed daemon.
- `internal/logf` - leveled logging shim over slog.
- `cmd/sitc-vfs` - the daemon: mounts the filesystem and serves the gRPC
  API on a UNIX socket inside the mount.
- `cmd/sitc` - lifecycle CLI: `clone`, `delete`, `push`.
- `cmd/sitc-bench` - the end-to-end benchmark harness (see
  "Benchmarking" below).
- `cmd/sitc-tap` - a standalone seccomp-based file access tracer. Not
  wired into sitc-vfs; kept as a building block for tap sessions.

## Usage

Mirror an existing local checkout (outputs go to a private upper
directory, sources are read through from the checkout):

```
sitc clone -project rbe-chromium-untrusted \
    --local_dir=$HOME/chromium/src $HOME/sitc-ws/src
```

Or snapshot a checkout into RBE CAS once, then mount it anywhere from the
digest alone:

```
cd $HOME/chromium/src
sitc push -project rbe-chromium-untrusted
# prints {"tree": "<hash>/<size>", "dir": "src"}

sitc clone -project rbe-chromium-untrusted \
    --root_digest=<hash>/<size> $HOME/sitc-ws/src
```

Any REAPI backend works. Against a local Kajiya, replace the `-project`
flag with the explicit connection flags on both push and clone:

```
sitc clone -reapi_address=localhost:50051 -reapi_insecure \
    -reapi_instance=default_instance --root_digest=... $HOME/sitc-ws/src
```

Build inside the workspace with stock siso. The endpoint file inside the
mount contains the gRPC address:

```
cd $HOME/sitc-ws/src
gn gen out/sitc
siso ninja -C out/sitc -project rbe-chromium-untrusted \
    --cartfs_endpoint="$(cat .sitc_endpoint)" base
```

The REAPI flags used for clone must match the build, so that the daemon
can fetch blobs that siso references by digest. A mismatch shows up as
PermissionDenied fetches, which surface as EACCES on ordinary files.

Tear down:

```
sitc delete $HOME/sitc-ws/src
```

Delete is defensive: it refuses paths without recorded workspace
metadata, refuses to unmount anything that is not an sitc-vfs mount,
and only kills a daemon whose recorded identity (PID, start time and
boot ID) still matches, via a pidfd. When in doubt it leaves the mount
alone and tells you to use `fusermount3 -u` yourself.

### Useful flags on clone (forwarded to the daemon)

- `-prefetch_tree` (default true): walk the remote tree in the
  background at mount time and pull every blob through the batcher, so
  compiler reads hit a warm cache instead of paying one round trip each.
  Against a high-latency backend this is not an optimization but a
  requirement; without it, demand discovery happens one read() at a
  time.
- `-prefetch_max_file_size` (default 0 = no limit): skip prefetching
  blobs larger than this many bytes. Large blobs stream via ByteStream
  outside the batcher, so a corpus with many of them can otherwise fan
  out thousands of concurrent streams.
- `-cas_max_bytes` (default 0 = no GC): shrink the shared blob cache
  below this size at daemon startup, deleting least recently used blobs
  first. Without it the cache grows toward the full corpus size.
- `-log_level` (default info): daemon log level. `debug` logs every
  FUSE operation.
- `-pprof_addr` (default off): serve the daemon's pprof on this address,
  e.g. `localhost:6161`. Needed to get goroutine dumps from a wedged
  daemon.

The daemon writes its log to `~/.siso/workspace/<workspace-id>/sitc-vfs.log`.
`.sitc_metrics.json` in the mount root serves a metrics snapshot on
every read.

## How it works

Reads resolve top-down through three layers:

1. Upper: a plain directory holding everything written through the mount.
   Deletes of lower or remote files leave a `.sitc_tombstone` marker
   here. A directory that was deleted and then recreated gets an
   `.sitc_opaque` marker: it starts empty, its old lower and remote
   children stay hidden.
2. Lower: the optional local checkout, read-only. Writing to a lower file
   copies it up first (an open with O_TRUNC skips the copy, and
   truncate(2) materializes the file before shrinking it).
3. Remote: a lazy tree of REAPI Directory protos starting at the root
   digest. File contents are fetched from CAS into a local sharded cache
   (`~/.cache/siso/cas`, shared across workspaces) on first open.

A directory that exists in more than one layer is a single merged
directory; it keeps the remote tree digest so remote children below it
stay visible next to local ones.

CAS reads go through a two-class conveyor batcher. Blocking FUSE reads
are urgent: they dispatch immediately when the batcher is idle and
otherwise assemble briefly into small batches. Prefetch traffic is lazy:
it waits for full batches and piggybacks on urgent dispatches with spare
capacity. An urgent arrival promotes a queued lazy fetch for the same
digest. Blobs above the batch threshold stream via ByteStream instead.

During a build, siso registers each output with the RegisterFiles RPC
(path, digest, size). The daemon injects a virtual node for it and
invalidates the kernel dentry, so the file appears without a disk write.
Re-registering a path with a new digest (an incremental rebuild) updates
the node in place and drops the kernel's cached pages. Registrations are
validated: paths must stay inside the workspace and hashes must be full
SHA-256 hex, because both are used to build filesystem paths. If the
output exists in the upper directory, sitc copies and verifies it,
publishes the CAS blob, and then removes the unchanged upper copy.
Publishing first keeps the content readable during the handoff.
Mismatching bytes are discarded instead of poisoning the shared cache.
Files registered with IMMEDIATE urgency are prefetched by a worker pool
sized to keep the batcher full. Siso only registers by digest when its
backend can serve the bytes (a reapi client and no local cache layer);
otherwise it flushes output bytes into the workspace like a normal build,
so local-only builds work.

### Siso-sitc output handoff contract

`RegisterFiles` transfers one completed content generation of each path
from siso to sitc. For every registered path, siso must guarantee all of
the following:

1. The producer has finished. No process or thread can still write through
   an open file descriptor for that generation.
2. No process can write, truncate, unlink, rename over or recreate the path
   while the RPC is in progress.
3. Registrations and content mutations for one path are serialized. A new
   generation may start only after the previous `RegisterFiles` call has
   returned. Its producer must finish before siso registers that generation.
4. Siso does not mark the producing step complete or start a dependent action
   until the RPC has returned.

A registration without a per-file error is a synchronous handoff. If a
matching upper file exists, sitc has published its bytes to the local CAS
before returning and may remove that upper file. Sitc opens the source once,
copies from that descriptor and removes the pathname only if it still refers
to the copied inode and has unchanged metadata. This check is a defense
against a contract violation, not synchronization: Linux has no atomic
"unlink this path only if it still names this inode" operation.
Already-open read-only descriptors remain valid across the unlink. Consumers
that need a new handle, including `mmap` users, start after the handoff and
therefore open the page-cached CAS copy.

Current siso reaches `RegisterFiles` through `HashFS.Update` or
`HashFS.Flush`, both synchronously. Normal non-console local execution waits
for the child and its inherited output pipes, then drains the action's process
group before recording outputs. Racing execution also waits for the canceled
local loser before registering a remote winner. The build graph serializes
producers of the same output. An action that daemonizes, escapes its process
group, leaves a background output writer or writes another action's output
violates this contract, as does an external process that mutates build outputs
behind siso's back.

siso auto-enables `google.digest.sha256` xattr digests when a Cartfs
endpoint is configured; the VFS serves that xattr so siso can skip
hashing file contents.

Locking, in short: `VFS.treeMu` is a RWMutex over the tree structure.
Structural changes (create, mkdir, rename, unlink, instantiating remote
children) take it exclusively. RegisterFiles injection into directories
that already exist takes it shared plus a per-directory `childMu`, so
registrations into different directories run concurrently. It is never
held across NotifyEntry or accesses to the mount itself. Node attributes
have their own locks, taken after treeMu when both are needed.

## Benchmarking

`cmd/sitc-bench` drives end-to-end scenarios against a pinned corpus (a
Chromium checkout pushed to CAS once, identified by its root digest). It
needs a config file, `~/sitc-bench/config.json` by default. Every field is
documented on the `Config` struct in `cmd/sitc-bench/config.go`; a minimal
one against a local Kajiya looks like this:

```json
{
  "reapi_address": "localhost:50051",
  "reapi_instance": "default_instance",
  "reapi_insecure": true,
  "root_digest": "<hash>/<size>",
  "chromium_dir": "/home/user/chromium/src",
  "args_gn": "use_remoteexec=true\n",
  "bin_dir": "/home/user/go/bin",
  "siso_bin": "/home/user/go/bin/siso",
  "work_dir": "/home/user/sitc-bench",
  "repo_dir": "/home/user/src/build",
  "blob_cache_dir": "/home/user/.cache/sitc/blobs",
  "remote_jobs": 384
}
```

Run `sitc-bench setup` to validate the configuration before the first use.

```
sitc-bench run -scenario s1 -count 3
sitc-bench report <resultsDirA> <resultsDirB>
```

Scenarios:

- `s1` cold build: wipe the blob cache, drop kernel caches, clone, gn
  gen, full remote build of the target. Measures fetch plus build.
- `s2` warm build: same without the cache wipe.
- `s3` null build: warm build, then a second no-op build. Measures the
  pure stat/xattr path through the mount.
- `s4` local-exec: local compile of a small target (`s4_target`, default
  `base`) with no reapi flags in siso, only the cartfs endpoint.
  Measures the pure FUSE data path: compilers read sources through the
  mount and outputs flush as real bytes into the upper layer.

Each run gets a results directory with a summary (phase wall/user/sys
times, max RSS), the full siso and daemon artifacts, and the metrics
snapshots. A watchdog aborts a build that stops making progress and
captures the daemon's goroutine dump first. Failed runs additionally
preserve the daemon log and the upper layer's python bytecode files,
the evidence for a known intermittent bug (see below).

Protocol: 3 runs per scenario per configuration, report median and
spread. A performance commit carries the before/after scenario table or
benchstat output in its commit message.

## Protocol coverage

Implemented Cartfs RPCs: `RegisterFiles`, `GetState`. Not implemented:
`CopyDirectory`, `AuditLog`, `LocalCASStatus`, `GetDigest`,
`StartTapSession`, `FinishTapSession`, `ExcludeProcessGroupFromTaps`,
`CreateWorkspace`.

## Known limitations

- Renaming a directory that only exists in the lower or remote layer
  returns ENOTSUP (files work; they are materialized in the upper layer
  first). Hardlinks return EPERM (callers fall back to copies).
  renameat2 supports RENAME_NOREPLACE; RENAME_EXCHANGE and
  RENAME_WHITEOUT return EINVAL.
- An intermittent bug can serve a torn read of a file that is being
  concurrently rewritten via the create-temp-then-rename pattern (seen
  as truncated python `.pyc` files during warm builds). Under
  investigation; the benchmark harness preserves the evidence when it
  hits.
- The blob cache has no automatic size bound unless `-cas_max_bytes` is
  set.
- Every instantiated node stays in daemon memory until unmount; very
  large trees cost RAM accordingly. Making the node layer lazy is the
  planned fix.
- The gRPC socket has no authentication beyond file permissions.
- The mount path length is limited by the 108-character UNIX socket
  path limit.
- Linux only.

## Verification

`go test ./...` covers the packages; the FUSE tests need `/dev/fuse` and
skip without it. For a real end-to-end test, clone a Chromium checkout
and build `base` as shown above, or run the benchmark scenarios.
