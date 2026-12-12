package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/Infra-Dots/tfc-to-bucket/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := cli.New().ExecuteContext(ctx); err != nil {
		// cobra already printed the error.
		os.Exit(1)
	}
}
