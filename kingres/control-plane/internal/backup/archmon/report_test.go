// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package archmon_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archmon"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restartcard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
)

// leaderStore is the alert table of the leader, with what the leader keeps of the readings.
type leaderStore struct {
	open     map[partsched.OpenAlert]string
	saved    map[string][]restartcard.Item
	savedAt  map[string]time.Time
	saveErr  error
	raiseErr error
}

func newLeaderStore() *leaderStore {
	return &leaderStore{open: map[partsched.OpenAlert]string{}, saved: map[string][]restartcard.Item{}, savedAt: map[string]time.Time{}}
}

func (l *leaderStore) Open(context.Context, []string) ([]partsched.OpenAlert, error) {
	var out []partsched.OpenAlert
	for a := range l.open {
		out = append(out, a)
	}
	return out, nil
}
func (l *leaderStore) Raise(_ context.Context, kind, sev, subject, _ string) error {
	if l.raiseErr != nil {
		return l.raiseErr
	}
	l.open[partsched.OpenAlert{Kind: kind, Subject: subject}] = sev
	return nil
}
func (l *leaderStore) Clear(_ context.Context, kind, subject string) error {
	delete(l.open, partsched.OpenAlert{Kind: kind, Subject: subject})
	return nil
}
func (l *leaderStore) receiver() *archmon.Receiver {
	return &archmon.Receiver{Alerts: l, Save: func(_ context.Context, server string, at time.Time, items []restartcard.Item) error {
		l.saved[server], l.savedAt[server] = items, at
		return l.saveErr
	}, Now: func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }}
}

func keys(m map[partsched.OpenAlert]string) []string {
	var out []string
	for a, sev := range m {
		out = append(out, a.Kind+"|"+a.Subject+"|"+sev)
	}
	sort.Strings(out)
	return out
}

// send is the report as the leader receives it: the JSON of the call, decoded strictly, from the verified peer.
func send(t *testing.T, r *archmon.Receiver, peer string, s archmon.Snapshot) error {
	t.Helper()
	body, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.HandleCall(context.Background(), peer, body)
	return err
}

// A server that cannot write the system database reports what its pass found, and the leader raises and clears exactly what the server's own pass would have raised and
// cleared there (design 9.4); an instance that the pass could not read keeps its alerts, and the alerts of other servers are not the reporter's to clear.
func TestTheLeaderRaisesAndClearsWhatAFollowerFound(t *testing.T) {
	f := newFake(t)
	f.add(1, instance.RolePrimary, true, archive.StateActive, 9)
	f.add(2, instance.RoleStandby, false, archive.StateActive, 0)
	f.read[1] = archmon.Reading{SummarizeOn: true, SegmentBytes: seg, PendingRestart: []string{"archive_mode", "shared_buffers"}}
	f.read[2] = archmon.Reading{SegmentBytes: seg}
	pc := 10
	cfg := settings.Defaults()
	local := f.monitor(&pc, cfg) // this pass publishes by itself: the reference
	follower := f.monitor(&pc, cfg)
	follower.Alerts = nil // the pass of a server that cannot write the system database publishes nothing
	ids := []int{1, 2}

	leader := newLeaderStore()
	// an alert of another server, which the report of s1 must leave alone
	other := partsched.OpenAlert{Kind: archmon.AlertArchiveFailing, Subject: "server:s9|aspect:instance:1"}
	leader.open[other] = "critical"
	rcv := leader.receiver()

	pass(t, local)
	rep := pass(t, follower)
	if len(f.open) < 2 {
		t.Fatalf("the reference pass found nothing: %v", f.open)
	}
	if err := send(t, rcv, "s1", archmon.SnapshotOf("s1", ids, rep)); err != nil {
		t.Fatal(err)
	}
	want := keys(f.open)
	delete(leader.open, other)
	if got := keys(leader.open); len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("the leader holds %v, the pass of the server itself raised %v", got, want)
	}
	leader.open[other] = "critical"
	if items := leader.saved["s1"]; len(items) != 2 || items[0].ServerID != "s1" || !items[0].ArchivePending || len(items[0].Pending) != 2 || items[1].Instance != 2 {
		t.Fatalf("the restart readings: %+v", leader.saved)
	}
	if !leader.savedAt["s1"].Equal(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("the reading is dated by the leader: %v", leader.savedAt["s1"])
	}

	// the archive catches up and the restart is taken: the report clears what the findings no longer hold
	f.setReady(1, 0)
	f.read[1] = archmon.Reading{SummarizeOn: true, SegmentBytes: seg}
	rep = pass(t, follower)
	if err := send(t, rcv, "s1", archmon.SnapshotOf("s1", ids, rep)); err != nil {
		t.Fatal(err)
	}
	if got := keys(leader.open); len(got) != 1 || leader.open[other] != "critical" {
		t.Fatalf("what is left is only the other server's alert: %v", got)
	}

	// an instance that could not be read keeps its alerts: nothing was measured
	f.setReady(1, 9)
	f.read[1] = archmon.Reading{SummarizeOn: true, SegmentBytes: seg}
	rep = pass(t, follower)
	if err := send(t, rcv, "s1", archmon.SnapshotOf("s1", ids, rep)); err != nil {
		t.Fatal(err)
	}
	raised := len(leader.open)
	f.readErr[1] = errors.New("the instance is not reachable")
	f.read[1] = archmon.Reading{}
	rep, _ = follower.Pass(context.Background())
	if len(rep.Unread) != 1 {
		t.Fatalf("%+v", rep)
	}
	if err := send(t, rcv, "s1", archmon.SnapshotOf("s1", ids, rep)); err != nil {
		t.Fatal(err)
	}
	if len(leader.open) != raised {
		t.Fatalf("an instance that was not read had its alerts cleared: %v", keys(leader.open))
	}
}

