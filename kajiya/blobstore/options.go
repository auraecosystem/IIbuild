package blobstore

import "go.chromium.org/build/kajiya/options"

// DiscardUploadedBlobs configures the blobstore service to discard uploaded content.
func DiscardUploadedBlobs(enabled bool) options.Option[*Service] {
	return func(s *Service) {
		s.discardUploads = enabled
	}
}

// WithQuiet configures the blobstore service to suppress non-error log output.
func WithQuiet() options.Option[*Service] {
	return func(s *Service) {
		s.quiet = true
	}
}
