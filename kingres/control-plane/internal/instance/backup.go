// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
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
	// Off marks a block that is kept only until the next restart of the instance after a switch-off (design 9.6: the running instance has archive_mode always, so the helper must
	// stay named): nothing of the feature is active and the replication rule is not written. It renders archive_mode off, which PostgreSQL reports as waiting for a restart, and the
	// restart of the instance removes the block.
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
	mode := "always"
	if b.Off {
		// switched off: the running instance still archives (archive_mode is read at a start), so the command stays and the helper lets every segment go (the journal counts them);
		// the file says off, so PostgreSQL reports archive_mode as waiting for a restart and the restart takes it out (Manager.restart drops the block)
		mode = "off"
	}
	return []kv{{"archive_mode", mode}, {"archive_command", cmd}, {"archive_timeout", strconv.Itoa(b.TimeoutSeconds) + "s"},
		{"wal_summary_keep_time", strconv.Itoa(b.KeepDays) + "d"}, {"summarize_wal", sum}}, nil
}

// backupAccessLine is the rule that lets the service role open the replication connection of pg_basebackup over the private socket. "all" does not match the
// pseudo-database "replication", so without this line no backup can be taken (design 9.1, K3).
var backupAccessLine = "local   replication  " + ServiceRole + "  scram-sha-256"

// copyBackupAccessLine is the same rule for an instance that is a copy of another server's data (a standby, or a promoted standby): its service password is the
// password of the server it was copied from, not this server's, so kingresd reaches it by peer authentication (StandbyIdentMap), also for the replication connection.
var copyBackupAccessLine = "local   replication  " + ServiceRole + "  peer map=" + StandbyIdentMap

// withBackupAccessRule returns the rules with the backup line present (on) or absent (off), after the service role's own local line. It is idempotent. A copy gets
// the peer line (after its own peer line for the service role), a primary the scram line; the other kind of line is taken out, because a copy carries the scram line of the
// server it was made from and a standby that is promoted keeps what it had.
func withBackupAccessRule(hba string, on, isCopy bool) string {
	own, anchor := backupAccessLine, "local   all  "+ServiceRole+"  scram-sha-256"
	if isCopy {
		own, anchor = copyBackupAccessLine, "local   all  "+ServiceRole+"  peer map="+StandbyIdentMap
	}
	var out []string
	placed := false
	for _, l := range strings.Split(hba, "\n") {
		if l == backupAccessLine || l == copyBackupAccessLine {
			continue
		}
		out = append(out, l)
		if on && !placed && l == anchor {
			out = append(out, own)
			placed = true
		}
	}
	return strings.Join(out, "\n")
}

// SetBackupAccess puts the replication rule for the backup connection into pg_hba.conf of the instance, or takes it out, through the writer of the access rules
// that every other change uses (a held instance keeps its hold). The caller reloads the instance.
func (m *Manager) SetBackupAccess(id int, on bool) error {
	data, err := m.DataDir(id)
	if err != nil {
		return err
	}
	defer hbaLock(data)()
	src := filepath.Join(data, hbaBackupName)
	if _, err := os.Stat(src); err != nil { // not held: the rules in force are the rules
		src = filepath.Join(data, "pg_hba.conf")
	}
	b, err := os.ReadFile(src) //nolint:gosec // below the data directory of a managed instance
	if err != nil {
		return fmt.Errorf("instance: reading the access rules: %w", err)
	}
	return writeRulesAt(data, withBackupAccessRule(string(b), on, m.IsCopy(id)))
}

// dropEndedBackupBlock removes the block of a switched-off backup (Off) from the managed settings, and leaves a live one alone.
func dropEndedBackupBlock(s *ManagedSettings) error {
	if s.Backup != nil && s.Backup.Off {
		s.Backup = nil
	}
	return nil
}
