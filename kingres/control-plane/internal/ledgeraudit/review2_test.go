// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgeraudit

import (
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerreport"
)

// The tests of the findings of the second review (N1 to N4) and of the legitimate cases of a restore and of a replaced chain.

// N1: a log that vanishes from a database that still exists is the wipe the mark is there to catch: the state and the mark stay, the finding is sticky.
func TestALogThatVanishesFromADatabaseThatStillExistsIsAlteredAndItsStateStays(t *testing.T) {
	e, row, _ := baseline(t, 300)
	e.pubView.logsHook = func(rows []ledgerpub.LogRow) []ledgerpub.LogRow { return nil }
	for i := 0; i < 3; i++ {
		_ = e.svc.Pass(bg, term)
	}
	sub := "database:shop|group:0"
	if e.alerts.sev(AlertAltered, sub) != "critical" {
		t.Fatalf("a deleted log row did not raise the alert: %v", e.alerts.open)
	}
	st, _ := e.store.LogStates(bg, "shop")
	if len(st) != 1 || st[0].HighSize != 300 || !strings.Contains(st[0].AlteredDetail, "publication_log_missing") || st[0].LogID != row.ID {
		t.Fatalf("the state of the vanished log: %+v", st)
	}
	// the log row comes back (or another one): the finding is still there until it is acknowledged
	e.pubView.logsHook = nil
	e.nextCycle("shop")
	if e.alerts.sev(AlertAltered, sub) != "critical" {
		t.Errorf("the alert went with the log row coming back: %v", e.alerts.open)
	}
	// the acknowledgement of a vanished log removes its state, with a record of what was accepted
	e.pubView.logsHook = func(rows []ledgerpub.LogRow) []ledgerpub.LogRow { return nil }
	_ = e.svc.Pass(bg, term)
	e.clock.Add(time.Second)
	if _, err := e.svc.Acknowledge(bg, "shop", nil, "the log row was removed on purpose", "admin"); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.store.LogStates(bg, "shop"); len(st) != 0 {
		t.Errorf("the state of an acknowledged vanished log stays: %+v", st)
	}
	_ = e.svc.Pass(bg, term)
	if e.alerts.count() != 0 {
		t.Errorf("%v", e.alerts.open)
	}
}

// N1: a database that is gone from the catalogue takes its state, its alerts and its reports with it.
func TestADroppedDatabaseTakesItsStateAndReportsAndAlertsWithIt(t *testing.T) {
	e, _, _ := baseline(t, 50)
	e.pubView.logsHook = func(rows []ledgerpub.LogRow) []ledgerpub.LogRow { return nil }
	_ = e.svc.Pass(bg, term)
	if e.alerts.count() != 1 {
		t.Fatalf("%v", e.alerts.open)
	}
	e.gone = map[string]bool{"shop": true}
	_ = e.svc.Pass(bg, term)
	st, _ := e.store.LogStates(bg, "")
	reps, _ := e.reports.List(bg, ledgerreport.Filter{Database: "shop"})
	if len(st) != 0 || len(reps) != 0 || e.alerts.count() != 0 {
		t.Errorf("states %d, reports %d, alerts %v", len(st), len(reps), e.alerts.open)
	}
}

// N2: a size read at the start of the pass that the collector has outgrown is not an alteration: the size is read again where it is compared.
func TestALogRowThatTheCollectorOutgrewDuringThePassIsNotAltered(t *testing.T) {
	for _, budget := range []int64{0, 100} {
		e, _, c := baseline(t, 100)
		c.add(200)
		cur, _ := e.pub.LogByOrigin(bg, mustOrigin(t, c))
		e.extend(cur, c) // the log row and the checkpoint are at 300 now
		stale := false
		e.pubView.logsHook = func(rows []ledgerpub.LogRow) []ledgerpub.LogRow {
			if stale { // the first read of a pass: the row as it was before the collector appended
				stale = false
				for i := range rows {
					rows[i].Size = 100
				}
			}
			return rows
		}
		e.budget = budget
		e.build()
		e.clock.Add(25 * time.Hour)
		for i := 0; i < 40; i++ {
			stale = true
			if err := e.svc.Pass(bg, term); err != nil {
				t.Fatal(err)
			}
			if cs, _ := e.store.Cycles(bg); len(cs) == 1 && !cs[0].Running() && cs[0].Cycle >= 2 {
				break
			}
		}
		r := e.lastReport()
		if r.Result != api.CheckOK || e.alerts.count() != 0 {
			t.Errorf("budget %d: an honest log was reported: %+v %v", budget, r, e.alerts.open)
		}
	}
}

