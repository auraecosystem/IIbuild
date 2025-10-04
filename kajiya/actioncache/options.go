package actioncache

import "go.chromium.org/build/kajiya/options"

// WithQuiet configures the actioncache service to suppress non-error log output.
func WithQuiet() options.Option[*Service] {
	return func(s *Service) {
		s.quiet = true
	}
}
