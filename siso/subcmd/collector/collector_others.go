//go:build !windows

package collector

import "go.opentelemetry.io/collector/otelcol"

func run(params otelcol.CollectorSettings, args []string) error {
	return runInteractive(params, args)
}
