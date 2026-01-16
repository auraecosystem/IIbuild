package digest

import (
	"encoding/hex"
	"hash"
	"io"
	"io/fs"
	"os"
)

type HashingFileWriter struct {
	io.WriteCloser
	io.ReaderFrom
	io.WriterTo

	file   *os.File
	path   string
	hasher hash.Hash
	size   int64
}

// NewHashingFileWriter creates a new file at the given path and returns a HashingFileWriter.
func NewHashingFileWriter(path string) (*HashingFileWriter, error) {
	flags := os.O_WRONLY
	if path != os.DevNull {
		flags |= os.O_CREATE | os.O_EXCL
	}
	f, err := os.OpenFile(path, flags, 0644)
	if err != nil {
		return nil, err
	}
	return &HashingFileWriter{
		file:   f,
		path:   path,
		hasher: hashFn.New(),
	}, nil
}

func (h *HashingFileWriter) Write(p []byte) (n int, err error) {
	if h == nil || h.file == nil {
		return 0, fs.ErrInvalid
	}
	n, err = h.file.Write(p)
	if n > 0 {
		h.hasher.Write(p[:n])
		h.size += int64(n)
	}
	return n, err
}

//	func (h *HashingFileWriter) ReadFrom(r io.Reader) (n int64, err error) {
//		//TODO implement me
//		panic("implement me")
//	}
//
//	func (h *HashingFileWriter) WriteTo(w io.Writer) (n int64, err error) {
//		//TODO implement me
//		panic("implement me")
//	}

func (h *HashingFileWriter) Close() error {
	if h == nil || h.file == nil {
		return fs.ErrInvalid
	}
	err := h.file.Close()
	h.file = nil
	return err
}

func (h *HashingFileWriter) Delete() error {
	if h == nil || h.path == "" {
		return fs.ErrInvalid
	}
	_ = h.Close()
	err := os.Remove(h.path)
	h.path = ""
	return err
}

func (h *HashingFileWriter) Path() string {
	if h == nil {
		return ""
	}
	return h.path
}

func (h *HashingFileWriter) Hash() string {
	if h == nil {
		return Empty.Hash
	}
	return hex.EncodeToString(h.hasher.Sum(nil))
}

func (h *HashingFileWriter) Size() int64 {
	if h == nil {
		return 0
	}
	return h.size
}

func (h *HashingFileWriter) Digest() Digest {
	return Digest{
		Hash: h.Hash(),
		Size: h.Size(),
	}
}
