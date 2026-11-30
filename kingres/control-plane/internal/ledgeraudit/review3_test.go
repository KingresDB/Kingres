// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgeraudit

import (
	"context"
	"crypto/ed25519"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerkeys"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerreport"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

// The tests of the lows of the third review.

// flakyReports fails the first Put calls.
type flakyReports struct {
	*ledgerreport.Mem
	fail int
}

func (f *flakyReports) Put(ctx context.Context, t scheduler.Term, r api.LedgerCheckReport) (api.LedgerCheckReport, error) {
	if f.fail > 0 {
		f.fail--
		return api.LedgerCheckReport{}, errors.New("the report store is down")
	}
	return f.Mem.Put(ctx, t, r)
}

func ackReports(e *env) int {
	rs, _ := e.reports.List(bg, ledgerreport.Filter{Database: "shop", Limit: 50})
	n := 0
	for _, r := range rs {
		if r.Source == api.CheckSourceAcknowledged {
			n++
		}
	}
	return n
}

// Low 1: tables of an older form of the migration (made by a development build) stop the pass with a clear error and raise nothing.
func TestAnOlderFormOfTheTablesStopsThePassWithAClearError(t *testing.T) {
	e := newEnv(t, 0)
	e.publish("shop", 0, newChain(1, 50))
	e.store.CheckErr = errors.New("the system database has an older form of the migration of the ledger audit (missing audit_signed)")
	err := e.svc.Pass(bg, term)
	if err == nil || !strings.Contains(err.Error(), "older form of the migration") {
		t.Fatalf("the pass did not fail clearly: %v", err)
	}
	if st, _ := e.store.LogStates(bg, "shop"); len(st) != 0 || e.alerts.count() != 0 {
		t.Errorf("the pass wrote state or raised alerts: %+v %v", st, e.alerts.open)
	}
	// once the tables are right, the audit runs
	e.store.CheckErr = nil
	e.cycle("shop")
	if r := e.lastReport(); r.Result != api.CheckOK {
		t.Errorf("%+v", r)
	}
}

// Low 2: an acknowledgement is recorded in one statement; the report is written after it, and when that fails the next pass writes exactly one report.
func TestAnAcknowledgementWhoseReportFailedGetsItsReportInTheNextPass(t *testing.T) {
	e, _, _ := baseline(t, 300)
	e.pubView.logsHook = func(rows []ledgerpub.LogRow) []ledgerpub.LogRow { return nil }
	_ = e.svc.Pass(bg, term)
	e.pubView.logsHook = nil
	fr := &flakyReports{Mem: e.reports, fail: 1}
	e.repWrap = fr
	e.build()
	e.clock.Add(time.Second)
	_, err := e.svc.Acknowledge(bg, "shop", nil, "the log row was removed on purpose", "admin")
	if err != nil {
		t.Fatalf("the acknowledgement must stand although its report failed: %v", err)
	}
	if n := ackReports(e); n != 0 {
		t.Fatalf("the report was written although the store failed: %d", n)
	}
	if un, _ := e.store.UnreportedAcks(bg); len(un) != 1 {
		t.Fatalf("the acknowledgement is not marked as without a report: %v", un)
	}
	_ = e.svc.Pass(bg, term)
	_ = e.svc.Pass(bg, term)
	if n := ackReports(e); n != 1 {
		t.Errorf("want exactly one report of the acknowledgement, have %d", n)
	}
	if un, _ := e.store.UnreportedAcks(bg); len(un) != 0 {
		t.Errorf("the acknowledgement is still without a report: %v", un)
	}
}

// Low 3: a pass whose finding was overtaken by an acknowledgement says so: incomplete, no finding, no alert from it.
func TestAReportOfALogWhoseFindingWasOvertakenByAnAcknowledgementSaysSo(t *testing.T) {
	e, row, _ := baseline(t, 450)
	raw := e.pub.RawTiles(row.ID)
	k := raw.Keys()[0]
	good, _ := raw.GetTile(bg, k)
	bad := append([]byte(nil), good...)
	bad[10] ^= 0xff
	raw.Corrupt(k, bad)
	fired := false
	e.pubView.cpHook = func(cp ledgerpub.Checkpoint, err error) (ledgerpub.Checkpoint, error) {
		if !fired {
			fired = true
			// another pass recorded a finding and an administrator acknowledged it, both after this pass read the state of the log
			e.store.mu.Lock()
			var id, epoch int64
			for lid, s := range e.store.logs {
				id, epoch = lid, s.AckEpoch
			}
			e.store.mu.Unlock()
			if ok, _ := e.store.RaiseAltered(bg, term, id, epoch, "an earlier finding", e.clock.Now()); !ok {
				t.Error("the finding was not recorded")
			}
			e.clock.Add(time.Second)
			if _, err := e.svc.Acknowledge(bg, "shop", nil, "accepted", "admin"); err != nil {
				t.Error(err)
			}
		}
		return cp, err
	}
	e.nextCycle("shop")
	if !fired {
		t.Fatal("the hook did not run")
	}
	e.pubView.cpHook = nil
	r := e.lastReport()
	var codes []string
	for _, l := range r.Publication.Logs {
		codes = append(codes, codesOf(l))
		if strings.Contains(codesOf(l), "acknowledged_meanwhile") && (l.Result == api.CheckFailed || l.Finding == FindingAltered) {
			t.Errorf("a log whose finding was not recorded is reported as %s / %s", l.Result, l.Finding)
		}
	}
	if !strings.Contains(strings.Join(codes, ";"), "acknowledged_meanwhile") || r.Result == api.CheckOK || r.Result == api.CheckFailed {
		t.Errorf("the report does not say that an acknowledgement overtook the audit: %s %v", r.Result, codes)
	}
	if e.alerts.sev(AlertAltered, "database:shop|group:0") != "" {
		t.Errorf("an alert follows from a finding that was not recorded: %v", e.alerts.open)
	}
}

// A finding of the very first audit of a log, which ends in its first step before anything was saved, is recorded and sticky like any other.
func TestAFindingOfAFirstAuditThatEndsInItsFirstStepIsSticky(t *testing.T) {
	e := newEnv(t, 0)
	e.publish("shop", 0, newChain(1, 10))
	pub, _, _ := ed25519.GenerateKey(nil)
	e.keys = []ledgerkeys.TrustKey{{Name: "other", Public: pub}}
	e.cycle("shop")
	st, _ := e.store.LogStates(bg, "shop")
	if len(st) != 1 || st[0].AlteredDetail == "" {
		t.Fatalf("the finding is not recorded: %+v", st)
	}
	if e.alerts.sev(AlertAltered, "database:shop|group:0") != "critical" {
		t.Errorf("%v", e.alerts.open)
	}
}

// Low 4 (decided, not built): a checkpoint signed only by a revoked key is behind, a warning, however new it is; see the limitations.
func TestACheckpointSignedOnlyByARevokedKeyIsBehindNotAltered(t *testing.T) {
	e := newEnv(t, 0)
	e.publish("shop", 0, newChain(1, 10))
	e.keys[0].Revoked = true
	e.cycle("shop")
	if l := e.logCheck(e.lastReport(), FindingBehind); !strings.Contains(codesOf(l), "checkpoint_signature_not_trusted") {
		t.Errorf("%+v", l)
	}
	if e.alerts.sev(AlertAltered, "database:shop|group:0") != "" {
		t.Errorf("%v", e.alerts.open)
	}
}