// N3: an acknowledgement that comes while a cycle runs is not written back by the pass that began before it.
func TestAnAcknowledgementDuringARunningCycleIsNotOverwritten(t *testing.T) {
	e := newEnv(t, 100)
	row := e.publish("shop", 0, newChain(1, 450))
	raw := e.pub.RawTiles(row.ID)
	k := raw.Keys()[0]
	good, _ := raw.GetTile(bg, k)
	bad := append([]byte(nil), good...)
	bad[10] ^= 0xff
	raw.Corrupt(k, bad)
	e.cycle("shop")
	if e.alerts.sev(AlertAltered, "database:shop|group:0") != "critical" {
		t.Fatalf("%v", e.alerts.open)
	}
	raw.Corrupt(k, good)
	// the next cycle runs in many passes; the acknowledgement comes in the middle
	e.clock.Add(25 * time.Hour)
	_ = e.svc.Pass(bg, term)
	_ = e.svc.Pass(bg, term)
	if cs, _ := e.store.Cycles(bg); !cs[0].Running() {
		t.Fatal("the cycle should still run")
	}
	e.clock.Add(time.Second)
	if _, err := e.svc.Acknowledge(bg, "shop", nil, "the tile was repaired", "admin"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 60; i++ {
		_ = e.svc.Pass(bg, term)
	}
	st, _ := e.store.LogStates(bg, "shop")
	if st[0].AlteredDetail != "" || e.alerts.count() != 0 {
		t.Errorf("the acknowledgement was written back: %+v %v", st[0], e.alerts.open)
	}
	// a finding that a pass made before the acknowledgement is not recorded after it
	e.store.mu.Lock()
	epoch := e.store.logs[st[0].LogID].AckEpoch
	e.store.mu.Unlock()
	if ok, _ := e.store.RaiseAltered(bg, term, st[0].LogID, epoch-1, "from before", e.clock.Now()); ok {
		t.Error("a finding of an earlier epoch was recorded")
	}
	if ok, _ := e.store.RaiseHigh(bg, term, st[0].LogID, epoch-1, 9999, []byte{1}); ok {
		t.Error("a mark of an earlier epoch was raised")
	}
}

// N3: the acknowledgement is per log, and what was accepted stays visible: who, when, why, the finding, the old mark, in the report history and in the state.
func TestAnAcknowledgementIsPerLogAndLeavesARecord(t *testing.T) {
	e := newEnv(t, 0)
	r0 := e.publish("shop", 0, newChain(1, 300))
	r1 := e.publish("shop", 1, newChain(9, 300))
	var fix1 func()
	for _, raw := range []*ledgerlog.MemStore{e.pub.RawTiles(r0.ID), e.pub.RawTiles(r1.ID)} {
		k := raw.Keys()[0]
		d, _ := raw.GetTile(bg, k)
		fix1 = func() { raw.Corrupt(k, d) }
		b := append([]byte(nil), d...)
		b[10] ^= 0xff
		raw.Corrupt(k, b)
	}
	e.cycle("shop")
	if e.alerts.sev(AlertAltered, "database:shop|group:0") != "critical" || e.alerts.sev(AlertAltered, "database:shop|group:1") != "critical" {
		t.Fatalf("%v", e.alerts.open)
	}
	fix1() // the tile of group 1 is repaired, that of group 0 is not
	e.clock.Add(time.Second)
	g := int32(1)
	st, err := e.svc.Acknowledge(bg, "shop", &g, "group 1 was restored from the backup", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if st.Databases[0].Altered != 1 || st.Databases[0].LastAcknowledgedBy == nil || *st.Databases[0].LastAcknowledgedBy != "alice" ||
		!strings.Contains(*st.Databases[0].LastAcknowledgedReason, "restored from the backup") || st.Databases[0].LastAcknowledgedAt == nil {
		t.Errorf("the state does not show the acknowledgement: %+v", st.Databases[0])
	}
	_ = e.svc.Pass(bg, term)
	if e.alerts.sev(AlertAltered, "database:shop|group:0") != "critical" || e.alerts.sev(AlertAltered, "database:shop|group:1") != "" {
		t.Errorf("one log was acknowledged, the other was not: %v", e.alerts.open)
	}
	reps, _ := e.reports.List(bg, ledgerreport.Filter{Database: "shop", Kind: api.CheckKindPublication})
	var ackRep *api.LedgerCheckReport
	for i := range reps {
		if reps[i].Source == api.CheckSourceAcknowledged {
			ackRep = &reps[i]
		}
	}
	if ackRep == nil || len(ackRep.Publication.Acknowledgements) != 1 {
		t.Fatalf("no report of the acknowledgement: %+v", reps)
	}
	a := ackRep.Publication.Acknowledgements[0]
	if a.By != "alice" || a.OldHighSize != 0 || !strings.Contains(a.Finding, "tiles_altered") && !strings.Contains(a.Finding, "do not give the root") || a.ShardGroupID == nil || *a.ShardGroupID != 1 {
		t.Errorf("%+v", a)
	}
	if ackRep.Result == api.CheckOK {
		t.Error("the report of an acknowledgement is not an ok audit")
	}
	if _, err := e.svc.Acknowledge(bg, "shop", &g, "again", "alice"); err == nil {
		t.Error("an acknowledgement of a log with nothing to acknowledge was accepted")
	}
}

// N4: a checkpoint whose signature does not count does not move the mark.
func TestACheckpointWhoseSignatureDoesNotCountDoesNotMoveTheMark(t *testing.T) {
	e, _, c := baseline(t, 100)
	c.add(200)
	cur, _ := e.pub.LogByOrigin(bg, mustOrigin(t, c))
	e.extend(cur, c) // a checkpoint of size 300, signed by the key
	e.keys[0].Revoked = true
	e.nextCycle("shop")
	st, _ := e.store.LogStates(bg, "shop")
	if st[0].HighSize != 100 || st[0].AuditSigned {
		t.Fatalf("the mark moved to %d on a checkpoint that no counting signature covers", st[0].HighSize)
	}
	if l := e.findingOf("checkpoint_signature_not_trusted"); l.Finding != FindingBehind || !strings.Contains(strings.Join(l.NotChecked, " "), "high-water mark was not raised") {
		t.Errorf("%+v", l)
	}
	// the real publication is not "rolled back" by the forged one: the key counts again, the mark follows the checkpoint
	e.keys[0].Revoked = false
	e.nextCycle("shop")
	if st, _ := e.store.LogStates(bg, "shop"); st[0].HighSize != 300 || e.alerts.count() != 0 {
		t.Errorf("%+v %v", st[0], e.alerts.open)
	}
}

// Restore from an older backup (the chain keeps its identity and its head is below what was published): the audit says so while the log is active; the
// collector then stops the log, the administrator starts the new epoch, and one acknowledgement settles the finding. Acknowledging earlier changes nothing,
// because the audit raises it again for as long as the log is active.
func TestARestoredDatabaseIsSettledByTheNewEpochAndOneAcknowledgement(t *testing.T) {
	e, row, c := baseline(t, 100)
	c.blocks = c.blocks[:60] // the database was restored from a backup
	e.nextCycle("shop")
	if l := e.findingOf("chain_rolled_back"); l.Finding != FindingAltered {
		t.Fatalf("%+v", l)
	}
	e.clock.Add(time.Second)
	if _, err := e.svc.Acknowledge(bg, "shop", nil, "restored from the backup", "admin"); err != nil {
		t.Fatal(err)
	}
	e.cycle("shop")
	if e.alerts.sev(AlertAltered, "database:shop|group:0") != "critical" {
		t.Fatalf("an acknowledgement of an active log that is still behind the database was kept: %v", e.alerts.open)
	}
	// the collector stops the log (ledgerChainDiverged) and the administrator starts the new epoch: the old log is closed
	if err := e.pub.SetState(bg, term, row.ID, ledgerpub.StateClosed, "retired: epoch 2"); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(time.Second)
	if _, err := e.svc.Acknowledge(bg, "shop", nil, "new epoch started after the restore", "admin"); err != nil {
		t.Fatal(err)
	}
	e.cycle("shop")
	r := e.lastReport()
	if r.Result != api.CheckOK || e.alerts.count() != 0 {
		t.Errorf("after the epoch and one acknowledgement: %+v %v", r, e.alerts.open)
	}
	if !strings.Contains(strings.Join(r.Publication.Logs[0].NotChecked, " "), "closed") {
		t.Errorf("a closed log says what it was not compared with: %+v", r.Publication.Logs[0])
	}
	// a later cycle stays quiet
	e.nextCycle("shop")
	if e.alerts.count() != 0 {
		t.Errorf("%v", e.alerts.open)
	}
}

// A dump and restore, or an import that restarts the chain (ADR 0028): the group answers another chain, the old log is retired and a log of the new chain
// starts; the finding about the old one is acknowledged once, and the new log begins with a mark of its own.
func TestAReplacedChainIsSettledByTheRetirementOfTheOldLogAndOneAcknowledgement(t *testing.T) {
	e, row, _ := baseline(t, 100)
	e.src.chains[0] = newChain(77, 10)
	e.nextCycle("shop")
	if l := e.findingOf("chain_replaced"); l.Finding != FindingAltered {
		t.Fatalf("%+v", l)
	}
	// the collector retires the old log after the confirmation and opens a log for the new chain
	if err := e.pub.SetState(bg, term, row.ID, ledgerpub.StateClosed, "retired: chain-replaced"); err != nil {
		t.Fatal(err)
	}
	e.publish("shop", 0, e.src.chains[0])
	e.clock.Add(time.Second)
	if _, err := e.svc.Acknowledge(bg, "shop", nil, "the database was replaced by an import", "admin"); err != nil {
		t.Fatal(err)
	}
	e.cycle("shop")
	r := e.lastReport()
	if r.Result != api.CheckOK || len(r.Publication.Logs) != 2 || e.alerts.count() != 0 {
		t.Fatalf("%+v %v", r, e.alerts.open)
	}
	st, _ := e.store.LogStates(bg, "shop")
	for _, s := range st {
		if s.LogID != row.ID && s.HighSize != 10 {
			t.Errorf("the new log does not start its own mark: %+v", s)
		}
	}
}
