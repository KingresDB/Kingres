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

// RevertUnpromoted ends the state of a promotion that did not happen, on its own: a directory whose role file says primary and that still
// has standby.signal is made a standby again, and the holder adoption of a promotion that nobody works on any more is ended (the old primary
// is held for as long as it lives). Neither while a promotion is under way: an adoption that is still asked for, or a bootstrap (Busy), and
// the instance is stopped first, so that a pg_promote that is still running cannot finish after the look. An instance that turns out to be
// promoted keeps everything. A failover that goes on later adopts and takes the role anew.
func (m *Manager) RevertUnpromoted(ctx context.Context, r Reverter) {
	dirs := map[int32][]Unpromoted{}
	for _, u := range r.Unpromoted() {
		dirs[u.Group] = append(dirs[u.Group], u)
	}
	m.mu.Lock()
	for g, a := range m.adopted {
		if _, have := dirs[g]; !have && m.idleHolderLocked(a) {
			dirs[g] = nil
		}
	}
	m.mu.Unlock()
	for g, us := range dirs {
		if err := m.endPromotion(ctx, r, g, us); err != nil {
			m.c.Log.Warn("a promotion that did not happen could not be ended", "group", g, "error", err)
		}
	}
}

// EndHolder ends the holder adoption of a promotion that the failover gave up, in the same safe order. It says whether the adoption is gone:
// false while the promotion may still finish, or has finished.
func (m *Manager) EndHolder(ctx context.Context, r Reverter, group int32) (bool, error) {
	m.mu.Lock()
	a := m.adopted[group]
	if a == nil || a.attached || a.kind != AdoptHolder {
		m.mu.Unlock()
		return false, nil
	}
	a.abandoned = true
	m.mu.Unlock()
	var us []Unpromoted
	for _, u := range r.Unpromoted() {
		if u.Group == group {
			us = append(us, u)
		}
	}
	if err := m.endPromotion(ctx, r, group, us); err != nil {
		return false, err
	}
	_, _, still := m.Adopted(group)
	return !still, nil
}

// promotionUnderWay says whether the group is adopted for something that still goes on.
func (m *Manager) promotionUnderWay(r Reverter, group int32) bool {
	m.mu.Lock()
	a := m.adopted[group]
	under := a != nil && !m.idleHolderLocked(a)
	m.mu.Unlock()
	return under || r.Busy(group)
}

func (m *Manager) endPromotion(ctx context.Context, r Reverter, group int32, dirs []Unpromoted) error {
	if m.promotionUnderWay(r, group) {
		return nil
	}
	unlock, err := r.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if m.promotionUnderWay(r, group) {
		return nil
	}
	promoted := false
	for _, u := range dirs {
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
		} else {
			promoted = true
		}
		if up {
			if err := r.Start(ctx, u.ID); err != nil {
				return err
			}
		}
	}
	// A primary instance of the group here was promoted: its lease stays.
	if _, have := m.instance(group); have || promoted {
		return nil
	}
	m.mu.Lock()
	ended := false
	if a := m.adopted[group]; a != nil && m.idleHolderLocked(a) {
		delete(m.adopted, group)
		delete(m.groups, group)
		ended = true
	}
	m.mu.Unlock()
	if ended {
		m.c.Log.Info("the lease of a promotion that did not happen is not renewed any more", "group", group)
	}
	return nil
}
