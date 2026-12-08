// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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

// ErrNodeBlockUnterminated is the refusal for a pg_hba.conf with a begin marker of the node rules
// and no end marker (or a repeated or reversed one): the text between is not known to be ours, and
// rewriting it could drop a rule that a person wrote.
var ErrNodeBlockUnterminated = errors.New("pg_hba.conf has a begin marker of the node rules without a single end marker after it: not changed")

type blockState int

const (
	blockNone     blockState = iota // neither markers nor node rules: not a file this code knows
	blockSame                       // already as wanted
	blockReplaced                   // the text between the markers was replaced
	blockRepaired                   // no markers; stale managed lines were replaced by a marked block
)

// nodeRuleLine matches a line that hbaLines wrote.
var nodeRuleLine = regexp.MustCompile(`^hostssl\s+(all|replication)\s+all\s+\S+\s+cert\s+map=` + NodeMap + `\s*$`)

// rewriteNodeBlock puts block (the node rules with their markers) into text: between the
// markers when there are some, whatever is there; else in place of the managed lines of an older
// file that has no markers. It never removes a line that is not a managed one.
func rewriteNodeBlock(text, block string) (string, blockState, error) {
	lines := strings.SplitAfter(text, "\n")
	begin, end, nb, ne := -1, -1, 0, 0
	for i, l := range lines {
		switch t := strings.TrimRight(l, "\r\n"); {
		case strings.HasPrefix(t, "# kingres-nodes-begin"):
			nb++
			if begin < 0 {
				begin = i
			}
		case strings.HasPrefix(t, "# kingres-nodes-end"):
			ne++
			if end < 0 {
				end = i
			}
		}
	}
	if nb > 0 || ne > 0 {
		if nb != 1 || ne != 1 || begin < 0 || end < begin {
			return text, blockNone, ErrNodeBlockUnterminated
		}
		out := strings.Join(lines[:begin], "") + block + strings.Join(lines[end+1:], "")
		if out == text {
			return text, blockSame, nil
		}
		return out, blockReplaced, nil
	}
	var kept []string
	first := -1
	for _, l := range lines {
		if nodeRuleLine.MatchString(strings.TrimRight(l, "\r\n")) {
			if first < 0 {
				first = len(kept)
			}
			continue
		}
		kept = append(kept, l)
	}
	if first < 0 {
		return text, blockNone, nil
	}
	kept = append(kept[:first], append([]string{block}, kept[first:]...)...)
	return strings.Join(kept, ""), blockRepaired, nil
}

// ReplaceNodeTrust records next as the trust of instance id and rewrites the node
// rules in its pg_hba.conf (and in the rules kept behind a hold, if there are
// any), leaving every other rule as it is. It is for the refresh of the addresses
// of peers whose names did not change (design K21-C3): the peers of next are
// those of the recorded trust, only their networks differ. It reloads nothing;
// the caller does. It reports whether anything changed.
func (m *Manager) ReplaceNodeTrust(id int, next NodeTrust) (changed bool, err error) {
	data, err := m.DataDir(id)
	if err != nil {
		return false, err
	}
	// The whole read, change and write is one step against the other writers of the rules (a hold, a pushed set of rules, the switch-on of backup): none of them may
	// have its change overwritten by rules read before it, and the hold may not be written over. Nothing below takes the lock again.
	defer hbaLock(data)()
	old, err := m.Trust(id)
	if err != nil {
		return false, err
	}
	if err := next.Validate(); err != nil {
		return false, err
	}
	if old.hbaLines() == next.hbaLines() {
		return false, nil
	}
	// Every file is worked out before any is written, so that a refusal (a begin marker without
	// its end) leaves them all as they were.
	type edit struct {
		path, text string
		state      blockState
	}
	var edits []edit
	for _, name := range []string{"pg_hba.conf", hbaBackupName} {
		p := filepath.Join(data, name)
		b, err := os.ReadFile(p) //nolint:gosec // fixed names below the manager root
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		text, st, err := rewriteNodeBlock(string(b), next.hbaBlock())
		if err != nil {
			return false, fmt.Errorf("instance %d: %s: %w", id, name, err)
		}
		if st != blockNone {
			edits = append(edits, edit{p, text, st})
		}
	}
	if len(edits) == 0 {
		return false, fmt.Errorf("instance %d: pg_hba.conf has neither the markers of the node rules nor a node rule", id)
	}
	// The marker of a reload not yet made comes first: a kill after a file is written leaves it.
	if err := m.SetHBAReloadPending(id, true); err != nil {
		return false, err
	}
	for _, e := range edits {
		if e.state == blockRepaired {
			m.log.Warn("pg_hba.conf had stale node rules and no markers: they were replaced by a marked block", "instance", id, "file", filepath.Base(e.path))
		}
		if e.state == blockSame {
			continue // written by a process that was killed before it recorded the trust
		}
		if err := writeAtomic(e.path, []byte(e.text)); err != nil {
			return false, err
		}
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
