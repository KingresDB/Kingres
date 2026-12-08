// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer_test

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

var t0 = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

func snap() livetransfer.AlertSnapshot {
	return livetransfer.AlertSnapshot{Now: t0, LagWarnSeconds: 300, MaxRetainedWalBytes: 100, MaxIdleSlotMinutes: 60}
}

func find(cs []livetransfer.Condition, kind, subject string) *livetransfer.Condition {
	for i := range cs {
		if cs[i].Kind == kind && cs[i].Subject == subject {
			return &cs[i]
		}
	}
	return nil
}

func TestNothingToSayRaisesNothing(t *testing.T) {
	s := snap()
	s.Transfers = []livetransfer.TransferFacts{{ID: 1, State: livetransfer.StateStreaming, CreatedAt: t0.Add(-time.Hour), ExpiresAt: t0.Add(23 * time.Hour),
		LagSeconds: map[int]float64{1: 10, 2: -1}, RetainedBytes: map[int]int64{1: 49, 2: 0}}}
	if got := livetransfer.EvaluateAlerts(s); len(got) != 0 {
		t.Errorf("alerts: %+v", got)
	}
}

func TestSlotRetentionLevels(t *testing.T) {
	s := snap()
	s.Transfers = []livetransfer.TransferFacts{{ID: 7, State: livetransfer.StateStreaming, RetainedBytes: map[int]int64{1: 50, 2: 100, 3: 49}}}
	got := livetransfer.EvaluateAlerts(s)
	if c := find(got, livetransfer.AlertSlotBehind, "transfer:7|group:1"); c == nil || c.Severity != "warning" {
		t.Errorf("half of the cap: %+v", c)
	}
	if c := find(got, livetransfer.AlertSlotBehind, "transfer:7|group:2"); c == nil || c.Severity != "critical" {
		t.Errorf("the whole cap: %+v", c)
	}
	if find(got, livetransfer.AlertSlotBehind, "transfer:7|group:3") != nil || len(got) != 2 {
		t.Errorf("below half must say nothing: %+v", got)
	}
}

func TestLagLevels(t *testing.T) {
	s := snap()
	s.Transfers = []livetransfer.TransferFacts{{ID: 2, State: livetransfer.StateStreaming, LagSeconds: map[int]float64{0: 301, 4: 3000, 5: 300, 6: 2999}}}
	got := livetransfer.EvaluateAlerts(s)
	want := map[string]string{"transfer:2": "warning", "transfer:2|group:4": "critical", "transfer:2|group:6": "warning"}
	if len(got) != len(want) {
		t.Fatalf("alerts: %+v", got)
	}
	for subj, sev := range want {
		if c := find(got, livetransfer.AlertBehind, subj); c == nil || c.Severity != sev {
			t.Errorf("%s: %+v, want %s", subj, c, sev)
		}
	}
	s.LagWarnSeconds = 0
	if got := livetransfer.EvaluateAlerts(s); len(got) != 0 {
		t.Errorf("no limit, no alert: %+v", got)
	}
}

func TestBrokenWaitingExpiringAndCleanup(t *testing.T) {
	s := snap()
	s.Transfers = []livetransfer.TransferFacts{
		{ID: 1, State: livetransfer.StateBroken},
		{ID: 2, State: livetransfer.StateWaitingTarget, StateSince: t0.Add(-31 * time.Minute)},
		{ID: 3, State: livetransfer.StateWaitingTarget, StateSince: t0.Add(-29 * time.Minute)},
		{ID: 4, State: livetransfer.StateStreaming, CreatedAt: t0.Add(-80 * time.Hour), ExpiresAt: t0.Add(20 * time.Hour)},
		{ID: 5, State: livetransfer.StateStreaming, CreatedAt: t0.Add(-79 * time.Hour), ExpiresAt: t0.Add(21 * time.Hour)},
		{ID: 6, State: livetransfer.StateExpired, CreatedAt: t0.Add(-100 * time.Hour), ExpiresAt: t0.Add(-time.Hour)},
		{ID: 8, State: livetransfer.StateFailed, CleanupLeft: 2, CleanupPassCount: 3},
		{ID: 9, State: livetransfer.StateFailed, CleanupLeft: 2, CleanupPassCount: 2},
		{ID: 10, State: livetransfer.StateFailed, CleanupLeft: 0, CleanupPassCount: 9},
	}
	got := livetransfer.EvaluateAlerts(s)
	check := func(kind, subj, sev string) {
		t.Helper()
		if c := find(got, kind, subj); c == nil || c.Severity != sev {
			t.Errorf("%s %s: %+v, want %s", kind, subj, c, sev)
		}
	}
	check(livetransfer.AlertBroken, "transfer:1", "critical")
	check(livetransfer.AlertWaiting, "transfer:2", "warning")
	check(livetransfer.AlertExpiring, "transfer:4", "warning")
	check(livetransfer.AlertExpiring, "transfer:6", "critical")
	check(livetransfer.AlertCleanupLeft, "transfer:8", "warning")
	if len(got) != 5 {
		t.Errorf("exactly five alerts expected, got %+v", got)
	}
}

