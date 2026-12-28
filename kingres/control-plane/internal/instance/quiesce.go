// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// hbaBackupName is the file that holds the access rules of an instance while its writes are stopped for a planned switchover (design
// ha-phase5-part2.md, 5.2 S2): pg_hba.conf then holds only the hold rules, and the backup is what Unquiesce puts back. While it exists
// the backup, not pg_hba.conf, is the truth about the rules: whoever reads the rules to copy them reads the backup (rulesAt), and whoever
// writes new rules writes the backup and puts the hold rules over them (writeRulesAt) (F4-10).
const hbaBackupName = "pg_hba.conf.kingres-quiesced"

// HoldRules is the text of pg_hba.conf while an instance is quiesced: only the connections that a switchover needs are kept, the
// replication connections of the standbys and the connections of kingresd itself (its private socket and its loopback address). No client
// and no other node of the extension can open a new session.
func HoldRules(hba string) string { return holdRules(hba, false) }

// HoldRulesKeepingNodes is HoldRules for the instances that a cluster restore holds (design 13.2 step 7): the rules that let another node of the extension in
// with its certificate (hostssl, method cert, the map of the nodes) stay, because the map group promotes itself by reaching the primary of every other group
// (kingres.promote_node, the check of a minority), and those groups are held until the cluster is opened. A client has no certificate that the map of the nodes
// knows, so no client gets in.
func HoldRulesKeepingNodes(hba string) string { return holdRules(hba, true) }

