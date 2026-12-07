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
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// restoreFake answers the four operations of the restores; the validation of the request is the real one of the planner.
type restoreFake struct {
	planReq        restoreplan.Request
	startReq       service.RestoreRequest
	restoreActor   string
	restoreFail    error
	restoreStarted int
	ended          []string
}

func (f *restoreFake) PlanRestore(_ context.Context, req restoreplan.Request) (restoreplan.Plan, error) {
	f.planReq = req
	if err := req.Validate(); err != nil {
		return restoreplan.Plan{}, err
	}
	if f.restoreFail != nil {
		return restoreplan.Plan{}, f.restoreFail
	}
	var p restoreplan.Plan
	p.Digest, p.Kind, p.Target, p.Request = "d1", req.Kind, req.Target, req
	p.Groups = []restoreplan.GroupPlan{{GroupID: 0, SystemIdentifier: "7714", Backups: []string{"20261201T121852Z-F"}, WALRange: restoreplan.WALRange{First: "000000010000000000000005", Last: "000000010000000000000008", Count: 4},
		ArchiveComplete: true, Target: restoreplan.GroupTarget{Kind: "name", Value: "rp-1", Timeline: 1}}}
	p.Servers = []restoreplan.ServerPlan{{ServerID: "s1", DiskFreeBytes: -1, Terms: map[string]int64{"D": 1, "C": 2, "W": 3, "O": 0}}}
	p.Rewinds.LedgerChains = []string{}
	p.Confirmations = []string{"planDigest"}
	p.Refusals = []restoreplan.PlanRefusal{}
	return p, nil
}

func (f *restoreFake) StartRestore(_ context.Context, req service.RestoreRequest, actor string) (task.Task, int64, error) {
	f.startReq, f.restoreActor = req, actor
	if err := req.Validate(); err != nil {
		return task.Task{}, 0, err
	}
	if req.PlanDigest == "" {
		return task.Task{}, 0, &service.ValidationError{Field: "planDigest", Message: "send the digest of the plan"}
	}
	if f.restoreFail != nil {
		return task.Task{}, 0, f.restoreFail
	}
	f.restoreStarted++
	return backupFakeTask("backup.restore."+req.Kind, "cluster", "backup-restore"), 5, nil
}

func (f *restoreFake) ResumeRestore(_ context.Context, id int64, actor string) error {
	f.ended = append(f.ended, "resume:"+actor)
	return f.restoreFail
}

func (f *restoreFake) RollbackRestore(_ context.Context, id int64, confirm, actor string) (task.Task, error) {
	f.ended = append(f.ended, "rollback:"+confirm)
	return backupFakeTask("backup.restore.rollback", "cluster", "backup-restore"), f.restoreFail
}

func (f *restoreFake) TakeOverRestore(_ context.Context, id int64, confirm, actor string) error {
	f.ended = append(f.ended, "takeover:"+confirm)
	return f.restoreFail
}

func (f *restoreFake) CleanupRestore(_ context.Context, id int64, confirm, actor string) (task.Task, error) {
	f.ended = append(f.ended, "cleanup:"+confirm)
	return backupFakeTask("backup.restore.cleanup", "cluster", "backup-restore"), f.restoreFail
}

func (f *restoreFake) Restores(context.Context, int, string) (service.Page[map[string]any], error) {
	return service.Page[map[string]any]{Items: []map[string]any{f.row()}}, nil
}

func (f *restoreFake) Restore(_ context.Context, id int64) (map[string]any, error) {
	if id != 5 {
		return nil, service.ErrNotFound
	}
	return f.row(), nil
}

func (f *restoreFake) row() map[string]any {
	return map[string]any{"id": 5, "taskId": 41, "kind": "table", "state": "completed", "createdAt": time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC), "requestedBy": "tester",
		"report": map[string]any{"report": map[string]any{"tables": []map[string]any{{"rows": 3}}}}}
}