func TestUnusedLoginAndUnsealedServers(t *testing.T) {
	s := snap()
	day := 24 * time.Hour
	s.Connections = []livetransfer.ConnectionFacts{
		{ID: 1, Purpose: "target", LastUsedAt: t0.Add(-30 * day)},
		{ID: 2, Purpose: "target", LastUsedAt: t0.Add(-29 * day)},
		{ID: 3, Purpose: "target", CreatedAt: t0.Add(-40 * day)},
		{ID: 4, Purpose: "source", LastUsedAt: t0.Add(-90 * day)},
	}
	s.UnsealedServers = []string{"s2"}
	got := livetransfer.EvaluateAlerts(s)
	if find(got, livetransfer.AlertUnusedLogin, "connection:1") == nil || find(got, livetransfer.AlertUnusedLogin, "connection:3") == nil {
		t.Errorf("unused targets: %+v", got)
	}
	if find(got, livetransfer.AlertUnusedLogin, "connection:2") != nil || find(got, livetransfer.AlertUnusedLogin, "connection:4") != nil {
		t.Errorf("used target or a source: %+v", got)
	}
	if c := find(got, livetransfer.AlertSecretUnsealed, "server:s2"); c == nil || c.Severity != "warning" {
		t.Errorf("unsealed: %+v", c)
	}
	for _, c := range got {
		if strings.Contains(c.Message, "password") && strings.Contains(c.Message, "=") {
			t.Errorf("a message must carry no secret-like text: %q", c.Message)
		}
	}
}

func TestEvaluateIsSortedAndStable(t *testing.T) {
	s := snap()
	s.Transfers = []livetransfer.TransferFacts{{ID: 2, State: livetransfer.StateBroken, RetainedBytes: map[int]int64{3: 100, 1: 100}}, {ID: 1, State: livetransfer.StateBroken}}
	got := livetransfer.EvaluateAlerts(s)
	keys := make([]string, len(got))
	for i, c := range got {
		keys[i] = c.Kind + "|" + c.Subject
	}
	if !sort.StringsAreSorted(keys) {
		t.Errorf("not sorted: %v", keys)
	}
}

type fakeSink struct {
	open                map[string]string // "kind\x00subject" -> severity
	raised, cleared     []string
	failOpen, failRaise bool
}

func (f *fakeSink) Raise(_ context.Context, kind, sev, subject, _ string) error {
	if f.failRaise {
		return errors.New("raise failed")
	}
	f.open[kind+"\x00"+subject] = sev
	f.raised = append(f.raised, kind+"|"+subject)
	return nil
}
func (f *fakeSink) Clear(_ context.Context, kind, subject string) error {
	delete(f.open, kind+"\x00"+subject)
	f.cleared = append(f.cleared, kind+"|"+subject)
	return nil
}
func (f *fakeSink) Open(_ context.Context, kinds []string) ([]livetransfer.OpenAlert, error) {
	if f.failOpen {
		return nil, errors.New("open failed")
	}
	var out []livetransfer.OpenAlert
	for k := range f.open {
		p := strings.SplitN(k, "\x00", 2)
		for _, want := range kinds {
			if p[0] == want {
				out = append(out, livetransfer.OpenAlert{Kind: p[0], Subject: p[1]})
			}
		}
	}
	return out, nil
}

