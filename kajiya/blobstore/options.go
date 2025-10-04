package blobstore

import "go.chromium.org/build/kajiya/options"

// DiscardUploadedBlobs configures the blobstore service to discard uploaded content.
func DiscardUploadedBlobs(enabled bool) options.Option[*Service] {
	return func(s *Service) {
		s.discardUploads = enabled
	}
}
