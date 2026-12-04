// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"errors"
	"os"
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
	return m.update(ctx, id, nil, f)
}

// UpdateOrCreateManaged is UpdateManaged for an instance that may have no recorded settings yet (one made before they were recorded): when the file is absent, f
// changes a copy of base instead, and the result is written, all under the same lock.
func (m *Manager) UpdateOrCreateManaged(ctx context.Context, id int, base ManagedSettings, f func(*ManagedSettings) error) error {
	return m.update(ctx, id, &base, f)
}

func (m *Manager) update(ctx context.Context, id int, base *ManagedSettings, f func(*ManagedSettings) error) error {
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
		if base == nil || !errors.Is(err, os.ErrNotExist) {
			return err
		}
		s = *base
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

// ModifyOrCreate is Modify for an instance that may have no recorded settings yet: base is what f starts from then (see UpdateOrCreateManaged).
func (m *Manager) ModifyOrCreate(id int, base ManagedSettings, f func(*ManagedSettings) error) error {
	return m.UpdateOrCreateManaged(context.Background(), id, base, f)
}

// changeSaved is the read-change-save of the recorded settings of an instance under the lock of its settings, for a writer that changes its own fields and
// renders nothing (the staged record, the WAL placement). The settings are read under the lock, so a field that another writer set meanwhile stays.
// afterRead is a test hook that runs between the read and the write.
func (m *Manager) changeSaved(id int, f func(*ManagedSettings) (save bool, err error)) error {
	data, err := m.DataDir(id)
	if err != nil {
		return err
	}
	l := settingsLock(data)
	l.Lock()
	defer l.Unlock()
	s, err := m.Settings(id)
	if err != nil {
		return err
	}
	save, err := f(&s)
	if err != nil || !save {
		return err
	}
	if h := afterSettingsRead; h != nil {
		h(id)
	}
	return m.saveSettings(id, s)
}

// afterSettingsRead is set by tests only: another writer's change between the read and the write of changeSaved. Under the lock it must be a writer that does not
// take the lock (a test that wants to prove the lock is needed removes the lock and sees the field lost).
var afterSettingsRead func(id int)
