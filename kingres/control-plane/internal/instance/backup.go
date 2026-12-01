// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// BackupBlock is the WAL archiving of the backup feature in the managed file of one instance (design 9.1). The feature writes the four archive parameters through
// this typed field and no other way: the Configuration page and Extra still refuse them. There is no text of a user in the lines it renders: the helper and the data
// directory are plain absolute paths (checked here, whatever the caller passes), the instance id is an integer, the numbers are numbers, and %p is PostgreSQL's own.
type BackupBlock struct {
	// Instance is the instance directory id: the helper reads its state file by this id.
	Instance int
	// Helper is the absolute path of kingres-backup; DataDir, when set, the data directory of kingresd that holds the state files (the helper reads its default
	// otherwise).
	Helper, DataDir string
	// TimeoutSeconds is archive_timeout (0 = off, else 30 to 3600) and KeepDays wal_summary_keep_time (1 to 90 days).
	TimeoutSeconds, KeepDays int
	// Summarize is summarize_wal: true only for the instance whose role is primary (design 9.1a: a promoted standby must never wait for a summarizer).
	Summarize bool
	// Off marks a block that is kept only until the next restart of the instance after a switch-off (design 9.6: archive_mode is still always, so the helper must stay
	// named): nothing of the feature is active and the replication rule is not written.
	Off bool
}

var backupPath = regexp.MustCompile(`^/[A-Za-z0-9_./-]+$`)

// kv is one setting of the managed file.
type kv struct{ k, v string }

// backupSettings returns the lines of the block, or none when the block is nil.
func backupSettings(b *BackupBlock) ([]kv, error) {
	if b == nil {
		return nil, nil
	}
	switch {
	case b.Instance < 0:
		return nil, invalid("backup block: the instance id is negative")
	case !backupPath.MatchString(b.Helper) || strings.Contains(b.Helper, ".."):
		return nil, invalid("backup block: the helper is not a plain absolute path")
	case b.DataDir != "" && (!backupPath.MatchString(b.DataDir) || strings.Contains(b.DataDir, "..")):
		return nil, invalid("backup block: the data directory is not a plain absolute path")
	case b.TimeoutSeconds != 0 && (b.TimeoutSeconds < 30 || b.TimeoutSeconds > 3600):
		return nil, invalid("backup block: archive_timeout %d is not 0 or in 30..3600", b.TimeoutSeconds)
	case b.KeepDays < 1 || b.KeepDays > 90:
		return nil, invalid("backup block: wal_summary_keep_time %d days is not in 1..90", b.KeepDays)
	}
	cmd := b.Helper + " push --instance " + strconv.Itoa(b.Instance)
	if b.DataDir != "" {
		cmd += " --data-dir " + b.DataDir
	}
	cmd += " %p"
	sum := "off"
	if b.Summarize {
		sum = "on"
	}
	return []kv{{"archive_mode", "always"}, {"archive_command", cmd}, {"archive_timeout", strconv.Itoa(b.TimeoutSeconds) + "s"},
		{"wal_summary_keep_time", strconv.Itoa(b.KeepDays) + "d"}, {"summarize_wal", sum}}, nil
}

// backupAccessLine is the rule that lets the service role open the replication connection of pg_basebackup over the private socket. "all" does not match the
// pseudo-database "replication", so without this line no backup can be taken (design 9.1, K3).
var backupAccessLine = "local   replication  " + ServiceRole + "  scram-sha-256"

// withBackupAccessRule returns the rules with the backup line present (on) or absent (off), after the service role's own local line. It is idempotent.
func withBackupAccessRule(hba string, on bool) string {
	var out []string
	for _, l := range strings.Split(hba, "\n") {
		if l == backupAccessLine {
			continue
		}
		out = append(out, l)
		if on && l == "local   all  "+ServiceRole+"  scram-sha-256" {
			out = append(out, backupAccessLine)
		}
	}
	return strings.Join(out, "\n")
}

// settingsLocks serialise the read-modify-write of the managed settings of one instance, by data directory.
var settingsLocks sync.Map

func settingsLock(data string) *sync.Mutex {
	v, _ := settingsLocks.LoadOrStore(data, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// UpdateManaged reads the managed settings of an instance, lets f change them and writes them, all under the lock that every writer of the managed settings takes
// (WriteManaged takes it for its own write). A writer that reads the settings and writes them back later without UpdateManaged can lose a change that another writer
// made in between: backup.enable, the memory settings and the failover-slot task all use this one.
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

// SetBackupAccess puts the replication rule for the backup connection into pg_hba.conf of the instance, or takes it out, through the writer of the access rules
// that every other change uses (a held instance keeps its hold). The caller reloads the instance.
func (m *Manager) SetBackupAccess(id int, on bool) error {
	data, err := m.DataDir(id)
	if err != nil {
		return err
	}
	src := filepath.Join(data, hbaBackupName)
	if _, err := os.Stat(src); err != nil { // not held: the rules in force are the rules
		src = filepath.Join(data, "pg_hba.conf")
	}
	b, err := os.ReadFile(src) //nolint:gosec // below the data directory of a managed instance
	if err != nil {
		return fmt.Errorf("instance: reading the access rules: %w", err)
	}
	return writeRulesAt(data, withBackupAccessRule(string(b), on))
}

// Modify is UpdateManaged for a caller that has no context: it changes the fields it names and leaves every other field as another writer set it. It is the way to
// write the managed settings from outside this package: a caller that reads the settings, changes them and calls WriteManaged with its copy writes back what it
// read, and drops whatever another writer (the backup block, the memory settings of phase 20) wrote in between.
func (m *Manager) Modify(id int, f func(*ManagedSettings) error) error {
	return m.UpdateManaged(context.Background(), id, f)
}
