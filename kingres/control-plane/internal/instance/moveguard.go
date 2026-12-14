// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walmove"
)

// The guard of the instances under a move of their WAL (phase 20, design section 17): while an instance has a wal-move.json in a phase before done, the
// operations of the manager on it are limited, except the move's own steps and the local recovery (they carry WithMoveStep in their context).
//
//   - never refused: the stop of the shutdown of the service (StopForShutdown) and the fence of the lease manager (StopImmediate); they do not pass here.
//   - before the point of no return: every start, restart, stop by request, rebuild, rewind and removal is refused.
//   - after the point of no return (starting, started, cleanup): only a rebuild, a rewind and a removal are refused; a start is allowed, and the start of
//     a primary goes through the lease manager's path, which the guard lets pass.
//
// A move that the local recovery has ended (Ended is set) refuses nothing.

// ErrWalMoveInProgress means the WAL of the instance is being moved (the problem code wal_move_in_progress).
var ErrWalMoveInProgress = errors.New("instance: the WAL of the instance is being moved")

type moveOp int

const (
	opStart moveOp = iota
	opStop
	opRebuild
	opRemove
)

type moveStepKey struct{}

// WithMoveStep marks a context as the one of a step of the move itself (or of the local recovery): the guard lets it pass.
func WithMoveStep(ctx context.Context) context.Context {
	return context.WithValue(ctx, moveStepKey{}, true)
}

// MovePaths are the places of the move of instance id.
func (m *Manager) MovePaths(id int) (walmove.Paths, error) {
	dir, err := m.Dir(id)
	if err != nil {
		return walmove.Paths{}, err
	}
	return walmove.Paths{Dir: dir, Data: filepath.Join(dir, "pgdata")}, nil
}

// MoveState returns the state of the move of the instance; ok is false when it has none.
func (m *Manager) MoveState(id int) (walmove.State, bool, error) {
	p, err := m.MovePaths(id)
	if err != nil {
		return walmove.State{}, false, err
	}
	return walmove.Load(p)
}

// UnderMove says that the WAL of the instance is being moved: its state file names a move that has not ended. A state file that cannot be read counts as
// a move, as it does for the guard. The plans of config.restart and standby.reconcile skip such an instance and say so.
func (m *Manager) UnderMove(id int) bool {
	st, ok, err := m.MoveState(id)
	if err != nil {
		return true
	}
	return ok && st.Ended == "" && st.Phase != walmove.Done
}

func (m *Manager) moveGuard(ctx context.Context, id int, op moveOp) error {
	if ctx != nil && ctx.Value(moveStepKey{}) != nil {
		return nil
	}
	st, ok, err := m.MoveState(id)
	if err != nil {
		// A state file that cannot be read says a move is under way that nobody can describe: nothing touches the instance (the local recovery reads
		// it again and says needsOperator).
		return fmt.Errorf("%w: %v", ErrWalMoveInProgress, err)
	}
	if !ok || st.Ended != "" || st.Phase == walmove.Done {
		return nil
	}
	past := st.Phase.PastNoReturn()
	switch op {
	case opStart, opStop:
		if past {
			return nil
		}
	}
	return fmt.Errorf("%w: instance %d, phase %s", ErrWalMoveInProgress, id, st.Phase)
}

// SetWalPlacement writes the WalRoot and WalToken of the local settings of an instance (the writer of the move: it changes only these two fields; an empty
// root puts the instance back to no WAL root). The cluster and server stay.
func (m *Manager) SetWalPlacement(id int, root, token string) error {
	return m.changeSaved(id, func(s *ManagedSettings) (bool, error) {
		s.WalRoot, s.WalToken = root, token
		if root == "" {
			s.WalCluster, s.WalServer, s.WalDevice = "", "", ""
		}
		return true, nil
	})
}

// SetWalDevice writes the WalDevice of the local settings (the writer of the end of a move or of the setup; it changes only this field).
func (m *Manager) SetWalDevice(id int, device string) error {
	return m.changeSaved(id, func(s *ManagedSettings) (bool, error) {
		s.WalDevice = device
		return true, nil
	})
}

// SetWalCluster writes the cluster and server ids the root markers name, for an instance whose WAL a move brings into the root (a writer of those two
// fields only).
func (m *Manager) SetWalCluster(id int, cluster, server string) error {
	return m.changeSaved(id, func(s *ManagedSettings) (bool, error) {
		s.WalCluster, s.WalServer = cluster, server
		return true, nil
	})
}

// PrepareWalTarget makes the instance directory below the root for a move (its marker and a new token) and returns it with the token. The root marker is
// verified first, so that a device that is not mounted gets nothing; a leftover directory of another instance is refused and never deleted. The settings
// are not changed here: the move writes them at its own phase (SetWalPlacement).
func (m *Manager) PrepareWalTarget(id int, cluster, server string) (target, token string, err error) {
	s := ManagedSettings{WalRoot: m.WalRootDir(), WalCluster: cluster, WalServer: server}
	waldir, err := m.prepareWal(id, &s)
	if err != nil {
		return "", "", err
	}
	return filepath.Dir(waldir), s.WalToken, nil
}

// ErrStopWaitExceeded says that a shutdown that StopForMove requested still runs after the time it was allowed to wait; the shutdown goes on by itself.
var ErrStopWaitExceeded = errors.New("instance: the shutdown is not finished")

// StopForMove is the stop of the move: a fast shutdown that is requested and then waited for without giving up while the postmaster runs, up to wait. An
// instance that is not stopped within wait is not reported as stopped: the shutdown goes on by itself and the caller pauses. The instance's lifecycle lock is
// held for the whole stop. It does not set the mark of the stop of the service.
func (m *Manager) StopForMove(ctx context.Context, id int, wait time.Duration) error {
	m.clearCrash(id)
	unlock, err := m.lifecycle(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	up, err := m.Running(ctx, id)
	if err != nil || !up {
		return err
	}
	data, _ := m.DataDir(id)
	if out, err := m.run(ctx, "pg_ctl", "stop", "-D", data, "-m", "fast", "-W"); err != nil {
		if up, rerr := m.Running(ctx, id); rerr == nil && !up {
			return nil
		}
		return fmt.Errorf("instance: pg_ctl stop: %w: %s", err, out)
	}
	deadline := time.Now().Add(wait)
	for {
		up, err := m.Running(ctx, id)
		if err != nil {
			return err
		}
		if !up {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: it did not shut down within %s", ErrStopWaitExceeded, wait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// SetMarkerWalPath writes WalPath of the marker of the instance (the end of a move; a writer of this one field).
func (m *Manager) SetMarkerWalPath(id int, path string) error {
	mk, err := m.Managed(id)
	if err != nil {
		return err
	}
	mk.WalPath = path
	dir, _ := m.Dir(id)
	b, _ := json.Marshal(mk)
	return writeAtomic(filepath.Join(dir, MarkerName), b)
}
