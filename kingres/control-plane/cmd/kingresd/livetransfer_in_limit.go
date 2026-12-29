// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// The copy and the apply of an incoming transfer write as the requesting role, and on a cluster of several servers the router opens sessions of that role on the other
// servers. A CONNECTION LIMIT of the role can refuse them; the server says so only in its log when the statement does not come from a superuser.

// roleLimitError is a failure of an incoming transfer whose role has a CONNECTION LIMIT and could not open a session on a server.
type roleLimitError struct {
	role  string
	limit int
	err   error
}

func (e *roleLimitError) Error() string { return e.detail() + ": " + e.err.Error() }

func (e *roleLimitError) Unwrap() error { return e.err }

// detail is the state detail of the transfer.
func (e *roleLimitError) detail() string {
	return fmt.Sprintf("role_connection_limit: the role %s has CONNECTION LIMIT %d and a session of it on a server was refused; raise it (ALTER ROLE %s CONNECTION LIMIT -1) for the time of the transfer", e.role, e.limit, e.role)
}

// refusedConnection says whether the failure is that of opening a session on a server.
func refusedConnection(err error) bool {
	t := err.Error()
	return strings.Contains(t, "too many connections for role") || strings.Contains(t, "could not connect to node")
}

// roleLimit names the CONNECTION LIMIT of the role in a failure that it can be the cause of.
func (s liveInSteps) roleLimit(ctx context.Context, priv, role string, err error) error {
	var have *roleLimitError
	if err == nil || errors.As(err, &have) || !refusedConnection(err) {
		return err
	}
	c, cerr := s.o.IncomingServiceConn(context.WithoutCancel(ctx), priv)
	if cerr != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var limit int
	if c.QueryRow(context.WithoutCancel(ctx), `SELECT rolconnlimit FROM pg_catalog.pg_roles WHERE rolname = $1::pg_catalog.text::pg_catalog.name`, role).Scan(&limit) != nil || limit < 0 {
		return err
	}
	return &roleLimitError{role: role, limit: limit, err: err}
}
