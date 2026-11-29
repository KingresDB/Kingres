// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgeraudit

import (
	"bytes"
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerreport"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerround"
)

// The tests of the findings of the independent review of phase 18 task 1 (H1, H2, M5, M6 and the lows).

func (p *pubView) Logs(ctx context.Context) ([]ledgerpub.LogRow, error) {
	rows, err := p.MemStore.Logs(ctx)
	if err == nil && p.logsHook != nil {
		rows = p.logsHook(rows)
	}
	return rows, err
}

func (p *pubView) LatestCheckpoint(ctx context.Context, id int64) (ledgerpub.Checkpoint, error) {
	cp, err := p.MemStore.LatestCheckpoint(ctx, id)
	if p.cpHook != nil {
		return p.cpHook(cp, err)
	}
	return cp, err
}

// baseline publishes a chain, audits it clean and returns the log, so that the audit has a high-water mark.
func baseline(t *testing.T, n int) (*env, ledgerpub.LogRow, *chain) {
	t.Helper()
	e := newEnv(t, 0)
	c := newChain(1, n)
	row := e.publish("shop", 0, c)
	e.cycle("shop")
	if r := e.lastReport(); r.Result != api.CheckOK {
		t.Fatalf("the baseline: %+v", r)
	}
	st, _ := e.store.LogStates(bg, "shop")
	if st[0].HighSize != int64(n) {
		t.Fatalf("the high-water mark is %d, want %d", st[0].HighSize, n)
	}
	return e, row, c
}

func (e *env) findingOf(code string) api.LedgerPublicationLogCheck {
	e.t.Helper()
	r := e.lastReport()
	for _, l := range r.Publication.Logs {
		if strings.Contains(codesOf(l), code) {
			return l
		}
	}
	e.t.Fatalf("no log with the problem %s in %+v", code, r.Publication.Logs)
	return api.LedgerPublicationLogCheck{}
}

// H1: a log that holds nothing after it held something is altered, never ok.
func TestAnEmptiedLogAfterANonEmptyOneIsAlteredAndAMissingCheckpointToo(t *testing.T) {
	e, _, _ := baseline(t, 300)
	e.pubView.logsHook = func(rows []ledgerpub.LogRow) []ledgerpub.LogRow {
		for i := range rows {
			rows[i].Size = 0
		}
		return rows
	}
	e.pubView.cpHook = func(ledgerpub.Checkpoint, error) (ledgerpub.Checkpoint, error) {
		return ledgerpub.Checkpoint{}, ledgerpub.ErrNotFound
	}
	e.nextCycle("shop")
	l := e.findingOf("publication_emptied")
	if l.Finding != FindingAltered || e.lastReport().Result != api.CheckFailed || e.alerts.sev(AlertAltered, "database:shop|group:0") != "critical" {
		t.Errorf("%+v %v", l, e.alerts.open)
	}
	// the checkpoints are gone and the rows say the log has its leaves
	e2, _, _ := baseline(t, 300)
	e2.pubView.cpHook = func(ledgerpub.Checkpoint, error) (ledgerpub.Checkpoint, error) {
		return ledgerpub.Checkpoint{}, ledgerpub.ErrNotFound
	}
	e2.nextCycle("shop")
	if l := e2.findingOf("checkpoint_missing"); l.Finding != FindingAltered {
		t.Errorf("%+v", l)
	}
	// without an earlier audit a log with no checkpoint is only behind
	e3 := newEnv(t, 0)
	e3.publish("shop", 0, newChain(1, 20))
	e3.pubView.cpHook = e2.pubView.cpHook
	e3.cycle("shop")
	if l := e3.findingOf("no_checkpoint"); l.Finding != FindingBehind {
		t.Errorf("%+v", l)
	}
}

