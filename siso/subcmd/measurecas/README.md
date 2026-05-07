# Siso CAS Performance Measurement Tool (`measurecas`)

## Purpose
This tool is designed to reproduce and analyze download performance bottlenecks from RBE-CAS.
During Siso development, we observed extremely slow download speeds (40s - 60s) for large files (70MB - 130MB) when extracting a large directory (like `unit_tests` containing thousands of files).
This tool simulates high-concurrency download workloads to determine whether the bottleneck lies in Siso's internal logic (such as directory traversal or semaphore contention) or in the RBE-CAS infrastructure itself (network bandwidth/throttling).

## How to Run (Reproduction Steps)

1. Build Siso containing this subcommand:
   ```bash
   go build
   ```

2. Run parallel download of 100 different large files (>= 2MB, using the embedded digest list of `unit_tests` files):
   ```bash
   ./siso measurecas -project rbe-chromium-untrusted -count 100
   ```

3. Run single download of one large file (~127MB) for comparison:
   ```bash
   ./siso measurecas -project rbe-chromium-untrusted -count 1 0faf8475beea1eb30af5c5b648bb67cc7030c043a730caec289fb638c90ec537/127387200
   ```

## What We Found (Investigation Results)

Through multiple stages of profiling and measurement, we identified the following characteristics:

### 1. Directory Traversal Bottleneck (Resolved)
Initially, `siso fetch -type dir-extract` shared a single semaphore (`runtimex.NumCPU()`) for both directory tree traversal and file downloads. In a directory with deep hierarchies, the traversal blocked file downloads, causing straight serial-like behavior.
* **Fix**: We separated the semaphores (effectively removing constraints on directory traversal) and increased default download concurrency to `NumCPU * 10`.
* **Result**: In medium-sized directories (like `obj/chrome`), this doubled the download throughput. However, in extremely large directories, downloads still suffered from severe slowness.

### 2. CAS Bandwidth/Throttling Bottleneck
We isolated the download logic into this `measurecas` tool to measure raw CAS download performance under different concurrency levels.

* **Single Large File Download (1 Concurrency)**:
  Downloading a 127MB file takes only **~4.5 seconds** (throughput: **~28.2 MB/s**). It is fast and stable.
  
* **Low Concurrency (20 Parallel)**:
  Downloading 20 different files takes **0.9s - 3.0s** per file. Very stable.

* **High Concurrency (100 Parallel)**:
  Downloading 100 different large files causes extreme delays.
  * Small files still download quickly.
  * Large files (> 70MB) take **40 to 60+ seconds** (throughput drops to **~1.8 MB/s**).
  * Increasing the gRPC connection pool (`-reapi_grpc_conn_pool 100`) did not help (throughput even slightly degraded).

### Conclusion
The extreme download slowness (40s - 60s per file) is **not caused by Siso's internal logic or client-side semaphore bottlenecks**.
Instead, it is a **server-side or network-side bottleneck**. When hundreds of large files are requested concurrently, the CAS server's egress bandwidth, server-side load, or egress throttling limits the transfer speed per stream to ~1.8 MB/s.
Consequently, increasing Siso's concurrency limit beyond a certain point (e.g. 100) does not yield further speed improvements due to infrastructure-level saturation.
