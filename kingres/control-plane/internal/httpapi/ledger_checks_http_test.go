// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerreport"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// fakeAuditor answers like internal/ledgeraudit does, with fixed data.
type fakeAuditor struct {
	update api.LedgerPublicationAuditUpdate
	runs   int
	acked  string
	fail   error
}

func (f *fakeAuditor) state() api.LedgerPublicationAudit {
	now := time.Now().UTC()
	id := int64(2)
	return api.LedgerPublicationAudit{Enabled: true, IntervalSeconds: 86400, NextRunAt: &now,
		Databases: []api.LedgerAuditDatabase{{DatabaseName: "shop", State: "idle", LastStartedAt: &now, LastFinishedAt: &now, LastResult: "failed", LastReportID: &id, LogsChecked: 0, LogsTotal: 3, Altered: 1}}}
}

func (f *fakeAuditor) Status(context.Context) (api.LedgerPublicationAudit, error) {
	return f.state(), f.fail
}

func (f *fakeAuditor) Update(_ context.Context, in api.LedgerPublicationAuditUpdate) (api.LedgerPublicationAudit, error) {
	f.update = in
	return f.state(), f.fail
}

func (f *fakeAuditor) Acknowledge(_ context.Context, db string, group *int32, reason, by string) (api.LedgerPublicationAudit, error) {
	f.acked = db + ":" + reason + ":" + by
	if group != nil {
		f.acked += ":" + string(rune('0'+*group))
	}
	return f.state(), f.fail
}

func (f *fakeAuditor) RunNow(context.Context) (api.LedgerPublicationAudit, error) {
	f.runs++
	s := f.state()
	now := time.Now().UTC()
	s.RunRequestedAt, s.NextRunAt = &now, nil
	return s, f.fail
}

func sampleReports() []api.LedgerCheckReport {
	now := time.Now().UTC()
	task := int64(41)
	return []api.LedgerCheckReport{
		{DatabaseName: "shop", Kind: api.CheckKindAnchors, Source: api.CheckSourceTask, TaskID: &task, Result: api.CheckIncomplete, Summary: "incomplete", StartedAt: now, FinishedAt: now,
			Anchors: &api.LedgerAnchorsCheck{Scope: "full", CheckpointsChecked: 1, Items: []api.LedgerAnchorCheckItem{{TargetName: "stamp", Kind: "ots", AggregateSize: 3, Result: api.CheckIncomplete,
				Checked: []string{"every operation was recomputed"}, NotChecked: []string{"no header"},
				Problems: []api.LedgerCheckProblem{{Code: "ots_no_bitcoin_header", Result: api.CheckIncomplete, Detail: "no header"}}}}, NotProved: []string{"that a time is true"}}},
		{DatabaseName: "shop", Kind: api.CheckKindPublication, Source: api.CheckSourceScheduled, Result: api.CheckFailed, Summary: "1 altered", StartedAt: now, FinishedAt: now,
			Publication: &api.LedgerPublicationCheck{Logs: []api.LedgerPublicationLogCheck{{Origin: "o", Kind: "chain", Result: api.CheckFailed, Finding: "altered", Checked: []string{}, NotChecked: []string{},
				Problems: []api.LedgerCheckProblem{{Code: "tiles_altered", Result: api.CheckFailed, Detail: "d"}}}}, NotProved: []string{"x"}}},
	}
}

