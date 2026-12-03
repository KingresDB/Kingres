// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"encoding/json"
	"errors"
	"log/slog"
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

func trust1(cidr string) NodeTrust { return trustOf(map[string][]string{"a.svc": {cidr}}) }

func TestRewriteNodeBlockReplacesWhateverIsBetweenTheMarkers(t *testing.T) {
	text, err := RenderHBAWithNodes(scramRule(), false, trust1("10.0.0.1/32"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, NodesBegin) || !strings.Contains(text, NodesEnd) {
		t.Fatalf("no markers in the rendered file:\n%s", text)
	}
	nu := trust1("10.0.0.9/32")
	got, st, err := rewriteNodeBlock(text, nu.hbaBlock())
	if err != nil || st != blockReplaced {
		t.Fatalf("%v %v", st, err)
	}
	want, _ := RenderHBAWithNodes(scramRule(), false, nu)
	if got != want {
		t.Errorf("not the text of the new trust:\n%s\nwant\n%s", got, want)
	}
	if _, st, _ := rewriteNodeBlock(want, nu.hbaBlock()); st != blockSame {
		t.Errorf("the same block again is %v", st)
	}
	// Foreign content between the markers goes: the block is ours.
	foreign := strings.Replace(text, NodesEnd, "hostssl all all 192.0.2.7/32 cert map=somebody\n"+NodesEnd, 1)
	got, st, err = rewriteNodeBlock(foreign, nu.hbaBlock())
	if err != nil || st != blockReplaced || got != want {
		t.Errorf("foreign content between the markers: %v %v\n%s", st, err, got)
	}
	// Every line outside the markers is kept as it is.
	if !strings.Contains(got, "192.0.2.0/24") {
		t.Errorf("a rule outside the markers was lost:\n%s", got)
	}
}

func TestRewriteNodeBlockRefusesAMissingOrBrokenEndMarker(t *testing.T) {
	text, _ := RenderHBAWithNodes(scramRule(), false, trust1("10.0.0.1/32"))
	nu := trust1("10.0.0.9/32")
	noEnd := strings.Replace(text, NodesEnd+"\n", "", 1)
	// A rule written by a person after the begin marker must never be swallowed.
	noEnd += "host all appuser 198.51.100.0/24 scram-sha-256\n"
	for name, bad := range map[string]string{
		"no end marker":    noEnd,
		"two begins":       strings.Replace(text, NodesBegin, NodesBegin+"\n"+NodesBegin, 1),
		"end before begin": NodesEnd + "\n" + text,
		"end alone":        "# kingres-nodes-end\nlocal all all peer\n",
	} {
		out, _, err := rewriteNodeBlock(bad, nu.hbaBlock())
		if !errors.Is(err, ErrNodeBlockUnterminated) || out != bad {
			t.Errorf("%s: err %v, text changed %v", name, err, out != bad)
		}
	}
}

func TestRewriteNodeBlockRepairsAFileWithoutMarkers(t *testing.T) {
	old := trust1("10.0.0.1/32")
	nu := trust1("10.0.0.9/32")
	// A file of an older kingresd: the managed lines, no markers, and a rule of a person after them.
	legacy := "# Generated by kingresd.\n" + old.hbaLines() + "local all all peer\nhost all appuser 198.51.100.0/24 scram-sha-256\n"
	got, st, err := rewriteNodeBlock(legacy, nu.hbaBlock())
	if err != nil || st != blockRepaired {
		t.Fatalf("%v %v", st, err)
	}
	if strings.Contains(got, "10.0.0.1/32") || !strings.Contains(got, "10.0.0.9/32") || !strings.Contains(got, "appuser") || !strings.Contains(got, NodesBegin) {
		t.Errorf("repaired:\n%s", got)
	}
	if strings.Index(got, NodesBegin) > strings.Index(got, "local all all peer") {
		t.Errorf("the block moved behind the other rules:\n%s", got)
	}
	// A stale line that moved twice (neither the old nor the new address): still repaired.
	legacy2 := "# Generated by kingresd.\n" + trust1("10.0.0.4/32").hbaLines() + "local all all peer\n"
	if got2, st, err := rewriteNodeBlock(legacy2, nu.hbaBlock()); err != nil || st != blockRepaired || strings.Contains(got2, "10.0.0.4/32") {
		t.Errorf("%v %v\n%s", st, err, got2)
	}
	// A file with neither: not ours.
	if _, st, err := rewriteNodeBlock("local all all peer\n", nu.hbaBlock()); err != nil || st != blockNone {
		t.Errorf("%v %v", st, err)
	}
}

// A peer that moved twice between a kill and the retry: the file holds the first new address, the
// record the old one, and the next answer is a third. One call makes the file and the record right.
func TestReplaceNodeTrustAfterADoubleMoveConvergesInOnePass(t *testing.T) {
	m, data := markedManager(t)
	old, first, second := trust1("10.0.0.1/32"), trust1("10.0.0.7/32"), trust1("10.0.0.8/32")
	if err := m.SetTrust(1, old); err != nil {
		t.Fatal(err)
	}
	// The killed process wrote the first move into the file and not into the record.
	text, _ := RenderHBAWithNodes(scramRule(), false, first)
	if err := os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := m.ReplaceNodeTrust(1, second)
	if err != nil || !changed {
		t.Fatalf("changed %v err %v", changed, err)
	}
	b, _ := os.ReadFile(filepath.Join(data, "pg_hba.conf"))
	want, _ := RenderHBAWithNodes(scramRule(), false, second)
	if string(b) != want {
		t.Errorf("the file:\n%s\nwant\n%s", b, want)
	}
	got, _ := m.Trust(1)
	if !SameCIDRs(got.Peers[0].CIDRs, []string{"10.0.0.8/32"}) || !m.HBAReloadPending(1) {
		t.Errorf("record %+v pending %v", got, m.HBAReloadPending(1))
	}
}

func TestReplaceNodeTrustRefusesAMissingEndMarkerAndWritesNothing(t *testing.T) {
	m, data := markedManager(t)
	old, nu := trust1("10.0.0.1/32"), trust1("10.0.0.7/32")
	if err := m.SetTrust(1, old); err != nil {
		t.Fatal(err)
	}
	text, _ := RenderHBAWithNodes(scramRule(), false, old)
	bad := strings.Replace(text, NodesEnd+"\n", "", 1)
	if err := os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	// The held copy is fine, the live file is broken: neither is written.
	if err := os.WriteFile(filepath.Join(data, hbaBackupName), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ReplaceNodeTrust(1, nu); !errors.Is(err, ErrNodeBlockUnterminated) {
		t.Fatalf("err %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(data, "pg_hba.conf")); string(b) != bad {
		t.Errorf("the broken file was changed")
	}
	if b, _ := os.ReadFile(filepath.Join(data, hbaBackupName)); string(b) != text {
		t.Errorf("the held copy was changed although the other file was refused")
	}
	if m.HBAReloadPending(1) {
		t.Errorf("a marker after a refusal")
	}
	if got, _ := m.Trust(1); !SameCIDRs(got.Peers[0].CIDRs, []string{"10.0.0.1/32"}) {
		t.Errorf("the record changed")
	}
}

// A file of an older kingresd (no markers) is repaired with a logged warning.
func TestReplaceNodeTrustRepairsALegacyFileAndWarns(t *testing.T) {
	m, data := markedManager(t)
	var buf strings.Builder
	m.log = slog.New(slog.NewTextHandler(&buf, nil))
	old, nu := trust1("10.0.0.1/32"), trust1("10.0.0.7/32")
	if err := m.SetTrust(1, old); err != nil {
		t.Fatal(err)
	}
	legacy := "# Generated by kingresd.\n" + old.hbaLines() + "local all all peer\n"
	if err := os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := m.ReplaceNodeTrust(1, nu); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	b, _ := os.ReadFile(filepath.Join(data, "pg_hba.conf"))
	if !strings.Contains(string(b), NodesBegin) || !strings.Contains(string(b), "10.0.0.7/32") || strings.Contains(string(b), "10.0.0.1/32") {
		t.Errorf("file:\n%s", b)
	}
	if !strings.Contains(buf.String(), "stale node rules") || strings.Contains(buf.String(), "10.0.0") {
		t.Errorf("log %q: a warning without addresses was expected", buf.String())
	}
}
