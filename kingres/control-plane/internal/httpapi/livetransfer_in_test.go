// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

type fakeIn struct {
	err      error
	gotStart livetransfer.InStartRequest
	gotCut   livetransfer.InCutoverRequest
	by       livetransfer.Actor
	calls    []string
}

func (f *fakeIn) Preview(_ context.Context, r livetransfer.InStartRequest) (livetransfer.InPreview, error) {
	f.gotStart = r
	if f.err != nil {
		return livetransfer.InPreview{}, f.err
	}
	return livetransfer.InPreview{SourceVersion: 170004, Report: livetransfer.Report{Digest: "d1", CanStart: true},
		Tables: []livetransfer.InTableReport{{Schema: "public", Name: "orders", Kind: "distributed", SizeBytes: 5 << 30, HasKey: true,
			Proposal: &livetransfer.InTableChoice{Schema: "public", Name: "orders", Kind: "distributed", Distribution: &livetransfer.InDistribution{Column: "id", BucketCount: 128}}}}}, nil
}
func (f *fakeIn) Start(_ context.Context, by livetransfer.Actor, r livetransfer.InStartRequest) (livetransfer.Summary, error) {
	f.gotStart, f.by = r, by
	if f.err != nil {
		return livetransfer.Summary{}, f.err
	}
	s := sample()
	s.Direction, s.Mode, s.State, s.Database = "in", "", livetransfer.StateReady, r.Database
	return s, nil
}
func (f *fakeIn) Report(_ context.Context, id int64) (livetransfer.InReport, error) {
	if f.err != nil {
		return livetransfer.InReport{}, f.err
	}
	lag := int64(1234)
	s := sample()
	s.Direction, s.Mode = "in", ""
	return livetransfer.InReport{Summary: s, Report: livetransfer.Report{Digest: "d1"}, LagBytes: &lag,
		Tables: []livetransfer.InTableReport{{Schema: "public", Name: "orders", Kind: "distributed", Path: "rowwise", PathReason: "referenced_by_foreign_key", State: "copied", RowsCopied: 10}},
		At:     time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)}, nil
}
func (f *fakeIn) Cutover(_ context.Context, id int64, r livetransfer.InCutoverRequest) (livetransfer.Summary, error) {
	f.gotCut = r
	if f.err != nil {
		return livetransfer.Summary{}, f.err
	}
	if r.Confirm != livetransfer.ConfirmWritersStopped {
		return livetransfer.Summary{}, livetransfer.ErrNotConfirmed
	}
	s := sample()
	s.Direction, s.Mode, s.State = "in", "", livetransfer.StateCutover
	return s, nil
}

func TestIncomingWithoutAServiceCannotPreviewOrStart(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	setTransfer(e, true)
	admin := e.token(auth.RoleAdmin)
	body := map[string]any{"databaseName": "app", "connectionId": 4}
	for _, p := range []string{"/api/v1/live-transfers/incoming/preview", "/api/v1/live-transfers/incoming"} {
		if w := e.do(req{method: "POST", path: p, bearer: admin, tls: true, body: body}); w.Code != 503 {
			t.Errorf("%s: %d %s", p, w.Code, w.Body.String())
		}
	}
	if w := e.do(req{method: "GET", path: "/api/v1/live-transfers/9/report", bearer: admin, tls: true}); w.Code != 404 {
		t.Errorf("report: %d", w.Code)
	}
}

