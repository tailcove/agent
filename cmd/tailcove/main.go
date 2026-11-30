// Command tailcove works with Tailcove from a terminal or a CI job: log in,
// tail and search logs, send a program's output to a source, set up a
// project, record deploys and upload source maps.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/tailcove/agent/internal/cli"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	ctx, cancel := context.WithCancel(context.Background())

	app := cli.New(version)

	// The first Ctrl-C (or SIGTERM) asks the running command to stop: tail
	// stops, pipe flushes what it holds. A second one ends the program at once.
	// While dev runs a command, every one is passed on to that command instead.
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)

	go func() {
		stops := 0

		for sig := range signals {
			if app.Signal(sig) {
				continue
			}

			if stops++; stops == 1 {
				cancel()
			} else {
				os.Exit(130)
			}
		}
	}()

	// pipe keeps reading and sending when whatever reads its output goes away
	// (tailcove pipe | head), so it asks for a closed stdout to be an error it
	// handles rather than a signal that ends the program.
	app.IgnoreSIGPIPE = func() { signal.Ignore(syscall.SIGPIPE) }

	os.Exit(app.Main(ctx, os.Args[1:]))
}
