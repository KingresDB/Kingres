// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restorepoint

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The commit barrier of kingres.create_restore_point is raised by several callers in the two releases, and kingres.internal_restore_barrier('on') does not wait for an existing
// barrier: two callers at once invalidate each other. The gate (design 11.2a, R-INT-3) puts one lock around every caller and caps the pause of the cluster per minute.

// Errors of the gate; neither holds anything.
var (
	// ErrGateBusy: another caller holds the barrier.
	ErrGateBusy = errors.New("another caller holds the commit barrier")
	// ErrGateCapped: the barrier was held for the whole of the cap in the last minute.
	ErrGateCapped = errors.New("the commit barrier was held for the whole of its allowance in the last minute")
)

// Gate admits one raiser of the barrier at a time.
type Gate interface {
	// Enter takes the lock and checks the cap. It returns at once with ErrGateBusy or ErrGateCapped. release lowers the gate and records how long the barrier was held.
	Enter(ctx context.Context, caller string, budget time.Duration) (release func(ctx context.Context, held time.Duration) error, err error)
}

// lockKey is the advisory lock of the gate: the hash of its name, so that no other part of kingresd takes the same number by chance.
const lockSQL = `SELECT pg_try_advisory_lock(hashtext('kingres_cp.lock_barrier'))`

// PgGate is the gate over the system database: the lock is held on a connection of its own until release.
type PgGate struct {
	// Connect opens a connection to the system database. It is closed by release.
	Connect func(ctx context.Context) (*pgx.Conn, error)
	// CapSeconds reads barrier.capSecondsPerMinute at every entry; an error stops the caller (an unreadable value never raises the barrier).
	CapSeconds func(ctx context.Context, c *pgx.Conn) (int, error)
	Now        func() time.Time
}

// Enter implements Gate.
func (g *PgGate) Enter(ctx context.Context, caller string, budget time.Duration) (func(context.Context, time.Duration) error, error) {
	c, err := g.Connect(ctx)
	if err != nil {
		return nil, fmt.Errorf("the gate of the commit barrier: %w", err)
	}
	closeConn := func() { _ = c.Close(context.WithoutCancel(ctx)) }
	var got bool
	if err := c.QueryRow(ctx, lockSQL).Scan(&got); err != nil {
		closeConn()
		return nil, fmt.Errorf("the gate of the commit barrier: %w", err)
	}
	if !got {
		closeConn()
		return nil, ErrGateBusy
	}
	unlock := func() {
		uctx := context.WithoutCancel(ctx)
		_, _ = c.Exec(uctx, `SELECT pg_advisory_unlock(hashtext('kingres_cp.lock_barrier'))`)
		closeConn()
	}
	capSecs, err := g.CapSeconds(ctx, c)
	if err != nil {
		unlock()
		return nil, fmt.Errorf("the allowance of the commit barrier cannot be read: %w", err)
	}
	var heldMs int64
	if err := c.QueryRow(ctx, `SELECT COALESCE(sum(held_ms), 0)::bigint FROM kingres_cp.backup_barrier_hold WHERE raised_at > now() - interval '60 seconds'`).Scan(&heldMs); err != nil {
		unlock()
		return nil, fmt.Errorf("the gate of the commit barrier: %w", err)
	}
	if heldMs >= int64(capSecs)*1000 {
		unlock()
		return nil, fmt.Errorf("%w: %d ms of %d s", ErrGateCapped, heldMs, capSecs)
	}
	raised := time.Now()
	if g.Now != nil {
		raised = g.Now()
	}
	return func(ctx context.Context, held time.Duration) error {
		defer unlock()
		ms := held.Milliseconds()
		if ms < 0 {
			ms = 0
		}
		if _, err := c.Exec(ctx, `INSERT INTO kingres_cp.backup_barrier_hold (caller, raised_at, held_ms) VALUES ($1, $2, $3)`, caller, raised, ms); err != nil {
			return err
		}
		_, err := c.Exec(ctx, `DELETE FROM kingres_cp.backup_barrier_hold WHERE raised_at < now() - interval '1 day'`)
		return err
	}, nil
}
