// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"path/filepath"
	"testing"
)

// The audit logs hold the peer's uid and pid, the file names and the hashes of every request: root reads them, nobody else (review L1). The mode does not depend on
// the umask of the process that creates the file (a local command runs as root with the umask 022).
func TestAuditLogIsCreated0600(t *testing.T) {
	old := setUmask(0o022)
	defer setUmask(old)
	path := filepath.Join(t.TempDir(), "audit.log")
	f, err := OpenAudit(path, 1<<20, 4, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("the audit log was created with mode %o, want 600", fi.Mode().Perm())
	}
}
