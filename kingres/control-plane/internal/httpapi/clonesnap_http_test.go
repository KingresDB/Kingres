// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// fakeCloneSnapshot keeps the document in memory and checks it like internal/ops does.
type fakeCloneSnapshot struct {
	cur  clonesnap.Settings
	fail error
}

func (f *fakeCloneSnapshot) CloneSnapshotSettings(context.Context) (clonesnap.Settings, error) {
	return f.cur, f.fail
}

func (f *fakeCloneSnapshot) UpdateCloneSnapshotSettings(_ context.Context, u clonesnap.Update) (clonesnap.Settings, clonesnap.Settings, error) {
	if f.fail != nil {
		return clonesnap.Settings{}, clonesnap.Settings{}, f.fail
	}
	next := f.cur.Apply(u)
	if bad := next.Validate(); len(bad) > 0 {
		return clonesnap.Settings{}, clonesnap.Settings{}, problem.Validation("The settings are invalid.", problem.FieldError{Field: bad[0].Path, Message: bad[0].Message, Code: bad[0].Code})
	}
	before := f.cur
	f.cur = next
	return before, next, nil
}

func TestCloneSnapshotSettingsMatchTheContractAndTheRoles(t *testing.T) {
	fake := &fakeCloneSnapshot{cur: clonesnap.Default()}
	e := newEnv(t, func(d *Deps) { d.CloneSnapshot = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	admin, ops, ro := e.token(auth.RoleAdmin), e.token(auth.RoleOps), e.token(auth.RoleReadonly)

	// The read needs the role readonly; the answer matches the schema; the leader answers it.
	w := e.do(req{method: "GET", path: "/api/v1/settings/clone-snapshot", bearer: ro})
	if w.Code != 200 {
		t.Fatalf("getCloneSnapshotSettings: %d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("getCloneSnapshotSettings", "200", w.Body.Bytes()); err != nil {
		t.Errorf("the answer does not match the contract: %v\n%s", err, w.Body.String())
	}
	var got clonesnap.Settings
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Clone.Enabled || got.DatabaseSnapshots.Enabled || got.TableSnapshots.Enabled {
		t.Errorf("the three parts must be off at the start: %+v %v", got, err)
	}
	if !forwardsToLeader(operationOf(t, "getCloneSnapshotSettings")) || !forwardsToLeader(operationOf(t, "updateCloneSnapshotSettings")) {
		t.Error("the settings are not run by the leader")
	}
	if w := e.do(req{method: "GET", path: "/api/v1/settings/clone-snapshot"}); w.Code != 401 {
		t.Errorf("without a sign-in: %d", w.Code)
	}

	// The change needs the role admin and answers the settings after it.
	body := map[string]any{"clone": map[string]any{"enabled": true, "maxClosedSeconds": 600}, "tableSnapshots": map[string]any{"maxPerTable": 4}}
	for name, tok := range map[string]string{"ops": ops, "readonly": ro} {
		if w := e.do(req{method: "PUT", path: "/api/v1/settings/clone-snapshot", bearer: tok, body: body}); w.Code != 403 {
			t.Errorf("a change with the role %s: %d", name, w.Code)
		}
	}
	if fake.cur != clonesnap.Default() {
		t.Fatal("a refused role changed the settings")
	}
	w = e.do(req{method: "PUT", path: "/api/v1/settings/clone-snapshot", bearer: admin, body: body})
	if w.Code != 200 {
		t.Fatalf("updateCloneSnapshotSettings: %d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("updateCloneSnapshotSettings", "200", w.Body.Bytes()); err != nil {
		t.Error(err)
	}
	if !fake.cur.Clone.Enabled || fake.cur.Clone.MaxClosedSeconds != 600 || fake.cur.TableSnapshots.MaxPerTable != 4 || fake.cur.DatabaseSnapshots.Enabled {
		t.Errorf("the update that reached the service: %+v", fake.cur)
	}

	// A body that is not in the schema, an empty body and a value out of its range are 400 validation_failed, and the settings stay.
	keep := fake.cur
	for name, b := range map[string]any{
		"unknown group":  map[string]any{"nonsense": 1},
		"unknown member": map[string]any{"clone": map[string]any{"turbo": true}},
		"empty":          map[string]any{},
		"out of range":   map[string]any{"clone": map[string]any{"quietSeconds": 1}},
		"wrong type":     map[string]any{"clone": map[string]any{"enabled": "yes"}},
	} {
		w := e.do(req{method: "PUT", path: "/api/v1/settings/clone-snapshot", bearer: admin, body: b})
		if w.Code != 400 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if fake.cur != keep {
		t.Fatalf("a refused change stored something: %+v", fake.cur)
	}

	// The audit event names what changed, with the old and the new value.
	var sb strings.Builder
	for _, ev := range e.audit.Events() {
		b, _ := json.Marshal(ev)
		sb.Write(b)
	}
	got2 := sb.String()
	for _, want := range []string{"updateCloneSnapshotSettings", "clone.enabled", "clone.maxClosedSeconds", "tableSnapshots.maxPerTable"} {
		if !strings.Contains(got2, want) {
			t.Errorf("the audit log lacks %s: %s", want, got2)
		}
	}
}

func TestCloneSnapshotSettingsProblemsPassThroughAndAServerWithoutOpsAnswersUnsupported(t *testing.T) {
	fake := &fakeCloneSnapshot{cur: clonesnap.Default(), fail: problem.New(problem.ServiceUnavailable, "the system database is stopped")}
	e := newEnv(t, func(d *Deps) { d.CloneSnapshot = fake })
	e.initialize()
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/settings/clone-snapshot", bearer: e.token(auth.RoleReadonly)}), 503, "service_unavailable")
	e2 := newEnv(t)
	e2.initialize()
	wantProblem(t, e2.do(req{method: "GET", path: "/api/v1/settings/clone-snapshot", bearer: e2.token(auth.RoleReadonly)}), 422, "unsupported_operation")
}
