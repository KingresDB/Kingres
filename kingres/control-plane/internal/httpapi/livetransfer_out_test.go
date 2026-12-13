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
)

type fakeOut struct {
	list    []livetransfer.Summary
	get     error
	abandon error
	gotAb   livetransfer.AbandonRequest
	rotate  error
	rotated int64
	seqRes  livetransfer.SyncResult
	seqErr  error
	seqFor  int64
}

func (f *fakeOut) List(context.Context) ([]livetransfer.Summary, error) { return f.list, nil }
func (f *fakeOut) Get(_ context.Context, id int64) (livetransfer.Summary, error) {
	if f.get != nil {
		return livetransfer.Summary{}, f.get
	}
	return f.list[0], nil
}
func (f *fakeOut) Start(context.Context, livetransfer.Actor, livetransfer.StartRequest) (livetransfer.Summary, error) {
	return livetransfer.Summary{}, livetransfer.ErrUnavailable
}
func (f *fakeOut) Abandon(_ context.Context, id int64, r livetransfer.AbandonRequest) (livetransfer.Summary, error) {
	f.gotAb = r
	if f.abandon != nil {
		return livetransfer.Summary{}, f.abandon
	}
	s := f.list[0]
	s.State = livetransfer.StateAbandoning
	return s, nil
}

func sample() livetransfer.Summary {
	at := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	c := int64(4)
	return livetransfer.Summary{ID: 9, Direction: "out", Mode: "push", Database: "app", Connection: &c, State: livetransfer.StateCopying, CreatedBy: "alice", CreatedAt: at, UpdatedAt: at}
}

