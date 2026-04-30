# TODO

REAPI features Kajiya does not yet implement. Grouped by priority. File
references are accurate as of the commit that added this file.

## Correctness gaps (fix first)

- [x] **Enforce `Action.timeout`.** Done. `executeCommand` runs the
  process under `exec.CommandContext` with the effective timeout
  (`Action.timeout`, falling back to the executor's default — currently
  the `--default_action_timeout` flag, 15m). On timeout the executor
  returns `*model.TimeoutError` with the partial stdout/stderr, and
  `execution.Service` surfaces it as a Done operation whose
  `ExecuteResponse.Status` is `DEADLINE_EXCEEDED`.
- [x] **Verify output blobs are in CAS in `UpdateActionResult`.** Done.
  `UpdateActionResult` now reuses `ActionCache.referencedBlobs` to refuse
  any cache entry whose `OutputFile` digests, `stdout_digest`,
  `stderr_digest`, or `OutputDirectory.{tree_digest,root_directory_digest}`
  aren't already in the CAS. Both directory shapes are validated
  transitively: `RootDirectoryDigest` via `FlattenDirectory` plus every
  nested file digest, `TreeDigest` by fetching the Tree blob and
  verifying every File digest inlined in `tree.Root` and `tree.Children`.
  Structural validity of the Tree (every `DirectoryNode` reference
  pointing at a Directory present in `tree.Children`) remains the
  producer's responsibility; that's a proto-shape check, not a
  CAS-presence one.
- [x] **Paginate `GetTree`.** Done. `GetTree` now streams the flattened
  directory list back in chunks, each capped at ~3 MiB of serialized
  `Directory` payload (well below the 4 MiB gRPC default). The
  `page_token` is an integer offset into the flattened list, so a
  client can resume an interrupted stream by re-issuing the RPC with
  the last `next_page_token` it observed; `page_size` is honoured as a
  per-response upper bound. Tree flattening still happens up-front,
  which is fine for trees that fit in memory but a separate concern
  from message-size limits.
- [x] **Populate `ExecutedActionMetadata` timing fields.** Done. The
  local executor now records `worker` (hostname, falling back to
  `kajiya`), `worker_start_timestamp`, `input_fetch_{start,completed}`,
  `execution_{start,completed}`, `output_upload_{start,completed}`,
  and `worker_completed_timestamp` on the result. The surrounding
  `execution.Service` threads `queued_timestamp` through
  `model.ExecuteOptions` from the moment it transitions the operation
  to QUEUED. Timeout-error partial results carry the same metadata
  including the upload phase boundaries from the stdout/stderr promote.
- [x] **Honour inline output hints.** Done. `ExecuteRequest.inline_stdout`,
  `inline_stderr`, and `inline_output_files` are threaded through
  `model.ExecuteOptions` and honoured by the local executor. Stdout/stderr
  stay populated on the result when requested; `OutputFile.contents` is
  filled in for paths the client asked for inline. A 1 MiB per-item cap
  keeps the response well under the gRPC default; oversized content
  silently falls back to digest-only so the client can still fetch by
  reference.
- [x] **Support resumable `ByteStream.Write`.** Done. The Service now
  keeps an in-memory index (`map[uuid.UUID]*partialUpload`) of
  paused uploads, backed by the per-upload staging file under
  `{cas.tmpDir}/{uploadID}` that the existing UploadWriter already
  produces. When a stream ends without `finish_write`, the staging
  file stays on disk and the index entry remembers the
  on-wire `committed_size`; the next `Write(write_offset > 0)` or
  `QueryWriteStatus` looks it up. A 5-minute sweeper evicts entries
  older than 1h. Both compressors are supported: ZSTD uploads now
  store raw on-wire bytes during streaming and decompress
  on-finish into a sibling temp file, paying one extra disk pass at
  finish for the ability to resume mid-compressed-stream. Cross-
  restart durability is intentionally not provided — `tmpDir` is
  wiped at startup as before, and `QueryWriteStatus` against a lost
  uploadID reports `committed_size = 0` so the client falls back to
  a full re-upload.

