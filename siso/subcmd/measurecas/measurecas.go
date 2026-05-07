package measurecas

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/subcommands"
	"golang.org/x/sync/errgroup"

	"go.chromium.org/build/siso/auth/cred"
	"go.chromium.org/build/siso/reapi"
	"go.chromium.org/build/siso/reapi/digest"

	_ "embed"
)

//go:embed unit_tests_large_digests.txt
var largeDigestsContent string

// Cmd returns the Command for the `measurecas` subcommand.
func Cmd(authOpts cred.Options) *Command {
	return &Command{
		authOpts: authOpts,
	}
}

func (*Command) Name() string {
	return "measurecas"
}

func (*Command) Synopsis() string {
	return "measure CAS performance"
}

func (*Command) Usage() string {
	return `measurecas [-project <project>] [-reapi_instance <instance>] [-count <count>]`
}

type Command struct {
	Flags     *flag.FlagSet
	authOpts  cred.Options
	projectID string
	reopt     *reapi.Option
	count     int
}

func (c *Command) SetFlags(flagSet *flag.FlagSet) {
	flagSet.StringVar(&c.projectID, "project", os.Getenv("SISO_PROJECT"), "cloud project ID. can be set by $SISO_PROJECT")
	c.reopt = new(reapi.Option)
	c.reopt.RegisterFlags(flagSet, reapi.Envs("REAPI"))
	flagSet.IntVar(&c.count, "count", 10, "repeat count")
}

func (c *Command) Execute(ctx context.Context, flagSet *flag.FlagSet, _ ...any) subcommands.ExitStatus {
	c.Flags = flagSet
	err := c.run(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return subcommands.ExitFailure
	}
	return subcommands.ExitSuccess
}

func (c *Command) run(ctx context.Context) error {
	c.reopt.UpdateProjectID(c.projectID)
	var credential cred.Cred
	err := c.reopt.CheckValid()
	if err != nil {
		return fmt.Errorf("reapi option is invalid: %w", err)
	}
	if c.reopt.NeedCred() {
		credential, err = cred.New(ctx, c.reopt.ServiceURI(), c.authOpts)
		if err != nil {
			return err
		}
	}

	ctx = reapi.NewContext(ctx, nil)
	client, err := reapi.New(ctx, credential, *c.reopt)
	if err == nil {
		err = client.Init(ctx)
	}
	if err != nil {
		return err
	}
	defer client.Close()

	// Digestの読み込み
	var digests []digest.Digest
	scanner := bufio.NewScanner(strings.NewReader(largeDigestsContent))
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		d, err := digest.Parse(line)
		if err != nil {
			continue
		}
		digests = append(digests, d)
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("scan digests content: %w", err)
	}

	if len(digests) < c.count {
		c.count = len(digests)
	}

	fmt.Printf("Measuring CAS performance with %d different files (%d times parallel)\n", len(digests), c.count)

	var eg errgroup.Group
	for i := 0; i < c.count; i++ {
		i := i
		d := digests[i]
		eg.Go(func() error {
			t0 := time.Now()
			b, err := client.Get(ctx, d, "measure")
			dur := time.Since(t0)
			if err != nil {
				fmt.Printf("[%d] Error: %v (took %s)\n", i, err, dur)
				return err
			}
			fmt.Printf("[%d] Success: %d bytes took %s\n", i, len(b), dur)
			return nil
		})
	}

	return eg.Wait()
}
