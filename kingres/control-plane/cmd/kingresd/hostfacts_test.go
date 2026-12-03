// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/hostfacts"
)

// TestLdaprcInTheDataDirectoryOfAnInstanceIsSeen: the directories that the check of the LDAP TLS setting reads are the pgdata of every instance, and an ldaprc that
// says TLS_REQCERT never in one of them turns the state to unverified. The first version looked for a directory named data and saw none.
func TestLdaprcInTheDataDirectoryOfAnInstanceIsSeen(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"1/pgdata", "101/pgdata", "2/data"} {
		if err := os.MkdirAll(filepath.Join(root, cluster.InstancesDir, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dirs := instanceDataDirs(root)
	if len(dirs) != 2 {
		t.Fatalf("the data directories: %v, want the two pgdata", dirs)
	}
	r := hostfacts.Reader{LdapConfs: []string{filepath.Join(root, "none.conf")}, Home: filepath.Join(root, "home"), Dirs: func() []string { return instanceDataDirs(root) }, Getenv: func(string) string { return "" }}
	if st := r.LdapTLS(); !st.Verified {
		t.Fatalf("before the file: %+v", st)
	}
	if err := os.WriteFile(filepath.Join(root, cluster.InstancesDir, "101", "pgdata", "ldaprc"), []byte("TLS_REQCERT never\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st := r.LdapTLS(); st.Verified || st.Request != "never" {
		t.Fatalf("with ldaprc in the pgdata of a standby: %+v", st)
	}
}
