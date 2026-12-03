// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package membership

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

type stateOnly struct{}

func (stateOnly) Error() string    { return "state only" }
func (stateOnly) SQLState() string { return "KS001" }

func TestCleanPGKeepsTheMessageOfPostgreSQL(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"a PostgreSQL error with a message", &pgconn.PgError{Code: "KS001", Message: "the catalog of this node (term 0) is older than the sender's (term 1)"},
			"SQLSTATE KS001: the catalog of this node (term 0) is older than the sender's (term 1)"},
		{"the same, wrapped", fmt.Errorf("outer: %w", &pgconn.PgError{Code: "42501", Message: "permission denied"}), "SQLSTATE 42501: permission denied"},
		{"a PostgreSQL error without a message", &pgconn.PgError{Code: "XX000"}, "SQLSTATE XX000"},
		{"an error that only has a SQLState method", stateOnly{}, "SQLSTATE KS001"},
		{"an error without a state", errors.New("connection reset"), "the statement failed"},
	} {
		if got := cleanPG(c.err).Error(); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
