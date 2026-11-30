// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func trustOf(peers map[string][]string) NodeTrust {
	var t NodeTrust
	for _, id := range []string{"a.svc", "b.svc"} {
		if c, ok := peers[id]; ok {
			t.Peers = append(t.Peers, NodePeer{ServerID: id, CIDRs: c})
		}
	}
	return t
}

func TestSameCIDRs(t *testing.T) {
	if !SameCIDRs([]string{"10.0.0.1/32", "10.0.0.2/32"}, []string{"10.0.0.2/32", "10.0.0.1/32", "10.0.0.1/32"}) {
		t.Errorf("the order and repeats matter")
	}
	if SameCIDRs([]string{"10.0.0.1/32"}, []string{"10.0.0.3/32"}) || SameCIDRs([]string{"a"}, nil) {
		t.Errorf("different sets are equal")
	}
	if !SameCIDRs(nil, []string{}) {
		t.Errorf("two empty sets differ")
	}
}

func scramRule() []HBARule {
	return []HBARule{{Type: "hostssl", Databases: []string{"all"}, Users: []string{"all"}, Address: "192.0.2.0/24", Method: "scram-sha-256"}}
}

func TestReplaceNodeBlock(t *testing.T) {
	old := trustOf(map[string][]string{"a.svc": {"10.0.0.1/32"}})
	nu := trustOf(map[string][]string{"a.svc": {"10.0.0.9/32"}})
	text, err := RenderHBAWithNodes(scramRule(), false, old)
	if err != nil {
		t.Fatal(err)
	}
	got, found := replaceNodeBlock(text, old.hbaLines(), nu.hbaLines())
	if !found || strings.Contains(got, "10.0.0.1/32") || !strings.Contains(got, "10.0.0.9/32") {
		t.Fatalf("found %v:\n%s", found, got)
	}
	// Everything else is as it was: the same text rendered for the new trust.
	want, _ := RenderHBAWithNodes(scramRule(), false, nu)
	if got != want {
		t.Errorf("not the text of the new trust:\n%s\nwant\n%s", got, want)
	}
	if _, found := replaceNodeBlock("# nothing", old.hbaLines(), nu.hbaLines()); found {
		t.Errorf("found a block in a text without it")
	}
	if _, found := replaceNodeBlock(text, "", nu.hbaLines()); found {
		t.Errorf("an empty old block is found")
	}
}

func markedManager(t *testing.T) (*Manager, string) {
	t.Helper()
	m := newTestManager(t)
	dir, _ := m.Dir(1)
	data, _ := m.DataDir(1)
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	mk, _ := json.Marshal(Marker{NodeID: 1, Port: 5432, CreatedAt: time.Now(), Magic: "kingresd-instance-v1"})
	if err := os.WriteFile(filepath.Join(dir, MarkerName), mk, 0o600); err != nil {
		t.Fatal(err)
	}
	return m, data
}

