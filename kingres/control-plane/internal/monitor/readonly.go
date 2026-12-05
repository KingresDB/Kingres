// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package monitor

import (
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5/pgconn"
)

// IsReadOnly reports whether err is PostgreSQL's refusal of a write in a read-only transaction (SQLSTATE 25006). The
// service connection of a server whose home instance is a standby (it ran its group's primary before a switchover and runs
// no map primary) ends in a standby, which refuses every write; the schema of its system database is a copy.
func IsReadOnly(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "25006"
}

// readOnlyNote says once, not every round, that the system database of this server is read-only, and once more when it is
// writable again.
type readOnlyNote struct {
	said bool
	// local says that the alerts of the spell are kept in the local store.
	local bool
}

// note handles the result of a write to the system database. For a read-only refusal it logs at the first round only and
// returns true, so that the caller does not log the error again; for no error it ends the state; for any other error it
// returns false.
func (n *readOnlyNote) note(log *slog.Logger, err error) bool {
	switch {
	case err == nil:
		if n.said {
			n.said = false
			log.Info("the system database of this server is writable again; its alerts are stored there")
		}
		return false
	case IsReadOnly(err):
		if !n.said {
			n.said = true
			if n.local {
				log.Warn("the system database of this server is a standby (the home instance was demoted and this server runs no map group primary); its alerts are kept in the local alert store until the database is writable again", "error", err)
			} else {
				log.Warn("the system database of this server is a standby, so its alerts cannot be stored here until it is writable again (the home instance was demoted and this server runs no map group primary)", "error", err)
			}
		}
		return true
	}
	return false
}
