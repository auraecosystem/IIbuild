package shutdownextension

import (
	"go.opentelemetry.io/collector/component"
)

type Config struct {
	Endpoint     string `mapstructure:"endpoint"`
	ShutdownPath string `mapstructure:"shutdown_path"`
}

func createDefaultConfig() component.Config {
	return &Config{
		Endpoint:     "127.0.0.1:55555",
		ShutdownPath: "/shutdown",
	}
}
