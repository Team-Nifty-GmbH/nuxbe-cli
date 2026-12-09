package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"github.com/Team-Nifty-GmbH/nuxbe-cli/internal/cli"
)

// version is set by goreleaser.
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := cli.Run(ctx, &cli.App{Version: version}, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
