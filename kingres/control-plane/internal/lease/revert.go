// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import "context"

// Unpromoted is a directory whose role file says primary and which would start as a standby: a promotion that took the epoch and did not
// happen, or whose server ended before pg_promote (ADR 0091).
type Unpromoted struct {
	ID    int
	Group int32
}

// Reverter is what turning such a directory back into a standby needs of the server.
type Reverter interface {
	Unpromoted() []Unpromoted
	// Busy says that a promotion of the group is under way outside the lease manager (the bootstrap of the map group).
	Busy(group int32) bool
	// Lock takes the lock under which a promotion runs.
	Lock(ctx context.Context) (func(), error)
	Running(ctx context.Context, id int) (bool, error)
	Stop(ctx context.Context, id int) error
	StandbySignal(id int) bool
	MakeStandby(id int) error
	Start(ctx context.Context, id int) error
}

// RevertUnpromoted ends the state on its own: when no promotion is under way (no adoption of the group, no bootstrap), the instance is
// stopped first, so that a pg_promote that is still running cannot finish after the look; if the directory still has standby.signal then,
// its role file says standby again. A failover that goes on later takes the role anew.
func (m *Manager) RevertUnpromoted(ctx context.Context, r Reverter) {
	for _, u := range r.Unpromoted() {
		if err := m.revertOne(ctx, r, u); err != nil {
			m.c.Log.Warn("a directory whose promotion did not happen could not be made a standby again", "instance", u.ID, "group", u.Group, "error", err)
		}
	}
}

func (m *Manager) revertOne(ctx context.Context, r Reverter, u Unpromoted) error {
	busy := func() bool { _, _, adopted := m.Adopted(u.Group); return adopted || r.Busy(u.Group) }
	if busy() {
		return nil
	}
	unlock, err := r.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if busy() {
		return nil
	}
	up, err := r.Running(ctx, u.ID)
	if err != nil {
		return err
	}
	if up {
		if err := r.Stop(ctx, u.ID); err != nil {
			return err
		}
	}
	if r.StandbySignal(u.ID) {
		if err := r.MakeStandby(u.ID); err != nil {
			return err
		}
		m.c.Log.Info("the promotion of this directory did not happen: it is a standby again", "instance", u.ID, "group", u.Group)
	}
	if up {
		return r.Start(ctx, u.ID)
	}
	return nil
}
