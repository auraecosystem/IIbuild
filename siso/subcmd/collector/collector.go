// Program otelcol-custom is an OpenTelemetry Collector binary.
package collector

import (
	"context"
	"flag"
	"log"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	envprovider "go.opentelemetry.io/collector/confmap/provider/envprovider"
	fileprovider "go.opentelemetry.io/collector/confmap/provider/fileprovider"
	httpprovider "go.opentelemetry.io/collector/confmap/provider/httpprovider"
	httpsprovider "go.opentelemetry.io/collector/confmap/provider/httpsprovider"
	yamlprovider "go.opentelemetry.io/collector/confmap/provider/yamlprovider"
	"go.opentelemetry.io/collector/otelcol"

	"github.com/google/subcommands"
)

type Command struct {
	version    string
	configFile string
}

func Cmd(version string) *Command {
	return &Command{
		version: version,
	}
}

func (*Command) Name() string {
	return "collector"
}

func (*Command) Synopsis() string {
	return "starts the collector binary"
}

func (*Command) Usage() string {
	return "Starts the collector binary. The lifecycle should be managed by autoninja."
}

func (c *Command) SetFlags(flagSet *flag.FlagSet) {
	flagSet.StringVar(&c.configFile, "config", "", "path to config file or the config itself in yaml format.")
}

func (c *Command) Execute(_ context.Context, f *flag.FlagSet, args ...any) subcommands.ExitStatus {
	info := component.BuildInfo{
		Command:     "otelcol-custom",
		Description: "Local OpenTelemetry Collector binary",
		Version:     c.version,
	}

	set := otelcol.CollectorSettings{
		BuildInfo: info,
		Factories: components,
		ConfigProviderSettings: otelcol.ConfigProviderSettings{
			ResolverSettings: confmap.ResolverSettings{
				ProviderFactories: []confmap.ProviderFactory{
					envprovider.NewFactory(),
					fileprovider.NewFactory(),
					httpprovider.NewFactory(),
					httpsprovider.NewFactory(),
					yamlprovider.NewFactory(),
				},
			},
		},
		ProviderModules: map[string]string{
			envprovider.NewFactory().Create(confmap.ProviderSettings{}).Scheme():   "go.opentelemetry.io/collector/confmap/provider/envprovider v1.44.0",
			fileprovider.NewFactory().Create(confmap.ProviderSettings{}).Scheme():  "go.opentelemetry.io/collector/confmap/provider/fileprovider v1.44.0",
			httpprovider.NewFactory().Create(confmap.ProviderSettings{}).Scheme():  "go.opentelemetry.io/collector/confmap/provider/httpprovider v1.44.0",
			httpsprovider.NewFactory().Create(confmap.ProviderSettings{}).Scheme(): "go.opentelemetry.io/collector/confmap/provider/httpsprovider v1.44.0",
			yamlprovider.NewFactory().Create(confmap.ProviderSettings{}).Scheme():  "go.opentelemetry.io/collector/confmap/provider/yamlprovider v1.44.0",
		},
		ConverterModules: []string{},
	}

	otelcolArgs := f.Args()
	if c.configFile != "" {
		otelcolArgs = append(otelcolArgs, "--config", c.configFile)
	}

	if err := run(set, otelcolArgs); err != nil {
		log.Fatal(err)
		return subcommands.ExitFailure
	}
	return subcommands.ExitSuccess
}

func runInteractive(params otelcol.CollectorSettings, args []string) error {
	cmd := otelcol.NewCommand(params)
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		log.Fatalf("collector server run finished with error: %v", err)
	}

	return nil
}
