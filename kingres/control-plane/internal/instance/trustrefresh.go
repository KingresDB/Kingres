// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// SameCIDRs reports whether two lists name the same networks, whatever the order
// and the repeats.
func SameCIDRs(a, b []string) bool {
	set := func(x []string) []string {
		seen := map[string]bool{}
		var out []string
		for _, c := range x {
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		}
		sort.Strings(out)
		return out
	}
	sa, sb := set(a), set(b)
	if len(sa) != len(sb) {
		return false
	}
	for i := range sa {
		if sa[i] != sb[i] {
			return false
		}
	}
	return true
}

// replaceNodeBlock replaces the node rules of a pg_hba.conf text (the block that
// NodeTrust.hbaLines renders) by the rules of the new trust. found is false when
// the old block is not in the text.
func replaceNodeBlock(text, oldLines, newLines string) (out string, found bool) {
	if oldLines == "" || !strings.Contains(text, oldLines) {
		return text, false
	}
	return strings.Replace(text, oldLines, newLines, 1), true
}

// ReplaceNodeTrust records next as the trust of instance id and rewrites the node
// rules in its pg_hba.conf (and in the rules kept behind a hold, if there are
// any), leaving every other rule as it is. It is for the refresh of the addresses
// of peers whose names did not change (design K21-C3): the peers of next are
// those of the recorded trust, only their networks differ. It reloads nothing;
// the caller does. It reports whether anything changed.
func (m *Manager) ReplaceNodeTrust(id int, next NodeTrust) (changed bool, err error) {
	old, err := m.Trust(id)
	if err != nil {
		return false, err
	}
	if err := next.Validate(); err != nil {
		return false, err
	}
	oldLines, newLines := old.hbaLines(), next.hbaLines()
	if oldLines == newLines {
		return false, nil
	}
	data, err := m.DataDir(id)
	if err != nil {
		return false, err
	}
	// The marker comes first: a kill after the file is written and before the reload (or before
	// the record) leaves it behind, and the next pass reloads.
	if err := m.SetHBAReloadPending(id, true); err != nil {
		return false, err
	}
	wrote, already := false, false
	for _, name := range []string{"pg_hba.conf", hbaBackupName} {
		p := filepath.Join(data, name)
		b, err := os.ReadFile(p) //nolint:gosec // fixed names below the manager root
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		text, found := replaceNodeBlock(string(b), oldLines, newLines)
		if !found {
			// A kill between the write of the file and the record leaves the new block in the
			// file and the old one in the record: that file is done, only the record is left.
			if newLines != "" && strings.Contains(string(b), newLines) {
				already = true
			}
			continue
		}
		if err := writeAtomic(p, []byte(text)); err != nil {
			return false, err
		}
		wrote = true
	}
	if !wrote && !already {
		_ = m.SetHBAReloadPending(id, false) // nothing was changed
		return false, fmt.Errorf("instance %d: pg_hba.conf does not hold the recorded node rules", id)
	}
	return true, m.SetTrust(id, next)
}

// HBAReloadPendingFile is the marker of an instance whose pg_hba.conf was rewritten and not yet
// reloaded; it lives with the record of the trust and survives a kill of kingresd.
const HBAReloadPendingFile = "hba-reload-pending"

// SetHBAReloadPending sets or clears the marker of instance id.
func (m *Manager) SetHBAReloadPending(id int, pending bool) error {
	dir, err := m.Dir(id)
	if err != nil {
		return err
	}
	p := filepath.Join(dir, HBAReloadPendingFile)
	if pending {
		return writeAtomic(p, []byte("1\n"))
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// HBAReloadPending reports whether instance id has a rewritten pg_hba.conf that was not reloaded.
func (m *Manager) HBAReloadPending(id int) bool {
	dir, err := m.Dir(id)
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(dir, HBAReloadPendingFile))
	return err == nil
}