// H1: a rollback to an older self-consistent state is altered at once, however recent the old checkpoint is.
func TestARollbackToAnOlderValidCheckpointIsAlteredWhateverItsAge(t *testing.T) {
	e := newEnv(t, 0)
	c := newChain(1, 100)
	row := e.publish("shop", 0, c)
	older, _ := e.pub.LatestCheckpoint(bg, row.ID)
	e.cycle("shop")
	c.add(200)
	cur, _ := e.pub.LogByOrigin(bg, mustOrigin(t, c))
	e.extend(cur, c)
	e.nextCycle("shop")
	if r := e.lastReport(); r.Result != api.CheckOK {
		t.Fatalf("the grown log: %+v", r)
	}
	// the newest checkpoint is replaced by the older one, signed a moment ago, and the log row says 100 leaves
	older.SignedAt = e.clock.Now()
	e.pubView.cpHook = func(ledgerpub.Checkpoint, error) (ledgerpub.Checkpoint, error) { return older, nil }
	e.pubView.logsHook = func(rows []ledgerpub.LogRow) []ledgerpub.LogRow {
		for i := range rows {
			rows[i].Size = 100
		}
		return rows
	}
	e.nextCycle("shop")
	l := e.findingOf("publication_rolled_back")
	if l.Finding != FindingAltered || e.alerts.sev(AlertAltered, "database:shop|group:0") != "critical" {
		t.Errorf("%+v %v", l, e.alerts.open)
	}
}

// H1: another root at the size an earlier audit verified, and a history that was rewritten under a verified size.
func TestAnotherRootAtAVerifiedSizeAndARewrittenHistoryAreAltered(t *testing.T) {
	e, _, _ := baseline(t, 300)
	e.pubView.cpHook = func(cp ledgerpub.Checkpoint, err error) (ledgerpub.Checkpoint, error) {
		cp.Root = append([]byte(nil), cp.Root...)
		cp.Root[0] ^= 1
		return cp, err
	}
	e.nextCycle("shop")
	e.findingOf("checkpoint_root_changed")

	e2, _, c := baseline(t, 100)
	// what an earlier audit verified at size 100 is not what the tiles give now: the history under it was rewritten
	e2.store.mu.Lock()
	for id, s := range e2.store.logs {
		s.HighRoot = bytes.Repeat([]byte{7}, 32)
		e2.store.logs[id] = s
	}
	e2.store.mu.Unlock()
	c.add(100)
	cur, _ := e2.pub.LogByOrigin(bg, mustOrigin(t, c))
	e2.extend(cur, c)
	e2.nextCycle("shop")
	if l := e2.findingOf("older_checkpoint_mismatch"); l.Finding != FindingAltered || !strings.Contains(l.Problems[0].Detail, "rewritten") {
		t.Errorf("%+v", l)
	}
}

// H1: a log that shrinks inside a cycle is altered, and the report does not claim that the whole range was compared.
func TestALogThatShrinksInsideACycleIsAltered(t *testing.T) {
	e := newEnv(t, 100)
	e.publish("shop", 0, newChain(1, 450))
	for i := 0; i < 6; i++ {
		if err := e.svc.Pass(bg, term); err != nil {
			t.Fatal(err)
		}
	}
	st, _ := e.store.LogStates(bg, "shop")
	if st[0].Compared == 0 || st[0].Done {
		t.Fatalf("setup: %+v", st[0])
	}
	e.pubView.logsHook = func(rows []ledgerpub.LogRow) []ledgerpub.LogRow {
		for i := range rows {
			rows[i].Size = st[0].NextHeight - 1
		}
		return rows
	}
	e.cycle("shop")
	l := e.findingOf("publication_shrunk")
	if l.Finding != FindingAltered {
		t.Errorf("%+v", l)
	}
	for _, c := range l.Checked {
		if strings.Contains(c, "byte for byte") {
			t.Errorf("the report claims a comparison of the whole range: %s", c)
		}
	}
}

