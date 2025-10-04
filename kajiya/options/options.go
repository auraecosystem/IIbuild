package options

// Option is a generic type for service constructor options.
type Option[T any] func(T)
