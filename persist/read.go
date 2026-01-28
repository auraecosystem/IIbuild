package persist

import (
	"fmt"
	"io"
	"os"
	"unsafe"
	// "sync/atomic" // Assuming atomic is used elsewhere in your allocator
)

// go memory dump
var magicBytes = [4]byte{'#', 'g', 'm', 'd'}

// Header is at the beginning of the mmap'ed file.
type Header struct {
	magicBytes    [4]byte
	headerVersion uint64
	schemaVersion uint64

	// The address this file must be mmap'd to.
	// Required to preserve pointer semantics.
	baseAddr uintptr
	// The address of the root element in the struct.
	root uintptr
}

// ReadStruct attempts to mmap the file and cast it to the desired struct type.
// T is the type of the struct expected *after* the Header.
func ReadStruct[T any](path string) (*Allocator, *T, error) {
	schemaVersion := SchemaVersion[T]()
	headerVersion := SchemaVersion[Header]()
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, os.ErrNotExist
		}
		return nil, nil, fmt.Errorf("failed to open file: %w", err)
	}
	success := false
	defer func() {
		if !success {
			f.Close()
		}
	}()

	headerSize := unsafe.Sizeof(Header{})
	headerBytes := make([]byte, headerSize)
	n, _ := io.ReadAtLeast(f, headerBytes, int(headerSize))
	if n != int(headerSize) {
		return nil, nil, fmt.Errorf("Unable to read full header from %s, got %d bytes", path, n)
	}

	// Directly cast the bytes to *Header
	header := (*Header)(unsafe.Pointer(&headerBytes[0]))

	// Validate Header
	if header.magicBytes != magicBytes {
		return nil, nil, fmt.Errorf("invalid magic bytes: %v", header.magicBytes)
	}
	// If we're on a different schema version, the old cache is just invalid and we ignore it.
	if header.schemaVersion != schemaVersion || header.headerVersion != headerVersion {
		return nil, nil, os.ErrNotExist
	}

	fi, err := f.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to stat file: %w", err)
	}
	fileSize := fi.Size()

	if err = mmapFileAt(f, header.baseAddr, allocatorSize); err != nil {
		return nil, nil, err
	}

	allocator := &Allocator{
		base: header.baseAddr,
		next: header.baseAddr + uintptr(fileSize),
		end: header.baseAddr + allocatorSize,
	}
	root := (*T)(unsafe.Pointer(header.root))
	return allocator, root, nil
}
