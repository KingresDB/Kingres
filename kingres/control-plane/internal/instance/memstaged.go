// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// The staged memory change of phase 20 (design section 13, "The apply"). A staged record is a memory change that an advice or a profile
// change wrote beside the settings in force: it writes no configuration file, sends no reload and no signal, so a running instance, and an
// instance that starts for any reason other than a restart an administrator asked for, keeps the values in force. The restart that an
// administrator starts folds the record into the managed settings (RestartAdoptStaged); if the instance does not start with the new values the
// settings in force before are restored and the instance is started again.

// MemoryState is the memory part of the managed settings: what a staged record replaces and what a rollback restores.
type MemoryState struct {
	MemoryMegabytes int
	MemoryShareMB   int           `json:",omitempty"`
	Profile         Profile       `json:",omitempty"`
	Custom          *CustomRatios `json:",omitempty"`
	// Extra holds the setup's own lines for the memory settings (shared_buffers, effective_cache_size, maintenance_work_mem, work_mem), which
	// a fold removes.
	Extra map[string]string `json:",omitempty"`
}

// StagedMemory is the staged record of one instance.
type StagedMemory struct {
	MemoryState
	Previous MemoryState
	StagedAt time.Time
	TaskID   int64  `json:",omitempty"`
	Revision string `json:",omitempty"`
}

// MemoryKeys are the settings a memory change touches; the setup wrote the first three into Extra.
var MemoryKeys = []string{"shared_buffers", "effective_cache_size", "maintenance_work_mem", "work_mem"}

// StateOf returns the memory state in force of s.
func StateOf(s ManagedSettings) MemoryState {
	st := MemoryState{MemoryMegabytes: s.MemoryMegabytes, MemoryShareMB: s.MemoryShareMB, Profile: s.Profile, Custom: s.Custom}
	for _, k := range MemoryKeys {
		if v, ok := s.Extra[k]; ok {
			if st.Extra == nil {
				st.Extra = map[string]string{}
			}
			st.Extra[k] = v
		}
	}
	return st
}

// DerivedMemory is the four derived settings of an instance: from its share when it has one, else from the quota of its server.
func DerivedMemory(s ManagedSettings) (MemoryValues, error) {
	m := s.MemoryShareMB
	if m <= 0 {
		m = s.MemoryMegabytes
	}
	return MemoryPlan(MemoryInput{ShareMB: m, Profile: s.Profile, Custom: s.Custom, MaxConnections: s.MaxConnections})
}

// Shares says whether the instance divides its server's memory (a share is set).
func (s ManagedSettings) Shares() bool { return s.MemoryShareMB > 0 }

// MemoryTouched says whether the phase has touched the memory of the instance: a share, a staged change, or a profile other than balanced.
func (s ManagedSettings) MemoryTouched() bool {
	return s.Shares() || s.Staged != nil || (s.Profile != "" && s.Profile != ProfileBalanced)
}

// Fold applies the staged record: the managed settings of the instance after the restart that takes it up. ok is false when nothing is staged.
func (s ManagedSettings) Fold() (next ManagedSettings, ok bool) {
	if s.Staged == nil {
		return s, false
	}
	next = s
	next.MemoryMegabytes = s.Staged.MemoryMegabytes
	next.MemoryShareMB = s.Staged.MemoryShareMB
	next.Profile = s.Staged.Profile
	next.Custom = s.Staged.Custom
	next.Extra = map[string]string{}
	for k, v := range s.Extra {
		next.Extra[k] = v
	}
	for _, k := range MemoryKeys {
		delete(next.Extra, k) // the derived values replace the lines the setup wrote
	}
	for k, v := range s.Staged.Extra {
		next.Extra[k] = v
	}
	next.Staged = nil
	return next, true
}

// Unstaged returns s without its staged record (what a rollback and a revert leave).
func (s ManagedSettings) Unstaged() ManagedSettings {
	s.Staged = nil
	return s
}

// MemoryChange is one setting that a staged record changes.
type MemoryChange struct {
	Setting string
	Current string
	Staged  string
}

// StagedChanges lists the settings whose value a staged record changes, in the order of MemoryKeys.
func StagedChanges(s ManagedSettings) []MemoryChange {
	if s.Staged == nil {
		return nil
	}
	cur, err := effectiveMemory(s)
	if err != nil {
		return nil
	}
	nxt, _ := s.Fold()
	after, err := effectiveMemory(nxt)
	if err != nil {
		return nil
	}
	var out []MemoryChange
	for _, k := range MemoryKeys {
		if cur[k] != after[k] {
			out = append(out, MemoryChange{k, cur[k], after[k]})
		}
	}
	return out
}

// EffectiveMemory is what the settings of s give each memory key (a line of Extra beats the derived value, as RenderManaged writes it).
func EffectiveMemory(s ManagedSettings) (map[string]string, error) { return effectiveMemory(s) }