func TestIncomingValidationAndMapping(t *testing.T) {
	f := &fakeIn{}
	e := newEnv(t, func(d *Deps) { d.LiveIn = f })
	e.initialize()
	setTransfer(e, true)
	admin := e.token(auth.RoleAdmin)
	bad := map[string]map[string]any{
		"no connection": {"databaseName": "app"},
		"no database":   {"connectionId": 4},
		"bad kind":      {"databaseName": "app", "connectionId": 4, "tables": []any{map[string]any{"schema": "public", "name": "a", "kind": "x"}}},
		"no table name": {"databaseName": "app", "connectionId": 4, "tables": []any{map[string]any{"schema": "public"}}},
		"extra member":  {"databaseName": "app", "connectionId": 4, "password": "x"},
	}
	for n, b := range bad {
		if w := e.do(req{method: "POST", path: "/api/v1/live-transfers/incoming", bearer: admin, tls: true, body: b}); w.Code != 400 && w.Code != 422 {
			t.Errorf("%s: %d %s", n, w.Code, w.Body.String())
		}
	}
	good := map[string]any{"databaseName": "app", "connectionId": 4, "acknowledge": []string{"insert_only:public.a"}, "preflightDigest": "d1",
		"tables": []any{map[string]any{"schema": "public", "name": "orders", "kind": "distributed", "distribution": map[string]any{"column": "id", "bucketCount": 64}}}}
	w := e.do(req{method: "POST", path: "/api/v1/live-transfers/incoming/preview", bearer: admin, tls: true, body: good})
	var pv map[string]any
	if json.Unmarshal(w.Body.Bytes(), &pv) != nil || w.Code != 200 || pv["sourceVersion"] != float64(170004) || !strings.Contains(w.Body.String(), `"canStart":true`) {
		t.Fatalf("preview: %d %s", w.Code, w.Body.String())
	}
	if len(f.gotStart.Tables) != 1 || f.gotStart.Tables[0].Distribution.BucketCount != 64 || f.gotStart.Digest != "d1" {
		t.Errorf("preview request: %+v", f.gotStart)
	}
	f.err = &livetransfer.PreflightError{Report: livetransfer.Report{Items: []livetransfer.Item{{ID: "tables_without_key", Severity: livetransfer.Acknowledge, Subject: "public.a"}}}}
	if w = e.do(req{method: "POST", path: "/api/v1/live-transfers/incoming/preview", bearer: admin, tls: true, body: good}); w.Code != 422 || !strings.Contains(w.Body.String(), "tables_without_key") {
		t.Errorf("preflight_failed: %d %s", w.Code, w.Body.String())
	}
	f.err = livetransfer.ErrStale
	if w = e.do(req{method: "POST", path: "/api/v1/live-transfers/incoming/preview", bearer: admin, tls: true, body: good}); w.Code != 409 || !strings.Contains(w.Body.String(), "preflight_stale") {
		t.Errorf("stale: %d %s", w.Code, w.Body.String())
	}
	f.err = livetransfer.ErrNoSource
	if w = e.do(req{method: "POST", path: "/api/v1/live-transfers/incoming/preview", bearer: admin, tls: true, body: good}); w.Code != 400 && w.Code != 422 || !strings.Contains(w.Body.String(), "/connectionId") {
		t.Errorf("no source: %d %s", w.Code, w.Body.String())
	}
}