func TestTheRestoreOperationsMatchTheContractAndTheRoles(t *testing.T) {
	fake := &fakeBackup{}
	e := newEnv(t, func(d *Deps) { d.Backup = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	ro, opsTok := e.token(auth.RoleReadonly), e.token(auth.RoleOps)
	table := map[string]any{"kind": "table", "target": map[string]any{"type": "restorePoint", "restorePointId": 3}, "database": "shop", "table": "orders", "newName": "orders_old"}
	with := func(k string, v any) map[string]any {
		out := map[string]any{}
		for a, b := range table {
			out[a] = b
		}
		if v == nil {
			delete(out, k)
		} else {
			out[k] = v
		}
		return out
	}

	w := e.do(req{method: "POST", path: "/api/v1/backup/restores/plan", bearer: opsTok, body: table})
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body.String())
	}
	if err := chk.validateSchema("RestorePlan", w.Body.Bytes()); err != nil {
		t.Errorf("the plan: %v", err)
	}
	if fake.planReq.Kind != "table" || fake.planReq.Table != "orders" || fake.planReq.Target.RestorePointID == nil || *fake.planReq.Target.RestorePointID != 3 {
		t.Errorf("what the handler passed on: %+v", fake.planReq)
	}
	if w := e.do(req{method: "POST", path: "/api/v1/backup/restores/plan", bearer: ro, body: table}); w.Code != 403 {
		t.Errorf("a plan by a readonly role: %d", w.Code)
	}

	start := with("planDigest", "d1")
	w = e.do(req{method: "POST", path: "/api/v1/backup/restores", bearer: opsTok, body: start})
	if w.Code != 202 {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	if err := chk.validateSchema("Task", w.Body.Bytes()); err != nil {
		t.Errorf("the task: %v", err)
	}
	if fake.startReq.PlanDigest != "d1" || fake.restoreActor == "" {
		t.Errorf("start: %+v actor %q", fake.startReq, fake.restoreActor)
	}
	if !forwardsToLeader(operationOf(t, "startRestore")) {
		t.Error("startRestore is not forwarded to the leader")
	}
	// M8 of the review: the handler says whether the caller is an administrator (the task checks the right to read what is restored for everyone else); a body never says it
	if fake.startReq.Admin {
		t.Error("an operator was passed on as an administrator")
	}
	start["admin"] = true
	if w := e.do(req{method: "POST", path: "/api/v1/backup/restores", bearer: opsTok, body: start}); w.Code != 400 && w.Code != 202 || fake.startReq.Admin {
		t.Errorf("a body that says admin: %d admin %v", w.Code, fake.startReq.Admin)
	}
	delete(start, "admin")
	if w := e.do(req{method: "POST", path: "/api/v1/backup/restores", bearer: e.token(auth.RoleAdmin), body: start}); w.Code != 202 || !fake.startReq.Admin {
		t.Errorf("an administrator: %d admin %v", w.Code, fake.startReq.Admin)
	}

	// the restore of an instance or a cluster is the administrator's, whatever the role of the operation says
	for _, kind := range []string{"instance", "cluster"} {
		body := map[string]any{"kind": kind, "target": map[string]any{"type": "latest"}, "groupId": 0, "planDigest": "d1"}
		before := fake.restoreStarted
		if w := e.do(req{method: "POST", path: "/api/v1/backup/restores", bearer: opsTok, body: body}); w.Code != 403 {
			t.Errorf("%s by ops: %d %s", kind, w.Code, w.Body.String())
		}
		if fake.restoreStarted != before {
			t.Errorf("a restore of a %s was started by an operator", kind)
		}
	}

	for _, p := range []string{"/api/v1/backup/restores", "/api/v1/backup/restores/5"} {
		w := e.do(req{path: p, bearer: ro})
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", p, w.Code, w.Body.String())
		}
		name := "RestorePage"
		if p == "/api/v1/backup/restores/5" {
			name = "Restore"
		}
		if err := chk.validateSchema(name, w.Body.Bytes()); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	if w := e.do(req{path: "/api/v1/backup/restores/6", bearer: ro}); w.Code != 404 {
		t.Errorf("a restore that is not there: %d", w.Code)
	}

	t.Run("problems", func(t *testing.T) {
		for _, c := range []struct {
			name, path string
			body       any
			fail       error
			code       int
			problem    string
		}{
			{"no digest", "", with("planDigest", nil), nil, 400, "validation_failed"},
			{"a member the contract does not have", "", with("overwrite", true), nil, 400, "validation_failed"},
			{"the new name is the old one", "", with("newName", "orders"), nil, 400, "validation_failed"},
			{"a plan that is stale", "", start, service.ErrPlanStale, 409, "plan_stale"},
			{"a restore under way", "", start, service.ErrRestoreInProgress, 409, "restore_in_progress"},
			{"a name that is taken", "", start, service.ErrNewNameExists, 409, "new_name_exists"},
			{"no room", "", start, &service.ScratchNoRoomError{Text: "server s1 has 1 byte free"}, 409, "scratch_no_room"},
			{"a gap in the archive", "", start, &restoreplan.Refusal{Code: restoreplan.CodeArchiveGap, Text: "the segment 000000010000000000000007 is not in the archive"}, 409, "archive_gap"},
			{"a group that has no server", "", start, &restoreplan.Refusal{Code: restoreplan.CodeTopologyChanged, Text: "group 2 has no server now"}, 409, "topology_changed"},
			{"a target the kind does not allow", "", start, &restoreplan.Refusal{Code: restoreplan.CodeTargetNotAllowed, Text: "a cluster is restored only to a restore point"}, 422, "target_not_allowed"},
			{"no backup lies before the target", "", start, &restoreplan.Refusal{Code: restoreplan.CodeNoBackup, Text: "no backup"}, 422, "target_not_allowed"},
			{"the feature is off", "", start, service.ErrDisabled, 409, "backup_disabled"},
			{"not built", "", start, service.ErrUnsupported, 422, "unsupported_operation"},
			{"the plan of a cluster to a time", "/plan", map[string]any{"kind": "cluster", "target": map[string]any{"type": "time", "time": "2026-12-01T10:00:00Z"}}, &restoreplan.Refusal{Code: restoreplan.CodeTargetNotAllowed, Text: "x"}, 422, "target_not_allowed"},
			{"the plan of a bad time", "/plan", map[string]any{"kind": "table", "target": map[string]any{"type": "time", "time": "yesterday"}, "database": "d", "table": "t", "newName": "u"}, nil, 400, "validation_failed"},
		} {
			fake.restoreFail = c.fail
			w := e.do(req{method: "POST", path: "/api/v1/backup/restores" + c.path, bearer: opsTok, body: c.body})
			var pr struct{ Code string }
			_ = json.Unmarshal(w.Body.Bytes(), &pr)
			if w.Code != c.code || pr.Code != c.problem {
				t.Errorf("%s: %d %s", c.name, w.Code, w.Body.String())
			}
		}
		fake.restoreFail = nil
	})
}

// The four operations that continue or end a restore are the administrator's, take the typed word and answer the problems of the contract.
func TestTheOperationsThatContinueOrEndARestore(t *testing.T) {
	fake := &fakeBackup{}
	e := newEnv(t, func(d *Deps) { d.Backup = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	opsTok, admin := e.token(auth.RoleOps), e.token(auth.RoleAdmin)
	for _, c := range []struct{ op, word string }{{"rollback", "rollback"}, {"cleanup", "cleanup"}, {"takeover", "takeover"}, {"resume", ""}} {
		path := "/api/v1/backup/restores/5/" + c.op
		var body any
		if c.word != "" {
			body = map[string]any{"confirm": c.word}
		}
		if w := e.do(req{method: "POST", path: path, bearer: opsTok, body: body}); w.Code != 403 {
			t.Errorf("%s by an operator: %d", c.op, w.Code)
		}
		w := e.do(req{method: "POST", path: path, bearer: admin, body: body})
		if w.Code != 202 {
			t.Fatalf("%s: %d %s", c.op, w.Code, w.Body.String())
		}
		if c.op == "rollback" || c.op == "cleanup" {
			if err := chk.validateSchema("Task", w.Body.Bytes()); err != nil {
				t.Errorf("%s: %v", c.op, err)
			}
		}
	}
	if got := strings.Join(fake.ended, " "); got != "rollback:rollback cleanup:cleanup takeover:takeover resume:"+fake.restoreActor && !strings.HasPrefix(got, "rollback:rollback cleanup:cleanup takeover:takeover resume:") {
		t.Errorf("the service was asked: %s", got)
	}
	// a body that has a member the contract does not have, and no body where one is needed
	if w := e.do(req{method: "POST", path: "/api/v1/backup/restores/5/rollback", bearer: admin, body: map[string]any{"confirm": "rollback", "force": true}}); w.Code != 400 {
		t.Errorf("an unknown member: %d", w.Code)
	}
	for _, c := range []struct {
		name string
		fail error
		code int
		prob string
	}{
		{"promoted", service.ErrRestorePromoted, 409, "restore_promoted"},
		{"not paused", service.ErrNotPaused, 409, "restore_in_progress"},
		{"a newer journal", service.ErrNewerJournal, 409, "restore_in_progress"},
		{"not there", service.ErrNotFound, 404, "not_found"},
		{"off", service.ErrDisabled, 409, "backup_disabled"},
	} {
		fake.restoreFail = c.fail
		w := e.do(req{method: "POST", path: "/api/v1/backup/restores/5/rollback", bearer: admin, body: map[string]any{"confirm": "rollback"}})
		var pr struct{ Code string }
		_ = json.Unmarshal(w.Body.Bytes(), &pr)
		if w.Code != c.code || pr.Code != c.prob {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body.String())
		}
	}
	fake.restoreFail = nil
}
