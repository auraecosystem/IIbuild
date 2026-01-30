package daemonize

import (
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// Client represents a connection to the daemon server.
type Client struct {
	conn net.Conn
	cToS io.WriteCloser
	sToC io.ReadCloser
	pid  int
}

func fileExists(filename string) bool {
	info, err := os.Stat(filename)
	if os.IsNotExist(err) {
		return false
	}
	return !info.IsDir()
}

func connect(socketPath string, update func(string, ...any)) (*net.UnixConn, error) {
	if !fileExists(socketPath) {
		if err := startServer(socketPath); err != nil {
			log.Printf("Failed to start server: %v", err)
		}
	}

	var err error
	var netConn net.Conn
	for i := 0; i < 15; i++ {
		netConn, err = net.Dial("unix", socketPath)
		if err == nil {
			conn, ok := netConn.(*net.UnixConn)
			if !ok {
				netConn.Close()
				return nil, fmt.Errorf("connection is not a UnixConn")
			}
			return conn, nil
		}
		update("Failed to connect to %s (attempt %d): %v", socketPath, i+1, err)
		time.Sleep(time.Duration(100*(i+1)) * time.Millisecond)
	}
	return nil, fmt.Errorf("failed to connect to server at %s: %w", socketPath, err)
}

// NewClient establishes a connection to the server and prepares for FD passing.
func NewClient(socketPath string, request any, update func(string, ...any)) (*Client, error) {
	conn, err := connect(socketPath, update)
	if err != nil {
		return nil, err
	}

	c := &Client{
		conn: conn,
		pid:  os.Getpid(),
	}
	needsClose := true
	defer func() {
		if needsClose {
			c.Close()
		}
	}()

	cToSRead, cToSWrite, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("failed to create request pipe: %w", err)
	}
	c.cToS = cToSWrite

	sToCRead, sToCWrite, err := os.Pipe()
	if err != nil {
		cToSWrite.Close()
		cToSRead.Close()
		return nil, fmt.Errorf("failed to create s2c pipe: %w", err)
	}
	c.sToC = sToCRead

	fds := passedFds{
		Stdin:  uintptr(os.Stdin.Fd()),
		Stdout: uintptr(os.Stdout.Fd()),
		Stderr: uintptr(os.Stderr.Fd()),
		CToS:   uintptr(cToSRead.Fd()),
		SToC:   uintptr(sToCWrite.Fd()),
	}

	if err := SendFDs(conn, fds); err != nil {
		cToSWrite.Close()
		cToSRead.Close()
		sToCRead.Close()
		sToCWrite.Close()
		return nil, fmt.Errorf("SendFDs failed: %w", err)
	}
	cToSRead.Close()
	sToCWrite.Close()

	req, err := newRunRequest(request)
	if err != nil {
		return nil, err
	}
	req.Pid = c.pid

	if err := WriteMsg(c.cToS, req); err != nil {
		return nil, err
	}

	for {
		msg, err := readKnownMsg[runStarting](c.sToC)
		if err != nil {
			return nil, fmt.Errorf("failed to read RunStarting: %w", err)
		}

		if msg.VersionMismatch {
			update("Server version mismatch, restarting server...")
			time.Sleep(250 * time.Millisecond)
			needsClose = false
			c.Close()
			return NewClient(socketPath, request, update)
		}

		if msg.Owner == c.pid {
			update("Connected to server, I am the owner.")
			break
		}
		update("Waiting for server to finish request from PID %d", msg.Owner)
	}

	needsClose = false
	return c, nil
}

func (c *Client) Run() int {
	defer c.Close()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		for sig := range sigChan {
			log.Printf("Client received signal: %v", sig)
			signalReq := &signalRequest{Signal: sig.(syscall.Signal)}

			if err := WriteMsg(c.cToS, signalReq); err != nil {
				log.Printf("Error forwarding signal %v to daemon: %v", sig, err)
			}

			if sig == syscall.SIGTERM {
				log.Println("Re-raising SIGTERM on client")
				signal.Stop(sigChan)
				syscall.Kill(c.pid, syscall.SIGTERM)
				return
			}
		}
	}()
	defer signal.Stop(sigChan)

	msg, err := readKnownMsg[runComplete](c.sToC)
	if err == io.EOF {
		log.Fatal("Server process died unexpectedly")
	} else if err != nil {
		log.Fatalf("Error while attempting to read message from server: %v", err)
	}
	return msg.ReturnCode
}

// Close closes the connection and associated pipe ends.
func (c *Client) Close() error {
	if c.cToS != nil {
		c.cToS.Close()
	}
	if c.sToC != nil {
		c.sToC.Close()
	}
	if c.conn != nil {
		return c.conn.Close()
	}
	return nil
}