func TestOutTransfersWithoutAServiceAreEmptyAndCannotStart(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	setTransfer(e, true)
	admin := e.token(auth.RoleAdmin)
	w := e.do(req{method: "GET", path: "/api/v1/live-transfers", bearer: admin, tls: true})
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"items":[]}` {
		t.Errorf("list: %d %s", w.Code, w.Body.String())
	}
	w = e.do(req{method: "GET", path: "/api/v1/live-transfers/9", bearer: admin, tls: true})
	if w.Code != 404 {
		t.Errorf("get: %d", w.Code)
	}
	body := map[string]any{"databaseName": "app", "mode": "push", "connectionId": 4, "acknowledge": []string{"trusted_target"}}
	w = e.do(req{method: "POST", path: "/api/v1/live-transfers", bearer: admin, tls: true, body: body})
	if w.Code != 503 {
		t.Errorf("start: %d %s", w.Code, w.Body.String())
	}
}

func TestOutTransferStartValidation(t *testing.T) {
	f := &fakeOut{list: []livetransfer.Summary{sample()}}
	e := newEnv(t, func(d *Deps) { d.LiveOut = f })
	e.initialize()
	setTransfer(e, true)
	admin := e.token(auth.RoleAdmin)
	cases := map[string]map[string]any{
		"pull":           {"databaseName": "app", "mode": "pull", "connectionId": 4, "acknowledge": []string{}},
		"no connection":  {"databaseName": "app", "mode": "push", "acknowledge": []string{}},
		"no acknowledge": {"databaseName": "app", "mode": "push", "connectionId": 4},
		"empty database": {"databaseName": "", "mode": "push", "connectionId": 4, "acknowledge": []string{}},
	}
	want := map[string]string{"pull": "mode_not_available", "no connection": "/connectionId", "no acknowledge": "/acknowledge", "empty database": "/databaseName"}
	for name, body := range cases {
		w := e.do(req{method: "POST", path: "/api/v1/live-transfers", bearer: admin, tls: true, body: body})
		if w.Code != 400 || !strings.Contains(w.Body.String(), want[name]) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	// a member the schema does not have is refused by the strict body
	w := e.do(req{method: "POST", path: "/api/v1/live-transfers", bearer: admin, tls: true,
		body: map[string]any{"databaseName": "app", "mode": "push", "connectionId": 4, "acknowledge": []string{}, "password": "x"}})
	if w.Code != 400 {
		t.Errorf("extra member: %d", w.Code)
	}
}

func TestOutTransferListGetAbandon(t *testing.T) {
	f := &fakeOut{list: []livetransfer.Summary{sample()}}
	e := newEnv(t, func(d *Deps) { d.LiveOut = f })
	e.initialize()
	setTransfer(e, true)
	admin := e.token(auth.RoleAdmin)
	w := e.do(req{method: "GET", path: "/api/v1/live-transfers", bearer: admin, tls: true})
	var l struct{ Items []map[string]any }
	if err := json.Unmarshal(w.Body.Bytes(), &l); err != nil || w.Code != 200 || len(l.Items) != 1 || l.Items[0]["state"] != "copying" || l.Items[0]["mode"] != "push" || l.Items[0]["expiresAt"] != nil {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	// no body is the defaults; a body is strict
	w = e.do(req{method: "POST", path: "/api/v1/live-transfers/9/abandon", bearer: admin, tls: true})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"abandoning"`) || f.gotAb.RemoveTargetTables {
		t.Errorf("abandon: %d %s", w.Code, w.Body.String())
	}
	w = e.do(req{method: "POST", path: "/api/v1/live-transfers/9/abandon", bearer: admin, tls: true, body: map[string]any{"removeTargetTables": true, "dropUntrackedSlots": []string{"pg_1_sync_2_3"}}})
	if w.Code != 200 || !f.gotAb.RemoveTargetTables || len(f.gotAb.DropUntrackedSlots) != 1 {
		t.Errorf("abandon with body: %d %s %+v", w.Code, w.Body.String(), f.gotAb)
	}
	w = e.do(req{method: "POST", path: "/api/v1/live-transfers/9/abandon", bearer: admin, tls: true, body: map[string]any{"removeEverything": true}})
	if w.Code != 400 {
		t.Errorf("unknown member: %d", w.Code)
	}
	f.gotAb = livetransfer.AbandonRequest{}
	w = e.do(req{method: "POST", path: "/api/v1/live-transfers/9/abandon", bearer: admin, tls: true, body: map[string]any{"removeTargetTables": true, "targetGone": true}})
	if w.Code != 422 || f.gotAb.TargetGone || f.gotAb.RemoveTargetTables {
		t.Errorf("removeTargetTables with targetGone: %d %s %+v", w.Code, w.Body.String(), f.gotAb)
	}
	f.abandon = livetransfer.ErrEnded
	if w = e.do(req{method: "POST", path: "/api/v1/live-transfers/9/abandon", bearer: admin, tls: true}); w.Code != 409 {
		t.Errorf("ended: %d", w.Code)
	}
	f.get = livetransfer.ErrNotFound
	if w = e.do(req{method: "GET", path: "/api/v1/live-transfers/9", bearer: admin, tls: true}); w.Code != 404 {
		t.Errorf("get missing: %d", w.Code)
	}
	if w = e.do(req{method: "GET", path: "/api/v1/live-transfers/0", bearer: admin, tls: true}); w.Code != 404 {
		t.Errorf("id 0: %d", w.Code)
	}
}

func TestLiveOutErrMapping(t *testing.T) {
	rep := livetransfer.Report{Items: []livetransfer.Item{
		{ID: livetransfer.ItemWALLevel, Severity: livetransfer.Blocker, Subject: "group 1", Detail: "wal_level is replica"},
		{ID: livetransfer.ItemTrustedTarget, Severity: livetransfer.Acknowledge, Subject: "target"},
		{ID: livetransfer.ItemColumnarOrder, Severity: livetransfer.Acknowledge, Given: true},
		{ID: livetransfer.ItemTruncateNotCarried, Severity: livetransfer.Note},
	}}
	err := liveOutErr(&livetransfer.PreflightError{Report: rep})
	b, _ := json.Marshal(err)
	s := string(b)
	for _, want := range []string{`"code":"preflight_failed"`, `wal_level_not_logical`, `trusted_target`} {
		if !strings.Contains(s, want) {
			t.Errorf("%s missing from %s", want, s)
		}
	}
	for _, bad := range []string{"columnar_order", "truncate_not_carried"} {
		if strings.Contains(s, bad) {
			t.Errorf("%s listed: %s", bad, s)
		}
	}
	for e, code := range map[error]string{livetransfer.ErrStale: "preflight_stale", livetransfer.ErrActive: "transfer_in_progress", livetransfer.ErrEnded: `"conflict"`,
		livetransfer.ErrUnavailable: "service_unavailable", livetransfer.ErrNotFound: "not_found", livetransfer.ErrNoConnection: "validation_failed"} {
		b, _ := json.Marshal(liveOutErr(e))
		if !strings.Contains(string(b), code) {
			t.Errorf("%v: %s", e, b)
		}
	}
}

