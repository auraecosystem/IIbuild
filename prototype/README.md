# Siso Workspace Prototype

This directory contains the prototype implementation of the Siso Workspace, which provides a virtual FUSE-based workspace for Chromium builds.

## Components
- **`siso-workspace`**: CLI tool to manage workspace lifecycle (clone, push, status, etc.).
- **`siso-fs`**: The virtual FUSE filesystem daemon. It mounts the workspace and serves files from RBE CAS on demand.

## Architecture & Optimizations

### On-Demand Fetching (V3 FUSE)
`siso-fs` mounts a virtual tree. File contents are fetched from RBE CAS on-demand when the compiler attempts to read them.

### Local Output Preservation
When local compiler outputs are created, `siso-fs` detects them and moves them to the local CAS cache, preventing redundant copy operations.

### Fast File Registration (`RegisterFiles`)
Siso registers output files with `siso-fs` immediately after step completion.
To ensure high performance under load, `siso-fs` implements:
- **Directory-Based Batching**: File registrations are grouped by their parent directory. `siso-fs` locks the VFS tree and resolves parent nodes once per directory group, minimizing lock contention and redundant path traversals.
- **Dentry Invalidation**: Uses FUSE `NotifyEntry` to invalidate kernel negative dentries for newly registered remote outputs, avoiding slow physical disk writes in `upperDir`.

### Prefetch Engine
For critical files (e.g. inputs needed for next steps), Siso requests `IMMEDIATE` prefetch.
- **Worker Pool**: `siso-fs` uses a fixed-size worker pool (defaulting to `GOMAXPROCS`) to process prefetch requests concurrently.
- **Centralized Queue**: Requests are queued via a Go channel to prevent I/O and CPU saturation (prefetch storms).
- **Fast Cache Check**: Workers perform a quick local check (`os.Stat` on `casRoot`) to bypass RBE calls for already cached files.
