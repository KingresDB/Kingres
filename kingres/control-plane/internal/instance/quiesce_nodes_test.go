// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const nodesHBA = `# generated
hostssl   all all 127.0.0.2/32 cert map=kingres_nodes
hostssl   replication all 127.0.0.2/32 cert map=kingres_nodes
local   all  kingresd  scram-sha-256
host    all  kingresd  127.0.0.1/32  scram-sha-256
host      all all 127.0.0.0/8 scram-sha-256
`

// The hold of a planned switchover lets no other node in; the hold of the instances of a cluster restore keeps the node certificates in (the map group reaches the other
// groups to promote itself) and still keeps every client out.
func TestTheHoldOfAClusterRestoreKeepsTheNodeCertificatesAndNoClient(t *testing.T) {
	plain := HoldRules(nodesHBA)
	if strings.Contains(plain, "hostssl   all all") {
		t.Fatalf("the hold of a switchover lets a node in:\n%s", plain)
	}
	kept := HoldRulesKeepingNodes(nodesHBA)
	if !strings.Contains(kept, "hostssl   all all 127.0.0.2/32 cert map=kingres_nodes") {
		t.Fatalf("the node rule is gone:\n%s", kept)
	}
	if strings.Contains(kept, "127.0.0.0/8") {
		t.Fatalf("a client rule stays in the hold:\n%s", kept)
	}
	// the rules that are written again while the hold lasts keep the node rules of the hold that was there
	dir := t.TempDir()
	for name, text := range map[string]string{"pg_hba.conf": kept, hbaBackupName: nodesHBA} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeRulesAt(dir, nodesHBA+"host all all 10.0.0.0/8 scram-sha-256\n"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "pg_hba.conf"))
	if !strings.Contains(string(got), "hostssl   all all") || strings.Contains(string(got), "10.0.0.0/8") {
		t.Fatalf("the hold that keeps the nodes in was not kept when the rules were written:\n%s", got)
	}
	// a hold of a switchover stays a hold that lets no node in
	if err := os.WriteFile(filepath.Join(dir, "pg_hba.conf"), []byte(plain), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeRulesAt(dir, nodesHBA); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "pg_hba.conf")); strings.Contains(string(got), "hostssl   all all") {
		t.Fatalf("a node got in through the hold of a switchover:\n%s", got)
	}
}
