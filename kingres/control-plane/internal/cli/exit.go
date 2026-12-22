// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"errors"
	"fmt"
)

// Exit codes of kingres-cli. They are part of the interface: scripts may
// branch on them, so a value is never reused for another meaning.
const (
	ExitOK          = 0  // the command did what it was asked
	ExitFailure     = 1  // any other failure (an unexpected answer, a local file that cannot be read)
	ExitUsage       = 2  // the command line is wrong: unknown command, missing argument, bad flag
	ExitConnect     = 3  // the server could not be reached or its certificate was not accepted
	ExitAuth        = 4  // not signed in, bad credentials, expired session or token (HTTP 401)
	ExitForbidden   = 5  // the role may not do it, or the CSRF or transport rule refused it (HTTP 403)
	ExitNotFound    = 6  // the resource does not exist (HTTP 404, 410)
	ExitConflict    = 7  // the state does not allow it now (HTTP 409)
	ExitRejected    = 8  // the request is wrong or cannot be done (HTTP 400, 413, 416, 422)
	ExitUnavailable = 9  // the server cannot serve now, or the rate limit applies (HTTP 429, 503, 5xx)
	ExitTaskFailed  = 10 // --wait: the task ended failed
	ExitTimeout     = 11 // --wait: the timeout ran out before the task ended; the task goes on
	ExitCanceled    = 12 // the command was interrupted, or the operator answered no to a question
	ExitNotReady    = 13 // config ready: the change is blocked or superseded, which waiting does not fix
)

// ExitCodes documents the codes for the help text and the guide.
var ExitCodes = []struct {
	Code int
	Text string
}{
	{ExitOK, "success"},
	{ExitFailure, "other failure"},
	{ExitUsage, "usage error (command line)"},
	{ExitConnect, "cannot connect, or the TLS certificate is not trusted"},
	{ExitAuth, "not signed in or bad credentials (401)"},
	{ExitForbidden, "not allowed for the role (403)"},
	{ExitNotFound, "not found (404, 410)"},
	{ExitConflict, "conflict with the current state (409)"},
	{ExitRejected, "request rejected as wrong or impossible (400, 413, 416, 422)"},
	{ExitUnavailable, "server unavailable or rate limited (429, 503, 5xx)"},
	{ExitTaskFailed, "the task ended failed (--wait)"},
	{ExitTimeout, "the --wait timeout ran out; the task goes on"},
	{ExitCanceled, "interrupted or declined"},
	{ExitNotReady, "config ready: the change is blocked or superseded (waiting does not fix it)"},
}

// ExitError is an error that carries the exit code of the process.
type ExitError struct {
	Code int
	Err  error
	// Plain prints the message as it is, without the program prefix (a problem document in JSON mode).
	Plain bool
}

func (e *ExitError) Error() string { return e.Err.Error() }
func (e *ExitError) Unwrap() error { return e.Err }

func exitf(code int, format string, a ...any) error {
	return &ExitError{Code: code, Err: fmt.Errorf(format, a...)}
}

func usagef(format string, a ...any) error { return exitf(ExitUsage, format, a...) }

// codeOf maps an error to the exit code.
func codeOf(err error) int {
	if err == nil {
		return ExitOK
	}
	var ee *ExitError
	if errors.As(err, &ee) {
		return ee.Code
	}
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.ExitCode()
	}
	return ExitFailure
}