func (f *fakeOut) RotateSecret(_ context.Context, id int64) (livetransfer.Summary, error) {
	f.rotated = id
	if f.rotate != nil {
		return livetransfer.Summary{}, f.rotate
	}
	return f.list[0], nil
}

func TestRotateLiveTransferSecret(t *testing.T) {
	f := &fakeOut{list: []livetransfer.Summary{sample()}}
	e := newEnv(t, func(d *Deps) { d.LiveOut = f })
	e.initialize()
	setTransfer(e, true)
	admin := e.token(auth.RoleAdmin)
	path := "/api/v1/live-transfers/9/secret-rotations"
	w := e.do(req{method: "POST", path: path, bearer: admin, tls: true})
	if w.Code != 200 || f.rotated != 9 || !strings.Contains(w.Body.String(), `"state":"copying"`) || strings.Contains(w.Body.String(), "password") {
		t.Fatalf("rotate: %d %s", w.Code, w.Body.String())
	}
	cases := []struct {
		err  error
		code int
		prob string
	}{
		{livetransfer.ErrNotFound, 404, "not_found"},
		{livetransfer.ErrNotRotatable, 409, "conflict"},
		{livetransfer.ErrRotationStale, 409, "conflict"},
		{livetransfer.ErrOldRoleRemoved, 409, "conflict"},
		{livetransfer.ErrOldRoleStays, 409, "conflict"},
		{livetransfer.ErrTargetUnreachable, 409, "target_unreachable"},
	}
	for _, c := range cases {
		f.rotate = c.err
		w = e.do(req{method: "POST", path: path, bearer: admin, tls: true})
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.prob) {
			t.Errorf("%v: %d %s", c.err, w.Code, w.Body.String())
		}
	}
	// only an administrator, and not over plain HTTP
	if w = e.do(req{method: "POST", path: path, bearer: e.token(auth.RoleOps), tls: true}); w.Code != 403 {
		t.Errorf("viewer: %d", w.Code)
	}
	if w = e.do(req{method: "POST", path: "/api/v1/live-transfers/0/secret-rotations", bearer: admin, tls: true}); w.Code != 404 {
		t.Errorf("id 0: %d", w.Code)
	}
}

func TestRotateWithoutAServiceIsNotFound(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	setTransfer(e, true)
	if w := e.do(req{method: "POST", path: "/api/v1/live-transfers/9/secret-rotations", bearer: e.token(auth.RoleAdmin), tls: true}); w.Code != 404 {
		t.Errorf("%d", w.Code)
	}
}