func TestLedgerAuditOperationsMatchTheContractAndAreAnsweredByTheLeader(t *testing.T) {
	fake := &fakeAuditor{}
	reports := &ledgerreport.Mem{}
	for _, r := range sampleReports() {
		if _, err := reports.Put(context.Background(), 0, r); err != nil {
			t.Fatal(err)
		}
	}
	o := &ops.Ops{LedgerReports: reports, Log: slog.New(slog.DiscardHandler)}
	e := newEnv(t, func(d *Deps) { d.LedgerAudit = fake; d.Ops = o })
	e.initialize()
	chk := newSchemaChecker(t)
	ro, admin, opsTok := e.token(auth.RoleReadonly), e.token(auth.RoleAdmin), e.token(auth.RoleOps)
	for _, c := range []struct{ op, method, path, tok, status string }{
		{"getLedgerPublicationAudit", "GET", "/api/v1/ledger/publication/audit", ro, "200"},
		{"runLedgerPublicationAudit", "POST", "/api/v1/ledger/publication/audit/runs", opsTok, "200"},
		{"listLedgerCheckReports", "GET", "/api/v1/databases/shop/ledger/check-reports?limit=1", ro, "200"},
		{"listLedgerCheckReports", "GET", "/api/v1/databases/shop/ledger/check-reports?kind=anchors&taskId=41", ro, "200"},
		{"getLedgerCheckReport", "GET", "/api/v1/databases/shop/ledger/check-reports/1", ro, "200"},
		{"getLedgerCheckReport", "GET", "/api/v1/databases/shop/ledger/check-reports/2", ro, "200"},
	} {
		w := e.do(req{method: c.method, path: c.path, bearer: c.tok, body: map[string]any{}})
		if w.Code != 200 {
			t.Fatalf("%s %s: %d %s", c.op, c.path, w.Code, w.Body.String())
		}
		if err := chk.validateResponse(c.op, c.status, w.Body.Bytes()); err != nil {
			t.Errorf("%s does not match the contract: %v\n%s", c.op, err, w.Body.String())
		}
		if op := operationOf(t, c.op); !forwardsToLeader(op) {
			t.Errorf("%s is not forwarded to the leader", c.op)
		}
	}
	w := e.do(req{method: "PATCH", path: "/api/v1/ledger/publication/audit", bearer: admin, body: map[string]any{"enabled": false, "intervalSeconds": 600}})
	if w.Code != 200 {
		t.Fatalf("update: %d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("updateLedgerPublicationAudit", "200", w.Body.Bytes()); err != nil {
		t.Errorf("update does not match the contract: %v", err)
	}
	if fake.update.Enabled == nil || *fake.update.Enabled || fake.update.IntervalSeconds == nil || *fake.update.IntervalSeconds != 600 || fake.runs != 1 {
		t.Errorf("what reached the service: %+v runs %d", fake.update, fake.runs)
	}
	w = e.do(req{method: "POST", path: "/api/v1/databases/shop/ledger/publication/audit/acknowledge", bearer: admin, body: map[string]any{"reason": "restored from the backup of Monday"}})
	if w.Code != 200 || !strings.HasPrefix(fake.acked, "shop:restored from the backup of Monday:") {
		t.Fatalf("acknowledge: %d %s %q", w.Code, w.Body.String(), fake.acked)
	}
	if err := chk.validateResponse("acknowledgeLedgerPublicationAlteration", "200", w.Body.Bytes()); err != nil {
		t.Errorf("acknowledge does not match the contract: %v", err)
	}
	// the bodies are closed: an unknown member is a 400, not a silent no-op
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/databases/shop/ledger/publication/audit/acknowledge", bearer: admin, body: map[string]any{"reason": "x", "extra": 1}}), 400, "validation_failed")
	wantProblem(t, e.do(req{method: "PATCH", path: "/api/v1/ledger/publication/audit", bearer: admin, body: map[string]any{"intervalSecond": 600}}), 400, "validation_failed")
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/databases/shop/ledger/publication/audit/acknowledge", bearer: opsTok, body: map[string]any{"reason": "x"}}), 403, "forbidden")
	// the filters and the cursor
	w = e.do(req{method: "GET", path: "/api/v1/databases/shop/ledger/check-reports?kind=publication", bearer: ro})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"kind":"publication"`) || strings.Contains(w.Body.String(), `"kind":"anchors"`) {
		t.Errorf("kind=publication: %d %s", w.Code, w.Body.String())
	}
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/databases/shop/ledger/check-reports?kind=bogus", bearer: ro}), 400, "validation_failed")
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/databases/shop/ledger/check-reports?cursor=%25", bearer: ro}), 400, "validation_failed")
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/databases/shop/ledger/check-reports/99", bearer: ro}), 404, "not_found")
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/databases/other/ledger/check-reports/1", bearer: ro}), 404, "not_found")
	// roles: a reader reads, only kingres_admin changes the settings, kingres_ops may ask for a run
	wantProblem(t, e.do(req{method: "PATCH", path: "/api/v1/ledger/publication/audit", bearer: ro, body: map[string]any{"enabled": true}}), 403, "forbidden")
	wantProblem(t, e.do(req{method: "PATCH", path: "/api/v1/ledger/publication/audit", bearer: opsTok, body: map[string]any{"enabled": true}}), 403, "forbidden")
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/ledger/publication/audit/runs", bearer: ro, body: map[string]any{}}), 403, "forbidden")
	if w := e.do(req{method: "GET", path: "/api/v1/ledger/publication/audit"}); w.Code != 401 {
		t.Errorf("without a token: %d", w.Code)
	}
	// a problem of the service passes through; an internal error is hidden behind a fixed text
	fake.fail = problem.New(problem.ServiceUnavailable, "no term")
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/ledger/publication/audit", bearer: ro}), 503, "service_unavailable")
	fake.fail = errors.New("open /var/lib/kingres/secret: denied")
	w = e.do(req{method: "GET", path: "/api/v1/ledger/publication/audit", bearer: ro})
	wantProblem(t, w, 503, "service_unavailable")
	if strings.Contains(w.Body.String(), "/var/lib") {
		t.Errorf("the answer names a path: %s", w.Body.String())
	}
}

func TestLedgerAuditWithoutAServiceIsNotSupported(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	ro := e.token(auth.RoleReadonly)
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/ledger/publication/audit", bearer: ro}), 422, "unsupported_operation")
}
