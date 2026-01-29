# Specification for Daemonizing Siso

## Goals

-   Run Siso as a long-running background process (daemon) to improve build start-up times.
-   Establish clear Client-Server communication using IPC.
-   Develop a daemonization strategy that can potentially be applied to other tools like `gong` to cache expensive operations (e.g., parsing BUILD.gn files).

## Requirements

1.  **Client-Side Logic:**
    -   Determine the Siso output directory (d).
    -   Acquire a file lock on `d/.siso_client_lock`.
    -   Attempt to connect to the IPC server at `d/.siso_server`.
    -   If the server doesn't exist:
        -   Fork the process.
        -   The child process becomes the server, starting an IPC server at `d/.siso_server`.
        -   The parent process (client) connects to the newly started server.
    -   Send a `RunRequest` to the server and await a response.
    -   Send a `WatchdogRequest` every 100ms. If no response within 500ms, assume the server is dead.
    -   Forward OS signals (e.g., SIGINT, SIGTERM) to the server via IPC.
    -   Use two goroutines to copy from the server's stdout and stderr pipes to the client's stdout and stderr.

2.  **Server-Side Logic:**
    -   Listen for client connections on `d/.siso_server`.
    -   Upon receiving a `RunRequest`:
        -   Respond with `WrongVersion` if there's a version mismatch, then terminate.
        -   Otherwise, create two new Unix named pipes for stdout and stderr.
        -   Duplicate the pipe write ends to the server's stdout and stderr (e.g., using `dup2`).
        -   Respond to the client with `Started(stdout_pipe_path, stderr_pipe_path)`.
    -   Expect `WatchdogRequest` from the client at least every 500ms. If a timeout occurs, terminate the running command as if the client sent SIGINT.
    -   Execute the underlying Siso function with the arguments from `RunRequest`.
    -   Handle IPC requests for signal forwarding.

3.  **IPC Communication:**
    -   Use the `golang-ipc` library.
    -   Messages between client and server will be JSON encoded.
    -   Key message types:
        -   `RunRequest`: Contains command arguments and client version.
        -   `RunResponse`: `WrongVersion`, `Started(stdout_pipe, stderr_pipe)`.
        -   `WatchdogRequest`: Client heartbeat.
        -   `WatchdogResponse`: Server heartbeat.
        -   `SignalRequest`: Contains the signal to forward.

4.  **Locking:**
    -   The client lock `d/.siso_client_lock` prevents multiple clients from trying to start/connect to the server simultaneously in a racy way.

## Out of Scope

-   Automatic daemon start on system boot.
-   Complex orchestration with systemd or other init systems.
-   Daemon management commands (start, stop, status) - The daemon is started on demand.