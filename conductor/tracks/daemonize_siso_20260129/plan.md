# Implementation Plan for Daemonizing Siso

## Phase 1: IPC Setup and Server/Client Skeleton

-   [ ] Task: Define JSON message formats for IPC.
    -   [ ] Define `RunRequest`, `RunResponse` (including `WrongVersion`, `Started`).
    -   [ ] Define `WatchdogRequest`, `WatchdogResponse`.
    -   [ ] Define `SignalRequest`.
-   [ ] Task: Implement basic IPC server listener using `golang-ipc`.
    -   [ ] Write tests for server startup and shutdown.
    -   [ ] Implement server loop to accept connections.
-   [ ] Task: Implement basic IPC client connection logic.
    -   [ ] Write tests for client connecting to server.
    -   [ ] Implement client function to connect to `d/.siso_server`.

## Phase 2: Server-Side RunRequest Handling

-   [ ] Task: Implement `RunRequest` handler in the server.
    -   [ ] Write tests for version check and `WrongVersion` response.
    -   [ ] Implement version checking.
    -   [ ] Write tests for creating stdout/stderr pipes.
    -   [ ] Implement named pipe creation.
    -   [ ] Write tests for `dup2` and stdout/stderr redirection.
    -   [ ] Implement redirection.
    -   [ ] Write tests for sending `Started` response.
    -   [ ] Implement sending `Started` with pipe paths.
-   [ ] Task: Implement placeholder for running the actual Siso command.

## Phase 3: Client-Side Request and Output Streaming

-   [ ] Task: Implement client logic to send `RunRequest` and handle response.
    -   [ ] Write tests for handling `WrongVersion`.
    -   [ ] Write tests for handling `Started` and opening pipes.
    -   [ ] Implement response handling.
-   [ ] Task: Implement stdout/stderr streaming goroutines in the client.
    -   [ ] Write tests for copying pipe content to client stdout/stderr.
    -   [ ] Implement the goroutines.

## Phase 4: Watchdog Implementation

-   [ ] Task: Implement client-side watchdog sender.
    -   [ ] Write tests for sending `WatchdogRequest` periodically.
    -   [ ] Implement the 100ms ticker and send logic.
    -   [ ] Write tests for timeout and server death detection.
    -   [ ] Implement the 500ms timeout logic.
-   [ ] Task: Implement server-side watchdog receiver.
    -   [ ] Write tests for receiving `WatchdogRequest` and sending `WatchdogResponse`.
    -   [ ] Implement the handler.
    -   [ ] Write tests for client timeout detection in server.
    -   [ ] Implement server-side timeout logic (500ms).
    -   [ ] Implement command termination on client timeout.

## Phase 5: Signal Handling

-   [ ] Task: Implement signal catching in the client.
    -   [ ] Write tests for trapping SIGINT/SIGTERM.
    -   [ ] Implement signal listeners.
-   [ ] Task: Implement client sending `SignalRequest` via IPC.
    -   [ ] Write tests for sending signals to server.
    -   [ ] Implement the IPC send on signal.
-   [ ] Task: Implement server handling `SignalRequest`.
    -   [ ] Write tests for receiving signals and forwarding to the Siso process.
    -   [ ] Implement signal forwarding to the child process.

## Phase 6: On-Demand Server Forking and Locking

-   [ ] Task: Implement client-side file locking (`d/.siso_client_lock`).
    -   [ ] Write tests for acquiring and releasing the lock.
    -   [ ] Implement lock acquisition.
-   [ ] Task: Implement server startup logic in client.
    -   [ ] Write tests for detecting missing server.
    -   [ ] Write tests for forking process.
    -   [ ] Write tests for child process initializing server.
    -   [ ] Write tests for parent process connecting to new server.
    -   [ ] Implement the fork-exec logic.

## Phase 7: Integration and Cleanup

-   [ ] Task: Integrate daemon logic into Siso main function.
-   [ ] Task: Implement graceful server shutdown.
-   [ ] Task: Thorough testing of all features together.
-   [ ] Task: Conductor - User Manual Verification 'Phase 7: Integration and Cleanup' (Protocol in workflow.md)