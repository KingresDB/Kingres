// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DoorStamp names what a proof that instance id refuses the private database db was made against: the postmaster (its process and its start time) and the
// pg_hba.conf it has (time of the last write, size and content). A proof holds while the stamp stays the same: the postmaster reads the file only when it starts
// or reloads, and every write of kingresd gives the file a new time. ok is false, and no proof may be kept, when the file does not hold the two lines that shut
// the database (the postmaster can still have them from before while a reload of this file would open it), or when the file or the lock file cannot be read.
func (m *Manager) DoorStamp(id int, db string) (stamp string, ok bool) {
	data, err := m.DataDir(id)
	if err != nil {
		return "", false
	}
	shut := TransferRules{Rules: []TransferRule{{Database: db, Reject: true, Closed: true}}}.closedLines()
	if shut == "" {
		return "", false
	}
	path := filepath.Join(data, "pg_hba.conf")
	st, err := os.Stat(path)
	if err != nil {
		return "", false
	}
	text, err := os.ReadFile(path) //nolint:gosec // fixed name below the manager root
	if err != nil || !strings.Contains(string(text), shut) {
		return "", false
	}
	lock, err := os.ReadFile(filepath.Join(data, "postmaster.pid")) //nolint:gosec // fixed name below the manager root
	if err != nil {
		return "", false
	}
	// the lines of postmaster.pid: the process, the data directory, the start time, then what can change while it runs
	l := strings.Split(string(lock), "\n")
	if len(l) < 3 || strings.TrimSpace(l[0]) == "" || strings.TrimSpace(l[2]) == "" {
		return "", false
	}
	return fmt.Sprintf("%s/%s/%d/%d/%x", strings.TrimSpace(l[0]), strings.TrimSpace(l[2]), st.ModTime().UnixNano(), st.Size(), sha256.Sum256(text)), true
}

// rulesUnchanged says whether pg_hba.conf of the data directory is text already, on an instance that is not held (writeRulesAt writes a held one elsewhere).
func rulesUnchanged(data, text string) bool {
	if _, err := os.Lstat(filepath.Join(data, hbaBackupName)); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	b, err := os.ReadFile(filepath.Join(data, "pg_hba.conf")) //nolint:gosec // fixed name below the manager root
	return err == nil && string(b) == text
}
