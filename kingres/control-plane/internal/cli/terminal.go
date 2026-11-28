// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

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
		ReadPassword: readPassword,
	}
}

// readPassword reads a line without echo. An interrupt (Ctrl-C, which the process catches to
// end its waits) ends the prompt and puts the terminal back as it was.
func readPassword(ctx context.Context, prompt string, stderr io.Writer) (string, error) {
	fd := int(os.Stdin.Fd()) //nolint:gosec // a file descriptor fits an int
	fmt.Fprint(stderr, prompt)
	saved, _ := term.GetState(fd)
	type res struct {
		s   string
		err error
	}
	ch := make(chan res, 1)
	go func() {
		b, err := term.ReadPassword(fd)
		ch <- res{string(b), err}
	}()
	select {
	case r := <-ch:
		fmt.Fprintln(stderr)
		return r.s, r.err
	case <-ctx.Done():
		if saved != nil {
			_ = term.Restore(fd, saved)
		}
		fmt.Fprintln(stderr)
		return "", ctx.Err()
	}
}

// RunProcess runs the CLI for the process. The first Ctrl-C or SIGTERM cancels the context, which
// ends a wait, a transfer or a prompt (a task that was started goes on); after it the default
// action of the signal is back, so a second one ends the process at once.
func RunProcess(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() { <-ctx.Done(); stop() }()
	return Main(ctx, NewProcessApp(), args)
}
