package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync/atomic"

	"github.com/google/uuid"
	"google.golang.org/genproto/googleapis/bytestream"
)

const instance = "default_instance"

func Uploader(ctx context.Context, client bytestream.ByteStreamClient, filesToUpload <-chan DigestedFile, count *atomic.Int64, totalSize *atomic.Int64) error {
	// Allocate a buffer for reading file chunks
	buffer := make([]byte, 1*1024*1024) // 1 MiB

	for f := range filesToUpload {
		if f.size == 0 {
			// Skip empty files, as we can assume the server already knows the empty
			// blob.
			continue
		}

		// Open the file for reading
		fd, err := os.Open(f.path)
		if err != nil {
			return fmt.Errorf("failed to open file: %w", err)
		}

		// Create a ByteStream client and upload the file
		stream, err := client.Write(ctx)
		if err != nil {
			return fmt.Errorf("failed to create write stream: %w", err)
		}

		// Initialize the write request
		resourceName := fmt.Sprintf("%s/uploads/%s/blobs/%s/%d", instance, uuid.New(), f.digest, f.size)
		writeReq := &bytestream.WriteRequest{
			ResourceName: resourceName,
		}

		// Upload the file in chunks
		for ctx.Err() == nil {
			// Read a chunk from the file
			n, err := fd.Read(buffer)
			if err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				return fmt.Errorf("failed to read file chunk: %w", err)
			}

			// Update the write request and send the chunk
			writeReq.Data = buffer[:n]
			writeReq.FinishWrite = writeReq.WriteOffset+int64(n) == f.size
			if err := stream.Send(writeReq); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				return fmt.Errorf("failed to send data chunk: %w", err)
			}

			// Clear the resource name after the first request, as it is only needed in
			// the first request and we can save some bandwidth by not sending it again.
			writeReq.ResourceName = ""

			// Update the write offset for the next chunk
			writeReq.WriteOffset += int64(n)
		}
		fd.Close()
		if err := ctx.Err(); err != nil {
			return err
		}

		// Close the stream and get the server's response
		res, err := stream.CloseAndRecv()
		if err != nil {
			return fmt.Errorf("failed to close stream and receive response for %q aka %q: %w", f.path, resourceName, err)
		}

		// Verify that the upload is complete
		if res.CommittedSize != f.size {
			return fmt.Errorf("upload incomplete: expected %d bytes, committed %d bytes", f.size, res.CommittedSize)
		}

		// Update statistics
		count.Add(1)
		totalSize.Add(f.size)
		// uploadedBytes := res.CommittedSize - statusResp.CommittedSize
		// log.Printf("Uploaded: %q (%s/%d) by sending %d bytes", f.path, f.digest, f.size, uploadedBytes)
	}

	return nil
}