func TestIncomingReportAndCutover(t *testing.T) {
	f := &fakeIn{}
	e := newEnv(t, func(d *Deps) { d.LiveIn = f })
	e.initialize()
	setTransfer(e, true)
	admin := e.token(auth.RoleAdmin)
	w := e.do(req{method: "GET", path: "/api/v1/live-transfers/9/report", bearer: admin, tls: true})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"path":"rowwise"`) || !strings.Contains(w.Body.String(), `"pathReason":"referenced_by_foreign_key"`) || !strings.Contains(w.Body.String(), `"lagBytes":1234`) {
		t.Errorf("report: %d %s", w.Code, w.Body.String())
	}
	path := "/api/v1/live-transfers/9/cutover"
	w = e.do(req{method: "POST", path: path, bearer: admin, tls: true, body: map[string]any{"confirm": "yes"}})
	if w.Code != 422 || !strings.Contains(w.Body.String(), "acknowledgement_missing") || !strings.Contains(w.Body.String(), "/confirm") {
		t.Errorf("wrong confirm: %d %s", w.Code, w.Body.String())
	}
	w = e.do(req{method: "POST", path: path, bearer: admin, tls: true, body: map[string]any{"confirm": livetransfer.ConfirmWritersStopped, "verification": "none"}})
	if w.Code != 400 && w.Code != 422 {
		t.Errorf("verification none: %d %s", w.Code, w.Body.String())
	}
	w = e.do(req{method: "POST", path: path, bearer: admin, tls: true, body: map[string]any{"confirm": livetransfer.ConfirmWritersStopped}})
	if w.Code != 200 || f.gotCut.Verification != "counts" || !strings.Contains(w.Body.String(), `"state":"cutover"`) {
		t.Errorf("cutover: %d %s %+v", w.Code, w.Body.String(), f.gotCut)
	}
	f.err = livetransfer.ErrNotStreaming
	w = e.do(req{method: "POST", path: path, bearer: admin, tls: true, body: map[string]any{"confirm": livetransfer.ConfirmWritersStopped, "verification": "checksums"}})
	if w.Code != 409 || !strings.Contains(w.Body.String(), "transfer_not_ready") {
		t.Errorf("not streaming: %d %s", w.Code, w.Body.String())
	}
	// a reader may read the report and may not cut over
	ro := e.token(auth.RoleOps)
	f.err = nil
	if w = e.do(req{method: "GET", path: "/api/v1/live-transfers/9/report", bearer: ro, tls: true}); w.Code != 200 {
		t.Errorf("ops report: %d", w.Code)
	}
	if w = e.do(req{method: "POST", path: path, bearer: ro, tls: true, body: map[string]any{"confirm": livetransfer.ConfirmWritersStopped}}); w.Code != 403 {
		t.Errorf("ops cutover: %d", w.Code)
	}
}

func (f *fakeIn) Pause(_ context.Context, id int64) (livetransfer.Summary, error) {
	f.calls = append(f.calls, "pause")
	if f.err != nil {
		return livetransfer.Summary{}, f.err
	}
	s := sample()
	s.Direction, s.Mode, s.State = "in", "", livetransfer.StatePaused
	return s, nil
}
func (f *fakeIn) Resume(_ context.Context, id int64) (livetransfer.Summary, error) {
	f.calls = append(f.calls, "resume")
	if f.err != nil {
		return livetransfer.Summary{}, f.err
	}
	s := sample()
	s.Direction, s.Mode, s.State = "in", "", livetransfer.StateStreaming
	return s, nil
}

func TestIncomingPauseResumeAndTheNotValidAcknowledgement(t *testing.T) {
	f := &fakeIn{}
	e := newEnv(t, func(d *Deps) { d.LiveIn = f })
	e.initialize()
	setTransfer(e, true)
	admin := e.token(auth.RoleAdmin)
	w := e.do(req{method: "POST", path: "/api/v1/live-transfers/9/pause", bearer: admin, tls: true})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"paused"`) {
		t.Errorf("pause: %d %s", w.Code, w.Body.String())
	}
	w = e.do(req{method: "POST", path: "/api/v1/live-transfers/9/resume", bearer: admin, tls: true})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"streaming"`) {
		t.Errorf("resume: %d %s", w.Code, w.Body.String())
	}
	f.err = problem.New(problem.TransferNotReady, "not paused")
	if w = e.do(req{method: "POST", path: "/api/v1/live-transfers/9/resume", bearer: admin, tls: true}); w.Code != 409 || !strings.Contains(w.Body.String(), "transfer_not_ready") {
		t.Errorf("resume refused: %d %s", w.Code, w.Body.String())
	}
	f.err = nil
	if w = e.do(req{method: "POST", path: "/api/v1/live-transfers/9/pause", bearer: e.token(auth.RoleOps), tls: true}); w.Code != 403 {
		t.Errorf("ops pause: %d", w.Code)
	}
	// the acknowledgement of a foreign key that stays NOT VALID has the form not_valid_constraints:<name>
	path := "/api/v1/live-transfers/9/cutover"
	w = e.do(req{method: "POST", path: path, bearer: admin, tls: true, body: map[string]any{"confirm": livetransfer.ConfirmWritersStopped, "acknowledge": []string{"anything"}}})
	if w.Code != 400 && w.Code != 422 {
		t.Errorf("bad acknowledgement: %d %s", w.Code, w.Body.String())
	}
	w = e.do(req{method: "POST", path: path, bearer: admin, tls: true, body: map[string]any{"confirm": livetransfer.ConfirmWritersStopped, "acknowledge": []string{"not_valid_constraints:orders_fk"}}})
	if w.Code != 200 || len(f.gotCut.Acknowledge) != 1 || f.gotCut.Acknowledge[0] != "not_valid_constraints:orders_fk" {
		t.Errorf("acknowledged cutover: %d %s %+v", w.Code, w.Body.String(), f.gotCut)
	}
	// a table may be marked as a ledger table; a mode that is not known is refused
	good := map[string]any{"databaseName": "app", "connectionId": 4, "tables": []any{map[string]any{"schema": "public", "name": "orders", "ledger": "append_only"}}}
	if w = e.do(req{method: "POST", path: "/api/v1/live-transfers/incoming/preview", bearer: admin, tls: true, body: good}); w.Code != 200 || f.gotStart.Tables[0].Ledger != "append_only" {
		t.Errorf("ledger choice: %d %s %+v", w.Code, w.Body.String(), f.gotStart.Tables)
	}
	good["tables"] = []any{map[string]any{"schema": "public", "name": "orders", "ledger": "sealed"}}
	if w = e.do(req{method: "POST", path: "/api/v1/live-transfers/incoming/preview", bearer: admin, tls: true, body: good}); w.Code != 400 && w.Code != 422 {
		t.Errorf("ledger mode: %d %s", w.Code, w.Body.String())
	}
}