func TestAReportThatIsNotTheCallersOrNotValidIsRefusedWhole(t *testing.T) {
	leader := newLeaderStore()
	rcv := leader.receiver()
	good := archmon.Snapshot{Server: "s1", Instances: []int{1}, Findings: []archmon.WireFinding{{Kind: archmon.AlertArchiveBehind, Severity: "warning", Subject: "server:s1|aspect:instance:1", Message: "behind"}},
		Restarts: []archmon.WireRestart{{Instance: 1, Group: 0, Role: "primary", Pending: []string{"archive_mode"}, ArchivePending: true}}}
	mut := func(f func(s *archmon.Snapshot)) archmon.Snapshot {
		s := good
		s.Findings = append([]archmon.WireFinding{}, good.Findings...)
		s.Restarts = append([]archmon.WireRestart{}, good.Restarts...)
		f(&s)
		return s
	}
	big := make([]archmon.WireFinding, 2000)
	for name, s := range map[string]archmon.Snapshot{
		// a report that is whole and consistent but about another server than the caller: only the rule that a server reports about itself refuses it
		"another server":          mut(func(s *archmon.Snapshot) { s.Server, s.Findings[0].Subject = "s2", "server:s2|aspect:instance:1" }),
		"no server":               mut(func(s *archmon.Snapshot) { s.Server = "" }),
		"a kind that is not ours": mut(func(s *archmon.Snapshot) { s.Findings[0].Kind = "serverDown" }),
		"a subject of another":    mut(func(s *archmon.Snapshot) { s.Findings[0].Subject = "server:s2|aspect:instance:1" }),
		"an instance not listed":  mut(func(s *archmon.Snapshot) { s.Findings[0].Subject = "server:s1|aspect:instance:7" }),
		"a severity":              mut(func(s *archmon.Snapshot) { s.Findings[0].Severity = "fatal" }),
		"a text that is too long": mut(func(s *archmon.Snapshot) { s.Findings[0].Message = string(make([]byte, 5000)) }),
		"too many alerts":         mut(func(s *archmon.Snapshot) { s.Findings = big }),
		"a restart of an other":   mut(func(s *archmon.Snapshot) { s.Restarts[0].Instance = 9 }),
		"a role":                  mut(func(s *archmon.Snapshot) { s.Restarts[0].Role = "witness" }),
		"a setting name":          mut(func(s *archmon.Snapshot) { s.Restarts[0].Pending = []string{"a\nb"} }),
		"a negative backlog":      mut(func(s *archmon.Snapshot) { s.Restarts[0].BehindSegments = -1 }),
		"a negative time":         mut(func(s *archmon.Snapshot) { s.Restarts[0].LastSuccessUnix = -5 }),
		"unread of an other":      mut(func(s *archmon.Snapshot) { s.Unread = []int{5} }),
	} {
		err := send(t, rcv, "s1", s)
		var ce *internalapi.CallError
		if !errors.As(err, &ce) || ce.Status != http.StatusBadRequest {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(leader.open) != 0 || len(leader.saved) != 0 {
		t.Fatalf("a refused report changed something: %v %v", leader.open, leader.saved)
	}
	// the report of a server about itself is taken; a body with a member that is not part of it is not
	if err := send(t, rcv, "s1", good); err != nil || len(leader.open) != 1 {
		t.Fatalf("%v %v", err, leader.open)
	}
	if _, err := rcv.HandleCall(context.Background(), "s1", []byte(`{"server":"s1","bogus":1}`)); err == nil {
		t.Fatal("a member that the call does not have was accepted")
	}
	// a leader that cannot write answers a refusal that the sender repeats at its next pass, and says nothing of the cause
	leader.saveErr = errors.New("connection to server at 10.0.0.1: password authentication failed")
	err := send(t, rcv, "s1", good)
	var ce *internalapi.CallError
	if !errors.As(err, &ce) || ce.Status != http.StatusConflict || ce.Message == leader.saveErr.Error() {
		t.Fatalf("%v", err)
	}
}
