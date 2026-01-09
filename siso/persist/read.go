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

// Header is at the beginning of the mmaped file.
type Header struct {
	MagicBytes    [4]byte
	SchemaVersion uint32
	MmapAddress   uintptr // The address this file was last mapped to
}

// ReadStruct attempts to mmap the file and cast it to the desired struct type.
// T is the type of the struct expected *after* the Header.
func ReadStruct[T any](path string, schemaVersion uint32) (*T, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
                        // The cache was not found. This is not an error.
			return nil, nil
		}
		return nil, fmt.Errorf("failed to open file: %w", err)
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
		return nil, fmt.Errorf("Unable to read full header from %s, got %d bytes", path, n)
	}

	// Directly cast the bytes to *Header
	header := (*Header)(unsafe.Pointer(&headerBytes[0]))

	// Validate Header
	if header.MagicBytes != magicBytes {
		return nil, fmt.Errorf("invalid magic bytes: %v", header.MagicBytes)
	}
        // If we're on a different schema version, the old cache is just invalid and we ignore it.
	if header.SchemaVersion != schemaVersion {
	    return nil, nil
	}

	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("failed to stat file: %w", err)
	}
	fileSize := fi.Size()

	// Attempt to mmap the entire file, letting the OS choose the address
	err = mmapFileAt(
		f,
		header.MmapAddress,
		fileSize,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to mmap: %v", err)
	}
	success = true

	// The actual struct T starts right after the header
	return (*T)(unsafe.Pointer(header.MmapAddress + headerSize)), nil
}
