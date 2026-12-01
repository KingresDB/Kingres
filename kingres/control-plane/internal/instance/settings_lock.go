// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"sync"
)

// settingsLocks serialise the read-modify-write of the managed settings of one instance, by data directory.
var settingsLocks sync.Map

func settingsLock(data string) *sync.Mutex {
	v, _ := settingsLocks.LoadOrStore(data, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// UpdateManaged reads the managed settings of an instance, lets f change them and writes them, all under the lock that every writer of the managed settings takes
// (WriteManaged takes it for its own write). A writer that reads the settings and writes them back later without UpdateManaged can lose a change that another writer
// made in between.
func (m *Manager) UpdateManaged(ctx context.Context, id int, f func(*ManagedSettings) error) error {
	data, err := m.DataDir(id)
	if err != nil {
		return err
	}
	l := settingsLock(data)
	l.Lock()
	defer l.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	s, err := m.Settings(id)
	if err != nil {
		return err
	}
	if err := f(&s); err != nil {
		return err
	}
	return m.writeManagedLocked(id, s)
}

// Modify is UpdateManaged for a caller that has no context: it changes the fields it names and leaves every other field as another writer set it. It is the way to
// write the managed settings from outside this package: a caller that reads the settings, changes them and calls WriteManaged with its copy writes back what it
// read, and drops whatever another writer wrote in between.
func (m *Manager) Modify(id int, f func(*ManagedSettings) error) error {
	return m.UpdateManaged(context.Background(), id, f)
}
