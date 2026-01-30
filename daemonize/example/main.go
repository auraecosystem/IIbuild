package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"

	"go.chromium.org/build/daemonize"
)

// SimpleHandler is a basic implementation of the daemonize.Handler interface.
type SimpleHandler struct {
	sum int
}

type Request struct {
	N int
}

func (h *SimpleHandler) Main(r *Request) error {
	fmt.Printf("Handler: Request was %d\n", r.N)
	h.sum += r.N
	fmt.Printf("Handler: Sum is now %d\n", h.sum)
	return nil
}

func (h *SimpleHandler) Run(request []byte) int {
	r := Request{}
	if err := json.Unmarshal(request, &r); err != nil {
		log.Printf("Error unmarshaling request: %v", err)
		return 1
	}
	if err := h.Main(&r); err != nil {
		log.Printf("Error in Main: %v", err)
		return 1
	}
	return 0
}

func (h *SimpleHandler) HandleDisconnect() {
	log.Println("Handler: Client Disconnected or Signaled")
}

func main() {
	socket := flag.String("socket", "", "Path to scket")
	n := flag.Int("n", 1, "Number to add")
	flag.Parse()
	if *socket == "" {
		log.Fatalf("Missing socket")
	}

	request := &Request{N: *n}

	updateFunc := func(format string, args ...any) {
		println(fmt.Sprintf("[CLIENT] "+format, args...))
	}

	err := daemonize.NewDaemon(*socket, &SimpleHandler{}, request, updateFunc)
	if err != nil {
		log.Fatalf("NewClient failed: %v", err)
	}
}
