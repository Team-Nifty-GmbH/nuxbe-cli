package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"unicode"

	"github.com/Team-Nifty-GmbH/nuxbe-cli/internal/cli"
)

// version is set by goreleaser.
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := cli.Run(ctx, &cli.App{Version: version}, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", strings.Map(func(r rune) rune {
			if unicode.IsControl(r) && r != '\n' {
				return -1
			}
			return r
		}, err.Error()))
		os.Exit(1)
	}
}
