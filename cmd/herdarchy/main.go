// Command herdarchy is the herdarchy CLI.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/cli"
	"github.com/herdarchy-dev/herdarchy/internal/command"
)

// commandTimeout bounds each call to herdr or a notification command.
const commandTimeout = 40 * time.Second

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Run(ctx, os.Args[1:], cli.Env{
		Stdin:  os.Stdin,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
		Getenv: os.Getenv,
		Runner: command.Exec{Timeout: commandTimeout},
		Now:    time.Now,
	})
	stop()
	os.Exit(code)
}
