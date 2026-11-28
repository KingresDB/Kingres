// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"

	"golang.org/x/term"
)

// NewProcessApp is the App of the real process: the standard streams, the
// environment and the terminal prompt.
func NewProcessApp() *App {
	return &App{
		Stdin:  os.Stdin,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
		IsTerminal: func() bool {
			return term.IsTerminal(int(os.Stdin.Fd())) //nolint:gosec // a file descriptor fits an int
		},
		ReadPassword: func(prompt string, stderr io.Writer) (string, error) {
			fmt.Fprint(stderr, prompt)
			b, err := term.ReadPassword(int(os.Stdin.Fd())) //nolint:gosec // a file descriptor fits an int
			fmt.Fprintln(stderr)
			return string(b), err
		},
	}
}

// RunProcess runs the CLI for the process: Ctrl-C cancels the context, which
// stops a wait or a transfer (a task that was started goes on).
func RunProcess(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return Main(ctx, NewProcessApp(), args)
}

var _ http.RoundTripper
