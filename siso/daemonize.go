package main

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"strconv"
	"syscall"
	"time"

	"go.chromium.org/build/siso/daemonize"
	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/subcmd/ninja"
	"go.chromium.org/build/siso/ui"
)

// TODO: change this
const defaultTimeout = 1 * time.Hour

type Handler struct{
	f func() int
}

func (h *Handler) Run(ctx context.Context, data []byte) int {
	var req ninja.Request
	err := json.Unmarshal(data, &req)
	// Since the client/server verison is the same this should never fail.
	if err != nil {
		clog.Fatalf(ctx, "Unable to unmarshal data: %v", err)
	}
	ui.SetTermUi(req.UseTermUI)
	return h.f()
}

func (h *Handler) OnIdle(log *log.Logger) {
	// TODO: We could make optimizations such as not writing hashfs after every request, instead only writing it on shutdown
}

func (h *Handler) OnClientInterrupted(cancel context.CancelFunc, logger *log.Logger) {
	logger.Printf("Client was control-C'd; cancelling client's request")
	cancel()
}

func (h *Handler) OnClientDisconnected(cancel context.CancelFunc, logger *log.Logger) {
	println("Client disconnected; cancelling client's request")
	cancel()
}

func (h *Handler) OnClientTerminated(logger *log.Logger) {
	println("Client was SIGTERM'd; Assuming they really wanted to SIGTERM siso")
	syscall.Kill(os.Getpid(), syscall.SIGTERM)
}

func runDaemonServer(f func() int) error {
	timeoutSec, _ := strconv.Atoi(os.Getenv("SISO_SERVER_TIMEOUT_SEC"))
	timeout := defaultTimeout
	if timeoutSec > 0 {
		timeout = time.Duration(timeoutSec) * time.Second
	}
	return daemonize.Listen(
		context.Background(),
		os.Getenv("DAEMONIZE"),
		&Handler{f: f},
		timeout,
	)
}