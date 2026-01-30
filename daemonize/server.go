package daemonize

import (
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
)

type instance struct {
	value  *runStarting
	update chan *runStarting
}

type server struct {
	version string
	handler Handler
	queue   []*instance
	mutex   sync.Mutex
	Close   func()
	logger  *log.Logger
}

func (s *server) finished(r *runStarting) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	isExecuting := len(s.queue) > 0 && s.queue[0].value == r
	originalQueueLen := len(s.queue)
	s.queue = slices.DeleteFunc(s.queue, func(i *instance) bool { return i.value == r })

	if originalQueueLen > len(s.queue) && isExecuting && len(s.queue) > 0 {
		newHead := s.queue[0].value
		for _, i := range s.queue {
			select {
			case i.update <- newHead:
			default:
			}
		}
	}
}

func (s *server) enqueue(r *runStarting) <-chan *runStarting {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	ch := make(chan *runStarting, 1)
	inst := &instance{value: r, update: ch}
	s.queue = append(s.queue, inst)

	if len(s.queue) == 1 {
		ch <- r
	} else {
		ch <- s.queue[0].value
	}
	return ch
}

// Listen starts a Unix Domain Socket listener at the given socket path.
func Listen(socketPath string, handler Handler) error {
	if err := os.MkdirAll(filepath.Dir(socketPath), 0700); err != nil {
		return fmt.Errorf("failed to create socket directory: %w", err)
	}

	logFile, err := os.OpenFile(socketPath + "_server.log", os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("failed to open server log file: %w", err)
	}
	// Not closing logFile, since we want it open until process exits.
	logger := log.New(logFile, "SERVER: ", log.LstdFlags|log.Lshortfile)

	v, err := version()
	if err != nil {
		err = fmt.Errorf("Failed to get version: %v", err)
		logger.Println(err)
		return err
	}
	s := &server{
		version: v,
		handler: handler,
		logger:  logger,
	}

	if err := os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
		err = fmt.Errorf("failed to remove stale socket: %w", err)
		logger.Println(err)
		return err
	}

	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		err = fmt.Errorf("failed to listen on unix socket: %w", err)
		logger.Println(err)
		return err
	}
	s.Close = func() {
		logger.Println("Closing listener and removing socket.")
		listener.Close()
		os.Remove(socketPath)
		logFile.Close()
	}

	logger.Printf("Server listening on %s\n", socketPath)

	for {
		conn, err := listener.Accept()
		if err != nil {
			s.logger.Printf("Error accepting connection: %v\n", err)
			continue
		}
		go handleConnection(s, conn.(*net.UnixConn))
	}
}

// handleConnection manages a single client connection.
func handleConnection(s *server, conn *net.UnixConn) {
	defer conn.Close()
	s.logger.Printf("Accepted connection from %s\n", conn.RemoteAddr())

	fds, err := RecvFDs(conn)
	if err != nil {
		s.logger.Printf("Error receiving FDs: %v\n", err)
		return
	}

	defer syscall.Close(int(fds.CToS))
	defer syscall.Close(int(fds.SToC))
	defer syscall.Close(int(fds.Stdin))
	defer syscall.Close(int(fds.Stdout))
	defer syscall.Close(int(fds.Stderr))

	cToS := os.NewFile(fds.CToS, "cToS")
	defer cToS.Close()
	sToC := os.NewFile(fds.SToC, "sToC")
	defer sToC.Close()

	msg, err := readKnownMsg[runRequest](cToS)
	if err != nil {
		s.logger.Printf("Failed to read runRequest: %v\n", err)
		return
	}

	ready := &runStarting{
		VersionMismatch: s.version != msg.Version,
		Owner:           msg.Pid,
	}

	updateChan := s.enqueue(ready)

	var currentRun *runStarting
	for {
	    currentRun = <- updateChan
		if err := WriteMsg(sToC, currentRun); err != nil {
			s.logger.Printf("Failed to write initial runStarting: %v\n", err)
			s.finished(ready)
			return
		}
		if currentRun.Owner == msg.Pid {
			s.logger.Printf("Client %d now owns the server\n", msg.Pid)
			break
		}
	}

	if currentRun.VersionMismatch {
		s.logger.Printf("Version mismatch for client %d, server killing itself", msg.Pid)
		s.Close()
		os.Exit(0)
	}

	// Stdio redirection
	if err := syscall.Dup2(int(fds.Stdin), syscall.Stdin); err != nil {
		s.logger.Printf("error Dup2 stdin: %v", err)
	}
	// We now have a stderr that we can write to.
	printError := func(format string, args ...any) {
		s.logger.Printf(format, args...)
		println(fmt.Sprintf(format, args...))
	}
	if err := syscall.Dup2(int(fds.Stdout), syscall.Stdout); err != nil {
		printError("error Dup2 stdout: %v", err)
	}
	if err := syscall.Dup2(int(fds.Stderr), syscall.Stderr); err != nil {
		printError("error Dup2 stderr: %v", err)
	}

	done := false
	go func() {
		for {
			sigMsg, err := readKnownMsg[signalRequest](cToS)
			// When this finishes, the client will disconnect and we'll
			// probably receive a EOF.
			if done { return }
			if err != nil {
				if err == io.EOF {
					s.logger.Println("Client disconnected")
					s.handler.HandleDisconnect()
				} else {
					printError("Failed to read signalRequest: %v", err)
				}
				s.finished(ready)
				return
			}
			s.logger.Printf("Server received signal: %v", sigMsg.Signal)
			switch sigMsg.Signal {
			case syscall.SIGINT, syscall.SIGTERM:
				if sigMsg.Signal == syscall.SIGTERM {
					// Trigger the same signal on the server.
					syscall.Kill(os.Getpid(), sigMsg.Signal)
					s.Close()
					os.Exit(1)
				}
			default:
				s.logger.Printf("Unsupported signal %d", sigMsg.Signal)
			}
		}
	}()

	returnCode := s.handler.Run(msg.Request)
	done = true

	if err := WriteMsg(sToC, &runComplete{
		ReturnCode: returnCode,
	}); err != nil {
		printError("Failed to write runComplete: %v", err)
	}
	s.finished(ready)
}