func holdRules(hba string, keepNodes bool) string {
	var sb strings.Builder
	sb.WriteString("# Held by kingresd for a planned switchover: only replication and kingresd itself are let in.\n")
	for _, line := range strings.Split(hba, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		f := strings.Fields(t)
		if len(f) < 3 {
			continue
		}
		keep := false
		switch {
		case f[0] == "local":
			keep = true
		case isReplicationField(f[1]):
			keep = true
		case f[2] == ServiceRole && len(f) > 3 && (strings.HasPrefix(f[3], "127.0.0.1/") || strings.HasPrefix(f[3], "::1/")):
			keep = true
		case keepNodes && isNodeCertRule(f):
			keep = true
		}
		if keep {
			sb.WriteString(line)
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

// isNodeCertRule says that a rule lets the other nodes in with their certificates: hostssl, any database, method cert, the map of the nodes.
func isNodeCertRule(f []string) bool {
	return f[0] == "hostssl" && len(f) >= 6 && f[1] == "all" && f[4] == "cert" && f[5] == "map=kingres_nodes"
}

// isReplicationField says that the database field of a rule is the replication keyword (alone or in a comma list), not a database whose
// name merely contains it.
func isReplicationField(db string) bool {
	for _, d := range strings.Split(db, ",") {
		if strings.TrimSpace(d) == "replication" {
			return true
		}
	}
	return false
}

// rulesAt reads the access rules in force of the data directory: the backup while the directory is held, pg_hba.conf otherwise.
func rulesAt(data string) ([]byte, error) {
	if b, err := os.ReadFile(filepath.Join(data, hbaBackupName)); err == nil { //nolint:gosec // a fixed name below the manager root
		return b, nil
	}
	return os.ReadFile(filepath.Join(data, "pg_hba.conf")) //nolint:gosec // a fixed name below the manager root
}

// writeRulesAt writes the access rules of the data directory: pg_hba.conf, or, while the directory is held, the backup (the rules to put
// back) with the hold rules over them.
func writeRulesAt(data, text string) error {
	hba := filepath.Join(data, "pg_hba.conf")
	backup := filepath.Join(data, hbaBackupName)
	if _, err := os.Stat(backup); err == nil {
		if err := writeAtomic(backup, []byte(text)); err != nil {
			return err
		}
		// a hold that keeps the other nodes in (the restored instances of a cluster restore) keeps them in when the rules are written again
		keep := false
		if cur, err := os.ReadFile(hba); err == nil { //nolint:gosec // a fixed name below the manager root
			for _, line := range strings.Split(string(cur), "\n") {
				if f := strings.Fields(line); len(f) >= 6 && isNodeCertRule(f) {
					keep = true
				}
			}
		}
		return writeAtomic(hba, []byte(holdRules(text, keep)))
	}
	return writeAtomic(hba, []byte(text))
}

// dropHold removes the backup of a directory that is not a primary (any more): the rebuild of an old primary wrote the rules it needs, and
// the rules of the primary that was held must not be put over them.
func dropHold(data string) {
	_ = os.Remove(filepath.Join(data, hbaBackupName))
}

// endCopiedHold ends the hold in a directory that was just copied from a primary (a base backup or pg_rewind copies every file, the backup of the rules
// included): the copy gets the rules in force of the primary and is not held. A backup that stayed would be put over the rules of this instance after its
// promotion, without the rule that lets kingresd in, and would make a later hold do nothing.
func endCopiedHold(data string) error {
	_, err := putRulesBack(data)
	return err
}

// Quiesce replaces the access rules of the instance by the hold rules and reloads it; the rules in force are kept for Unquiesce. It is
// idempotent: a second call leaves the first backup alone.
func (m *Manager) Quiesce(ctx context.Context, id int) error { return m.quiesce(ctx, id, false) }

// QuiesceKeepingNodes is Quiesce with HoldRulesKeepingNodes: the hold of an instance that a cluster restore has restored.
func (m *Manager) QuiesceKeepingNodes(ctx context.Context, id int) error {
	return m.quiesce(ctx, id, true)
}

func (m *Manager) quiesce(ctx context.Context, id int, keepNodes bool) error {
	data, err := m.DataDir(id)
	if err != nil {
		return err
	}
	if err := m.holdLocked(data, keepNodes); err != nil {
		return err
	}
	// The reload is made after the lock is let go: the rules are on disk, and the reload of a writer that comes in between reads the files as they are then.
	if up, _ := m.Running(ctx, id); up {
		return m.Reload(ctx, id)
	}
	return nil
}

// holdLocked writes the hold under the lock of the rules.
func (m *Manager) holdLocked(data string, keepNodes bool) error {
	defer hbaLock(data)()
	hba := filepath.Join(data, "pg_hba.conf")
	backup := filepath.Join(data, hbaBackupName)
	if _, err := os.Stat(backup); errors.Is(err, os.ErrNotExist) {
		cur, rerr := os.ReadFile(hba)
		if rerr != nil {
			return rerr
		}
		if err := writeAtomic(backup, cur); err != nil {
			return err
		}
		if err := writeAtomic(hba, []byte(holdRules(string(cur), keepNodes))); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return nil
}

// Unquiesce puts the access rules back and reloads the instance when it runs. Nothing to put back is not an error.
func (m *Manager) Unquiesce(ctx context.Context, id int) error {
	data, err := m.DataDir(id)
	if err != nil {
		return err
	}
	restored, err := m.unholdLocked(id, data)
	if err != nil || !restored {
		return err
	}
	// reloaded after the lock is let go (see quiesce)
	if up, _ := m.Running(ctx, id); up {
		return m.Reload(ctx, id)
	}
	return nil
}

// unholdLocked puts the rules back under the lock of the rules; it reports whether the rules of a primary were put back.
func (m *Manager) unholdLocked(id int, data string) (bool, error) {
	defer hbaLock(data)()
	backup := filepath.Join(data, hbaBackupName)
	cur, err := os.ReadFile(backup)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !m.IsWritable(id) {
		// The instance is a standby now (the old primary of a switchover, rebuilt as a copy of the new primary): the rules of the
		// primary that was held are not put over the ones the rebuild wrote.
		dropHold(data)
		return false, nil
	}
	// A backup that came with the copy of a held primary lacks the rule that lets kingresd into a copy.
	if err := writeAtomic(filepath.Join(data, "pg_hba.conf"), []byte(withStandbyAccessRule(string(cur), m.IsCopy(id)))); err != nil {
		return false, err
	}
	if err := os.Remove(backup); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return true, nil
}

// Quiesced says that the instance holds the hold rules.
func (m *Manager) Quiesced(id int) bool {
	data, err := m.DataDir(id)
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(data, hbaBackupName))
	return err == nil
}

// RestoreHeldRules puts the access rules of a primary back in the instance directory dir while nothing serves it: the operator's commands
// that end the hold of a primary do it, because no switchover is left that would. It reports whether there was anything to put back. The
// instance reads the rules when it starts.
func RestoreHeldRules(dir string) (bool, error) {
	return putRulesBack(filepath.Join(dir, "pgdata"))
}

// putRulesBack puts the backup of the rules back in place of the hold rules; it reports whether there was one.
func putRulesBack(data string) (bool, error) {
	defer hbaLock(data)()
	backup := filepath.Join(data, hbaBackupName)
	cur, err := os.ReadFile(backup) //nolint:gosec // fixed names below the instance directory
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := writeAtomic(filepath.Join(data, "pg_hba.conf"), cur); err != nil {
		return false, err
	}
	if err := os.Remove(backup); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return true, nil
}