func TestABusyAbandonIsAConflictWithAReason(t *testing.T) {
	f := &fakeOut{list: []livetransfer.Summary{sample()}, abandon: livetransfer.ErrBusy}
	e := newEnv(t, func(d *Deps) { d.LiveOut = f })
	e.initialize()
	setTransfer(e, true)
	w := e.do(req{method: "POST", path: "/api/v1/live-transfers/9/abandon", bearer: e.token(auth.RoleAdmin), tls: true})
	if w.Code != 409 || !strings.Contains(w.Body.String(), "task of this transfer is running") {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}

func TestARefusedRotationIsAConflictWithItsReason(t *testing.T) {
	f := &fakeOut{list: []livetransfer.Summary{sample()}, rotate: &livetransfer.RefusedError{Reason: "a secret of the transfer cannot be used (credential_missing)"}}
	e := newEnv(t, func(d *Deps) { d.LiveOut = f })
	e.initialize()
	setTransfer(e, true)
	w := e.do(req{method: "POST", path: "/api/v1/live-transfers/9/secret-rotations", bearer: e.token(auth.RoleAdmin), tls: true})
	if w.Code != 409 || !strings.Contains(w.Body.String(), "credential_missing") {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}

func (f *fakeOut) SetSequences(_ context.Context, id int64) (livetransfer.Summary, livetransfer.SyncResult, time.Time, error) {
	f.seqFor = id
	return f.list[0], f.seqRes, time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC), f.seqErr
}

func TestSetLiveTransferSequences(t *testing.T) {
	f := &fakeOut{list: []livetransfer.Summary{sample()}, seqRes: livetransfer.SyncResult{Results: []livetransfer.SequenceResult{
		{Name: "public.a_seq", Outcome: livetransfer.SeqSet, Value: 1300}, {Name: "public.b_seq", Outcome: livetransfer.SeqFailed, Detail: "permission denied"}}}}
	e := newEnv(t, func(d *Deps) { d.LiveOut = f })
	e.initialize()
	setTransfer(e, true)
	admin := e.token(auth.RoleAdmin)
	path := "/api/v1/live-transfers/9/sequence-settings"
	w := e.do(req{method: "POST", path: path, bearer: admin, tls: true})
	body := w.Body.String()
	if w.Code != 200 || f.seqFor != 9 || !strings.Contains(body, `"ok":false`) || !strings.Contains(body, `"outcome":"failed"`) || !strings.Contains(body, `"value":1300`) {
		t.Fatalf("%d %s", w.Code, body)
	}
	f.seqRes = livetransfer.SyncResult{}
	if w := e.do(req{method: "POST", path: path, bearer: admin, tls: true}); w.Code != 200 || !strings.Contains(w.Body.String(), `"ok":true`) || !strings.Contains(w.Body.String(), `"results":[]`) {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
	for err, code := range map[error]int{livetransfer.ErrSequencesNotNow: 409, livetransfer.ErrTargetUnreachable: 409, livetransfer.ErrNotFound: 404} {
		f.seqErr = err
		if w := e.do(req{method: "POST", path: path, bearer: admin, tls: true}); w.Code != code {
			t.Errorf("%v: %d %s", err, w.Code, w.Body.String())
		}
	}
	f.seqErr = nil
	if w := e.do(req{method: "POST", path: path, bearer: e.token(auth.RoleReadonly), tls: true}); w.Code != 403 {
		t.Errorf("a viewer: %d", w.Code)
	}
}

// The target addresses of a start are checked like the addresses of the network rules: host bits are refused with the network to write, a word that is not an address
// is refused, and good addresses pass the validation (the answer is then the one of a server that has no instance to run the start).
func TestOutTransferStartTargetAddresses(t *testing.T) {
	f := &fakeOut{list: []livetransfer.Summary{sample()}}
	e := newEnv(t, func(d *Deps) { d.LiveOut = f })
	e.initialize()
	setTransfer(e, true)
	admin := e.token(auth.RoleAdmin)
	start := func(addrs any) (int, string) {
		w := e.do(req{method: "POST", path: "/api/v1/live-transfers", bearer: admin, tls: true,
			body: map[string]any{"databaseName": "app", "mode": "push", "connectionId": 4, "acknowledge": []string{}, "targetAddresses": addrs}})
		return w.Code, w.Body.String()
	}
	code, body := start([]string{"198.51.100.5/24", "all", "203.0.113.7"})
	if code != 400 || !strings.Contains(body, "/targetAddresses/0") || !strings.Contains(body, "198.51.100.0/24") || !strings.Contains(body, "/targetAddresses/1") || strings.Contains(body, "/targetAddresses/2") {
		t.Errorf("bad addresses: %d %s", code, body)
	}
	for _, good := range [][]string{{"203.0.113.7", "198.51.100.0/24"}, {}} {
		if code, body = start(good); code == 400 {
			t.Errorf("%v was refused: %s", good, body)
		}
	}
}