func effectiveMemory(s ManagedSettings) (map[string]string, error) {
	out := map[string]string{}
	if s.MemoryMegabytes > 0 {
		v, err := DerivedMemory(s)
		if err != nil {
			return nil, err
		}
		for k, x := range v.Settings() {
			out[k] = x
		}
	}
	for _, k := range MemoryKeys {
		if v, ok := s.Extra[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

// Stage writes the staged record of the instance (a second stage replaces the record, keeping the memory state in force as Previous) and
// touches nothing else: no configuration file, no signal. It reads and writes under the lock of the settings of the instance.
func (m *Manager) Stage(id int, st MemoryState, taskID int64, revision string, now time.Time) error {
	return m.changeSaved(id, func(cur *ManagedSettings) (bool, error) {
		cur.Staged = &StagedMemory{MemoryState: st, Previous: StateOf(*cur), StagedAt: now.UTC(), TaskID: taskID, Revision: revision}
		next, _ := cur.Fold()
		if _, err := effectiveMemory(next); err != nil {
			return false, fmt.Errorf("instance: the staged memory does not plan: %w", err)
		}
		return true, nil
	})
}

// Unstage removes the staged record of the instance; it reports whether there was one.
func (m *Manager) Unstage(id int) (bool, error) {
	had := false
	err := m.changeSaved(id, func(cur *ManagedSettings) (bool, error) {
		if cur.Staged == nil {
			return false, nil
		}
		had = true
		*cur = cur.Unstaged()
		return true, nil
	})
	return had, err
}

// restoreMemory puts the memory fields of before into s and leaves every other field of s as it is now (the rollback of a staged change must not write back
// a whole earlier copy: another writer may have changed the standby fields, the port or the WAL placement meanwhile).
func restoreMemory(s *ManagedSettings, before ManagedSettings) {
	s.MemoryMegabytes = before.MemoryMegabytes
	s.MemoryShareMB = before.MemoryShareMB
	s.Profile = before.Profile
	s.Custom = before.Custom
	extra := map[string]string{}
	for k, v := range s.Extra {
		extra[k] = v
	}
	for _, k := range MemoryKeys {
		delete(extra, k)
		if v, ok := before.Extra[k]; ok {
			extra[k] = v
		}
	}
	s.Extra = extra
	s.Staged = nil
}

// RestartResult says what a restart that adopts a staged record did.
type RestartResult struct {
	Adopted    bool // the staged record was folded into the managed settings before the start
	RolledBack bool // the instance did not start with the new values, the settings in force before were restored and it started again
}

// ErrStagedRolledBack is the error of a restart whose instance started only after the rollback of the staged memory change.
var ErrStagedRolledBack = errors.New("instance: the staged memory change was rolled back")

// RestartAdoptStaged is Restart for the three restarts that an administrator starts (config.restart, the restart of an instance, the restart of
// a preload change): with the instance stopped and under its lifecycle lock it folds a staged memory record into the managed settings, renders the
// configuration and starts. If the instance does not start with the new values, the settings in force before are restored, rendered again and the
// instance is started once more; the result then says RolledBack, the error is nil and the staged record is gone (it failed, so a later restart
// does not try it again). Every other start leaves the record pending.
func (m *Manager) RestartAdoptStaged(ctx context.Context, id int) (RestartResult, error) {
	var res RestartResult
	if err := m.moveGuard(ctx, id, opStop); err != nil {
		return res, err
	}
	err := m.restart(ctx, id, func() (func(error) error, error) {
		data, err := m.DataDir(id)
		if err != nil {
			return nil, err
		}
		// The fold and its write are made on the settings as they are when the lock is taken; the rollback re-reads them and puts back only the memory
		// fields, so a change that another writer made while the instance was starting stays.
		l := settingsLock(data)
		l.Lock()
		defer l.Unlock()
		cur, err := m.Settings(id)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, nil // no recorded settings: nothing can be staged
			}
			return nil, err
		}
		next, ok := cur.Fold()
		if !ok {
			return nil, nil
		}
		if err := m.writeManagedLocked(id, next); err != nil {
			return nil, err
		}
		res.Adopted = true
		return func(startErr error) error { return m.rollbackStaged(id, cur, startErr) }, nil
	})
	if errors.Is(err, ErrStagedRolledBack) {
		res.RolledBack = true
		err = nil
	}
	return res, err
}

// MemoryOverrides names the memory settings that the override file of the instance (the Configuration page) pins; an override wins over a derived
// value (K5), so an advice would change nothing for them.
func (m *Manager) MemoryOverrides(id int) []string {
	data, err := m.DataDir(id)
	if err != nil {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(data, ConfigFileName)) //nolint:gosec // fixed name below the data directory
	if err != nil {
		return nil
	}
	return memoryOverridesIn(string(b))
}

func memoryOverridesIn(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name := line
		if i := strings.IndexAny(line, "= \t"); i > 0 {
			name = line[:i]
		}
		name = strings.ToLower(strings.Trim(name, `"'`))
		for _, k := range MemoryKeys {
			if name == k && !slices.Contains(out, k) {
				out = append(out, k)
			}
		}
	}
	sort.Strings(out)
	return out
}

// RolledBackError is the error that a restart reports for an instance that did not start with the staged memory values and runs again with the values
// that were in force (the code memory_change_rolled_back of the design).
func RolledBackError(id int) error {
	return fmt.Errorf("memory_change_rolled_back: instance %d did not start with the staged memory values; the values in force were put back and the instance runs again", id)
}

// rollbackStaged puts the memory settings in force before a failed adoption back, on the settings as they are now and under their lock (never an earlier copy
// of the whole record), renders them, and joins the error of the failed start with any error of the write.
func (m *Manager) rollbackStaged(id int, before ManagedSettings, startErr error) error {
	data, err := m.DataDir(id)
	if err == nil {
		l := settingsLock(data)
		l.Lock()
		defer l.Unlock()
		var now ManagedSettings
		if now, err = m.Settings(id); err == nil {
			restoreMemory(&now, before)
			if h := afterSettingsRead; h != nil {
				h(id)
			}
			err = m.writeManagedLocked(id, now)
		}
	}
	if err != nil {
		return errors.Join(startErr, err)
	}
	return nil
}