func TestReplaceNodeTrustRewritesTheFileAndTheRecord(t *testing.T) {
	m, data := markedManager(t)
	old := trustOf(map[string][]string{"a.svc": {"10.0.0.1/32"}, "b.svc": {"10.0.0.2/32"}})
	if err := m.SetTrust(1, old); err != nil {
		t.Fatal(err)
	}
	text, _ := RenderHBAWithNodes(nil, false, old)
	if err := os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	// The rules kept behind a hold are rewritten too.
	if err := os.WriteFile(filepath.Join(data, hbaBackupName), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	nu := trustOf(map[string][]string{"a.svc": {"10.0.0.7/32"}, "b.svc": {"10.0.0.2/32"}})
	changed, err := m.ReplaceNodeTrust(1, nu)
	if err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	for _, name := range []string{"pg_hba.conf", hbaBackupName} {
		b, _ := os.ReadFile(filepath.Join(data, name))
		if strings.Contains(string(b), "10.0.0.1/32") || !strings.Contains(string(b), "10.0.0.7/32") || !strings.Contains(string(b), "10.0.0.2/32") {
			t.Errorf("%s:\n%s", name, b)
		}
	}
	got, err := m.Trust(1)
	if err != nil || !SameCIDRs(got.Peers[0].CIDRs, []string{"10.0.0.7/32"}) {
		t.Errorf("recorded trust %+v %v", got, err)
	}
	// The same trust again changes nothing.
	if changed, err := m.ReplaceNodeTrust(1, nu); err != nil || changed {
		t.Errorf("%v %v", changed, err)
	}
}

func TestReplaceNodeTrustRefusesAnUnrecognisedFile(t *testing.T) {
	m, data := markedManager(t)
	old := trustOf(map[string][]string{"a.svc": {"10.0.0.1/32"}})
	if err := m.SetTrust(1, old); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte("# rules of somebody else\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ReplaceNodeTrust(1, trustOf(map[string][]string{"a.svc": {"10.0.0.9/32"}})); err == nil {
		t.Fatal("the node rules are not in the file and nothing was said")
	}
	got, _ := m.Trust(1)
	if !SameCIDRs(got.Peers[0].CIDRs, []string{"10.0.0.1/32"}) {
		t.Errorf("the record was changed although the file was not")
	}
	// An invalid trust is refused before any write.
	if _, err := m.ReplaceNodeTrust(1, NodeTrust{Peers: []NodePeer{{ServerID: "a.svc"}}}); err == nil {
		t.Errorf("a peer without a network was accepted")
	}
}

// A kill between the write of pg_hba.conf and the write of the record leaves the new block in
// the file and the old trust in the record. The next call finishes the record and says it
// changed, instead of refusing for ever (N-M2); and the reload is marked as pending on disk.
func TestReplaceNodeTrustFinishesAfterAKillBetweenTheFileAndTheRecord(t *testing.T) {
	m, data := markedManager(t)
	old := trustOf(map[string][]string{"a.svc": {"10.0.0.1/32"}})
	nu := trustOf(map[string][]string{"a.svc": {"10.0.0.7/32"}})
	if err := m.SetTrust(1, old); err != nil {
		t.Fatal(err)
	}
	// The file already holds the new block (the first process wrote it and was killed).
	text, _ := RenderHBAWithNodes(nil, false, nu)
	if err := os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := m.ReplaceNodeTrust(1, nu)
	if err != nil || !changed {
		t.Fatalf("changed %v err %v", changed, err)
	}
	got, _ := m.Trust(1)
	if !SameCIDRs(got.Peers[0].CIDRs, []string{"10.0.0.7/32"}) {
		t.Errorf("record %+v", got)
	}
	if !m.HBAReloadPending(1) {
		t.Errorf("no marker: the reload would be lost")
	}
	b, _ := os.ReadFile(filepath.Join(data, "pg_hba.conf"))
	if string(b) != text {
		t.Errorf("the file was changed")
	}
}

func TestReloadMarkerIsSetBeforeTheWriteAndSurvivesUntilCleared(t *testing.T) {
	m, data := markedManager(t)
	old := trustOf(map[string][]string{"a.svc": {"10.0.0.1/32"}})
	nu := trustOf(map[string][]string{"a.svc": {"10.0.0.7/32"}})
	if err := m.SetTrust(1, old); err != nil {
		t.Fatal(err)
	}
	if m.HBAReloadPending(1) {
		t.Fatal("a marker from nowhere")
	}
	text, _ := RenderHBAWithNodes(nil, false, old)
	if err := os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ReplaceNodeTrust(1, nu); err != nil {
		t.Fatal(err)
	}
	if !m.HBAReloadPending(1) {
		t.Fatal("no marker after a rewrite")
	}
	// A refusal (the old block is in no file) leaves no marker of its own.
	m2, _ := markedManager(t)
	_ = m2.SetTrust(1, old)
	_, _ = m2.ReplaceNodeTrust(1, nu)
	if m2.HBAReloadPending(1) {
		t.Errorf("a marker after a refusal that wrote nothing")
	}
	if err := m.SetHBAReloadPending(1, false); err != nil || m.HBAReloadPending(1) {
		t.Errorf("not cleared: %v", err)
	}
	if err := m.SetHBAReloadPending(1, false); err != nil {
		t.Errorf("clearing twice: %v", err)
	}
}