func TestReconcileClosesWhatIsGoneAndOnlyOfItsKinds(t *testing.T) {
	sink := &fakeSink{open: map[string]string{
		"liveTransferBroken\x00transfer:1": "critical", // still true
		"liveTransferBroken\x00transfer:2": "critical", // gone
		"serverDown\x00server:s1":          "critical", // not ours: never closed here
	}}
	err := livetransfer.Reconcile(context.Background(), sink, []livetransfer.Condition{{Kind: livetransfer.AlertBroken, Severity: "critical", Subject: "transfer:1"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(sink.cleared) != 1 || sink.cleared[0] != "liveTransferBroken|transfer:2" {
		t.Errorf("cleared %v", sink.cleared)
	}
	if _, ok := sink.open["serverDown\x00server:s1"]; !ok {
		t.Error("an alert of another kind was closed")
	}
}

func TestReconcileClearsNothingWhenTheOpenListCannotBeRead(t *testing.T) {
	sink := &fakeSink{open: map[string]string{"liveTransferBroken\x00transfer:2": "critical"}, failOpen: true}
	if err := livetransfer.Reconcile(context.Background(), sink, nil); err == nil {
		t.Error("the failed read must be reported")
	}
	if len(sink.cleared) != 0 {
		t.Errorf("cleared %v", sink.cleared)
	}
	sink = &fakeSink{open: map[string]string{}, failRaise: true}
	if err := livetransfer.Reconcile(context.Background(), sink, []livetransfer.Condition{{Kind: livetransfer.AlertBroken, Subject: "transfer:1"}}); err == nil {
		t.Error("the failed raise must be reported")
	}
}

func TestSlotAlertsOfTheServers(t *testing.T) {
	s := snap()
	s.SlotGraceSeconds = 300
	s.Slots = []livetransfer.SlotFacts{
		{Server: "s1", Name: "standby_2", MissingSince: t0.Add(-301 * time.Second)},
		{Server: "s1", Name: "ks_move_4", MissingSince: t0.Add(-10 * time.Second)}, // inside the grace
		{Server: "s2", Name: "present"},
	}
	s.Headroom = []livetransfer.HeadroomFacts{
		{Server: "s1", FreeSlots: 1, FreeSenders: 5, NeedSlots: 2, NeedSenders: 2},
		{Server: "s2", FreeSlots: 2, FreeSenders: 2, NeedSlots: 2, NeedSenders: 2},
		{Server: "s3", FreeSlots: 9, FreeSenders: 1, NeedSlots: 2, NeedSenders: 2},
	}
	s.Foreign = []livetransfer.ForeignSlot{
		{SlotRef: livetransfer.SlotRef{Server: "s1", Name: "mine"}, RetainedBytes: 101},
		{SlotRef: livetransfer.SlotRef{Server: "s1", Name: "small"}, RetainedBytes: 100},
	}
	s.Untracked = []livetransfer.SlotRef{{Server: "s2", Name: "pg_1_sync_2_3"}}
	got := livetransfer.EvaluateAlerts(s)
	want := []struct{ kind, subj, sev string }{
		{livetransfer.AlertSlotMissing, "server:s1|slot:standby_2", "critical"},
		{livetransfer.AlertSlotHeadroom, "server:s1", "warning"},
		{livetransfer.AlertSlotHeadroom, "server:s3", "warning"},
		{livetransfer.AlertForeignSlot, "server:s1|slot:mine", "warning"},
		{livetransfer.AlertSlotUntracked, "server:s2|slot:pg_1_sync_2_3", "critical"},
	}
	if len(got) != len(want) {
		t.Fatalf("alerts: %+v", got)
	}
	for _, w := range want {
		if c := find(got, w.kind, w.subj); c == nil || c.Severity != w.sev {
			t.Errorf("%s %s: %+v", w.kind, w.subj, c)
		}
	}
}

func TestStructureAndConnectionHint(t *testing.T) {
	s := snap()
	s.Transfers = []livetransfer.TransferFacts{{ID: 5, State: livetransfer.StateStreaming, ConnectionHintStale: true,
		StructureChanged: []livetransfer.TableRef{{Schema: "public", Name: "orders"}}}}
	got := livetransfer.EvaluateAlerts(s)
	if c := find(got, livetransfer.AlertStructureChanged, "transfer:5|tableschema:public|tablename:orders"); c == nil || c.Severity != "warning" {
		t.Errorf("structure: %+v", got)
	}
	if c := find(got, livetransfer.AlertConnectionHint, "transfer:5"); c == nil || c.Severity != "info" {
		t.Errorf("hint: %+v", got)
	}
}
