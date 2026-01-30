package daemonize

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"syscall"
)

func startServer(socketPath string) error {
	// Windows doesn't support fork(), so this is how we do it in a cross-platform way.
	log.Println("Attempting to start server...")
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("failed to get executable path: %w", err)
	}
	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid: true,
	}
	cmd.Env = append(cmd.Env, "DAEMONIZE=1")
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to start server process: %w", err)
	}
	log.Printf("Server process started with PID %d", cmd.Process.Pid)
	return nil
}

func NewDaemon(socketPath string, handler Handler, request any, update func(string, ...any)) error {
	if os.Getenv("DAEMONIZE") == "1" {
		return Listen(socketPath, handler)
	} else {
		client, err := NewClient(socketPath, request, update)
		if err != nil {
			return err
		}
		os.Exit(client.Run())
	}
	return nil
}