## Capabilities advertisement fixes

`capabilities/service.go`:

- [x] Advertise `supported_node_properties` — done. We list the
  well-known names (`mtime`, `UnixMode`) the executor honours on inputs
  and validates on outputs.
- [x] Set the plural `ExecutionCapabilities.digest_functions` — done
  (the original TODO entry was already stale; the field is set
  alongside the deprecated singular `digest_function`).
- [ ] ~~Advertise `max_cas_blob_size_bytes`~~ — N/A. The CAS imposes no
  per-blob limit (streaming uploads via ByteStream accept any size), so
  the proto's "0 = no limit" default is already the correct
  advertisement. Setting it explicitly would not change behaviour.
- [ ] Widen priority ranges beyond `[0,0]` once priority-aware scheduling
  exists.

## Smaller / niche gaps

- [x] `InputRootAbsolutePath`. Done. REAPI v2 has no `Command` field for
  this; following RBE convention, the path is read from the
  `InputRootAbsolutePath` Platform property. `LoadAction` validates that
  the value is an absolute, clean path with exactly one entry; the new
  `Action.EffectiveInputRootAbsolutePath()` helper falls back to `/mnt`
  when unset. `sandbox.Prepare` (Files bindmount, OverlayFS overlay
  mount, NestedOverlayFS per-dir overlay mounts) and
  `executor.buildNsjailArgs` (cwd / HOME) all now use the effective path
  so a client that bakes absolute paths into its tools can pin where
  inputs land. Default-platform actions still mount at `/mnt` exactly as
  before.
- [ ] `CaptureWholeTree` (empty output path `""`) is rejected at action
  load time, `execution/model/action.go:225-227`.
- [x] Read `Command.output_directory_format`. Done. The model parses
  the format on the way in and the sandbox emits exactly the digest
  fields the client asked for: `TREE_ONLY` (the proto default) sets
  only `tree_digest`, `DIRECTORY_ONLY` sets only
  `root_directory_digest`, and `TREE_AND_DIRECTORY` sets both. Per-
  Directory blob uploads only happen when the client actually wants
  the root-directory digest, saving a round-trip's worth of CAS puts
  on the default path.
- [x] Set `OutputDirectory.is_topologically_sorted`. Done.
  `buildMerkleTree` now returns the root and a separate slice of
  descendants ordered post-order DFS (any Directory referenced by another
  Directory appears before its referrer). `uploadOutputDirectory` writes
  that slice straight into `Tree.children` and sets
  `IsTopologicallySorted = true`, letting streaming clients process each
  Directory as soon as it arrives without first loading the whole tree.
- [x] Record `RequestMetadata` fields in logs. Done. `Execute` now
  retains the parsed `RequestMetadata`, `runExecution` derives a
  per-request `slog.Logger` via `slog.Default().With(...)`, and a new
  `metadataAttrs` helper turns the non-empty fields
  (`tool_invocation_id`, `action_mnemonic`, `target_id`,
  `configuration_id`, `correlated_invocations_id`, plus
  `tool_name`/`tool_version` from `ToolDetails`) into slog kv pairs. All
  log lines emitted by the execution worker — queued, executing,
  completed, error, timeout, action-cache put failures — carry the
  metadata so operators can correlate Kajiya logs to a specific Bazel
  invocation/target. Metrics still rely on the existing log scrapers;
  attaching the same fields to a structured metric pipeline is left for
  whoever introduces one.

## Larger / out-of-scope unless a client needs them

- [ ] `SplitBlob` / `SpliceBlob` RPCs and CDC parameter advertisement
  (`fast_cdc_2020_params`, `rep_max_cdc_params`).
- [ ] `LogStreamService` (live stdout/stderr streaming during execution).
- [ ] Remote Asset API (`build/bazel/remote/asset/v1`).
- [ ] Additional digest functions: SHA-1, MD5, SHA-384, SHA-512, BLAKE3,
  SHA256TREE, MURMUR3, VSO, GITSHA1.
- [ ] Additional compressors: DEFLATE, BROTLI.
