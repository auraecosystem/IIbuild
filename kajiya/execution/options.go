package execution

import "go.chromium.org/build/kajiya/options"

// WithQuiet configures the execution service to suppress non-error log output.
func WithQuiet() options.Option[*Service] {
	return func(s *Service) {
		s.quiet = true
	}
}