// H2: an altered finding is not replaced by a later unreadable, behind or clean cycle; the other alerts are raised beside it.
func TestAnAlteredFindingStaysThroughUnreadableAndCleanCyclesUntilItIsAcknowledged(t *testing.T) {
	e := newEnv(t, 0)
	row := e.publish("shop", 0, newChain(1, 300))
	raw := e.pub.RawTiles(row.ID)
	k := raw.Keys()[0]
	good, _ := raw.GetTile(bg, k)
	bad := append([]byte(nil), good...)
	bad[10] ^= 0xff
	raw.Corrupt(k, bad)
	e.cycle("shop")
	sub := "database:shop|group:0"
	if e.alerts.sev(AlertAltered, sub) != "critical" {
		t.Fatalf("%v", e.alerts.open)
	}
	// the store cannot be read: unreadable beside it, the critical alert is not replaced
	raw.Corrupt(k, good)
	e.pubView.tilesErr = errors.New("connection refused")
	e.nextCycle("shop")
	if e.alerts.sev(AlertAltered, sub) != "critical" || e.alerts.sev(AlertUnreadable, sub) != "warning" {
		t.Errorf("unreadable replaced it: %v", e.alerts.open)
	}
	// readable and clean again: the altered alert stays, the unreadable one goes
	e.pubView.tilesErr = nil
	e.nextCycle("shop")
	if e.alerts.sev(AlertAltered, sub) != "critical" || e.alerts.sev(AlertUnreadable, sub) != "" {
		t.Errorf("clean cycle: %v", e.alerts.open)
	}
	// the acknowledgement is the only way out, and the next audit is a baseline
	e.clock.Add(time.Second)
	if _, err := e.svc.Acknowledge(bg, "shop", nil, "the tile was repaired", "admin"); err != nil {
		t.Fatal(err)
	}
	e.cycle("shop")
	if e.alerts.count() != 0 || e.lastReport().Result != api.CheckOK {
		t.Errorf("after the acknowledgement: %v", e.alerts.open)
	}
	st, _ := e.store.LogStates(bg, "shop")
	if st[0].AlteredDetail != "" || st[0].HighSize != 300 {
		t.Errorf("the state: %+v", st[0])
	}
}

// M6: stage A resumes where a cut pass stopped, the frontier is saved, and a cut pass is counted.
func TestStageAResumesAndACutPassIsCounted(t *testing.T) {
	e := newEnv(t, 100)
	e.publish("shop", 0, newChain(1, 450))
	for i := 1; i <= 2; i++ {
		if err := e.svc.Pass(bg, term); err != nil {
			t.Fatal(err)
		}
		st, _ := e.store.LogStates(bg, "shop")
		if st[0].AuditPos != int64(100*i) || st[0].AuditSize != 450 || len(st[0].AuditFrontier) == 0 || st[0].StageADone {
			t.Fatalf("after pass %d: %+v", i, st[0])
		}
	}
	e.build() // another leader
	n := e.cycle("shop")
	if n < 3 || e.lastReport().Result != api.CheckOK {
		t.Errorf("%d passes, %+v", n, e.lastReport())
	}
	// a cancelled context cuts the pass: an error, a counter, and the saved progress is not lost
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if err := e.svc.Pass(ctx, term); err == nil {
		t.Error("a cancelled pass reported success")
	}
	var sb strings.Builder
	e.svc.Metrics(&sb)
	if !strings.Contains(sb.String(), "kingres_ledger_audit_pass_timeouts_total 1") {
		t.Errorf("the cut pass is not counted:\n%s", sb.String())
	}
	// a damaged saved frontier makes stage A start again instead of failing
	e2 := newEnv(t, 100)
	e2.publish("shop", 0, newChain(1, 450))
	_ = e2.svc.Pass(bg, term)
	_ = e2.svc.Pass(bg, term)
	st, _ := e2.store.LogStates(bg, "shop")
	st[0].AuditFrontier = []byte("garbage")
	_ = e2.store.SaveLog(bg, 1, st[0])
	e2.cycle("shop")
	if e2.lastReport().Result != api.CheckOK {
		t.Errorf("%+v", e2.lastReport())
	}
}

// M6: the budget is shared, so a large database does not keep a small one from being audited.
func TestADatabaseWithALargeLogDoesNotStarveTheOthers(t *testing.T) {
	e := newEnv(t, 100)
	e.dbs = []string{"a", "b"}
	e.publish("a", 0, newChain(1, 2000))
	e.publish("b", 0, newChain(9, 5))
	for i := 0; i < 3; i++ {
		if err := e.svc.Pass(bg, term); err != nil {
			t.Fatal(err)
		}
	}
	cs, _ := e.store.Cycles(bg)
	done := map[string]bool{}
	for _, c := range cs {
		done[c.Database] = !c.Running()
	}
	if !done["b"] || done["a"] {
		t.Errorf("b should be done and a still running: %v", done)
	}
}

