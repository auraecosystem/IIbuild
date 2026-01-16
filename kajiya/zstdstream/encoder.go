package zstdstream

import (
	"io"
	"io/fs"
	"sync"

	"github.com/klauspost/compress/zstd"
)

var encoderPool = sync.Pool{
	New: func() any {
		d, err := zstd.NewWriter(nil)
		if err != nil {
			panic(err)
		}
		return d
	},
}

// CompressingReader is a Reader that reads data from a source, compresses it using Zstd and
// returns the compressed bytes to the caller.
type CompressingReader struct {
	io.Reader

	pipeReader *io.PipeReader
}

// NewCompressingReader creates a CompressingReader.
func NewCompressingReader(src io.Reader) *CompressingReader {
	pipeReader, pipeWriter := io.Pipe()
	encoder := encoderPool.Get().(*zstd.Encoder)
	encoder.Reset(pipeWriter)
	go func() {
		_, err := encoder.ReadFrom(src)
		if closeErr := encoder.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
		_ = pipeWriter.CloseWithError(err)
		encoder.Reset(nil)
		encoderPool.Put(encoder)
	}()

	return &CompressingReader{
		pipeReader: pipeReader,
	}
}

func (d *CompressingReader) Read(p []byte) (n int, err error) {
	if d == nil {
		return 0, fs.ErrInvalid
	}
	return d.pipeReader.Read(p)
}