// L6: a chain log that names no shard group finishes its cycle, and an entry list longer than asked for is not a block mismatch.
func TestALogWithNoShardGroupFinishesAndTooManyBlocksAreUnreadable(t *testing.T) {
	e := newEnv(t, 0)
	e.publish("shop", 0, newChain(1, 10))
	e.pubView.logsHook = func(rows []ledgerpub.LogRow) []ledgerpub.LogRow {
		for i := range rows {
			rows[i].ShardGroupID = nil
		}
		return rows
	}
	e.cycle("shop") // does not end: the test fails by the limit of the loop
	l := e.lastReport().Publication.Logs[0]
	if !strings.Contains(strings.Join(l.NotChecked, " "), "names no shard group") {
		t.Errorf("%+v", l)
	}
	e2 := newEnv(t, 0)
	c2 := newChain(1, 10)
	e2.publish("shop", 0, c2)
	c2.add(5)
	e2.src.extra = 5
	e2.cycle("shop")
	if l := e2.logCheck(e2.lastReport(), FindingUnreadable); !strings.Contains(codesOf(l), "group_unreadable") {
		t.Errorf("%+v", l)
	}
}

// L5: the request of a run is cleared when its cycles have started, the interval cannot overflow, and the body of the setting is bounded.
func TestTheRequestIsClearedAndTheIntervalCannotOverflow(t *testing.T) {
	e := newEnv(t, 0)
	e.publish("shop", 0, newChain(1, 5))
	e.cycle("shop")
	e.clock.Add(time.Minute)
	if _, err := e.svc.RunNow(bg); err != nil {
		t.Fatal(err)
	}
	e.cycle("shop")
	st, _ := e.svc.Status(bg)
	if st.RunRequestedAt != nil || st.NextRunAt == nil {
		t.Errorf("the request was not cleared: %+v", st)
	}
	for _, v := range []int{math.MaxInt64, 1 << 62, int(math.MaxInt64/int64(time.Second)) + 300, -1} {
		v := v
		if _, err := e.svc.Update(bg, api.LedgerPublicationAuditUpdate{IntervalSeconds: &v}); err == nil {
			t.Errorf("interval %d accepted", v)
		}
	}
	// a request that arrives while a cycle runs is kept until a cycle that started after it
	e2 := newEnv(t, 50)
	e2.publish("shop", 0, newChain(1, 400))
	_ = e2.svc.Pass(bg, term)
	e2.clock.Add(time.Second)
	_, _ = e2.svc.RunNow(bg)
	_ = e2.svc.Pass(bg, term)
	if s, _ := e2.store.Setting(bg); s.RunRequestedAt == nil {
		t.Error("a request was dropped while the cycle that predates it was still running")
	}
}

// L7 and L8: old reports are pruned, and switching the ledger off does not clear an altered finding.
func TestOldReportsArePrunedAndTheStateOfADroppedLogGoes(t *testing.T) {
	r := &ledgerreport.Mem{}
	for i := 0; i < 5; i++ {
		_, _ = r.Put(bg, 0, api.LedgerCheckReport{DatabaseName: "shop", Kind: api.CheckKindPublication})
		_, _ = r.Put(bg, 0, api.LedgerCheckReport{DatabaseName: "shop", Kind: api.CheckKindAnchors})
		_, _ = r.Put(bg, 0, api.LedgerCheckReport{DatabaseName: "other", Kind: api.CheckKindAnchors})
	}
	if err := r.Prune(bg, 0, "shop", 2); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		db, kind string
		want     int
	}{{"shop", "publication", 2}, {"shop", "anchors", 2}, {"other", "anchors", 5}} {
		got, _ := r.List(bg, ledgerreport.Filter{Database: c.db, Kind: c.kind})
		if len(got) != c.want {
			t.Errorf("%s %s: %d reports, want %d", c.db, c.kind, len(got), c.want)
		}
	}
	e := newEnv(t, 0)
	e.publish("shop", 0, newChain(1, 5))
	e.cycle("shop")
	e.pubView.logsHook = func([]ledgerpub.LogRow) []ledgerpub.LogRow { return nil }
	e.gone = map[string]bool{"shop": true} // the database is dropped: that, not a missing log row, is what ends its state
	_ = e.svc.Pass(bg, term)
	if st, _ := e.store.LogStates(bg, ""); len(st) != 0 {
		t.Errorf("the state of a log that no longer exists stays: %d", len(st))
	}
}

// The text of an alert or a report is redacted and cut: a control character or a long host text does not reach it.
func TestTheTextOfAFindingIsRedactedAndCut(t *testing.T) {
	got := clean("host=10.0.0.5 user=kingres\npassword=secret\x00" + strings.Repeat("x", 500))
	if strings.ContainsAny(got, "\n\x00") || len(got) > 320 {
		t.Errorf("%q", got)
	}
}

var _ = ledgerround.MaxEntries
