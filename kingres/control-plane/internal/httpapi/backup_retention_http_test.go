// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// retentionFake answers the two operations of the retention policy.
type retentionFake struct {
	policy service.RetentionRequest
	// err is what the next call answers (nil: it works).
	err error
}

func (f *fakeBackup) Retention(_ context.Context, id int64) (map[string]any, error) {
	if err := f.off(); err != nil {
		return nil, err
	}
	if id == 9 {
		return nil, service.ErrNotFound
	}
	return retentionDoc(f.policy, f.policy == service.RetentionRequest{}), nil
}

func (f *fakeBackup) SetRetention(_ context.Context, id int64, req service.RetentionRequest, _ string) (map[string]any, error) {
	if err := f.off(); err != nil {
		return nil, err
	}
	if id == 9 {
		return nil, service.ErrNotFound
	}
	if f.retentionFake.err != nil {
		return nil, f.retentionFake.err
	}
	f.policy = req
	return retentionDoc(req, false), nil
}

func retentionDoc(p service.RetentionRequest, def bool) map[string]any {
	if def {
		p = service.RetentionRequest{FullCount: 2, FullDays: 14, IncrementalPerFull: 6}
	}
	return map[string]any{"fullCount": p.FullCount, "fullDays": p.FullDays, "incrementalPerFull": p.IncrementalPerFull, "archiveDays": p.ArchiveDays, "keepRestorePoints": p.KeepRestorePoints,
		"keepVerifiedDays": 30, "abandonedBranchDays": 14, "default": def}
}

// The two operations of the retention policy answer what the contract says, the administrator alone changes it, the change is audited with its numbers and is forwarded to the
// leader, and the two problems of this part (the plan refuses a backup of another major, a run refuses a full repository) are the codes of the contract.
func TestRetentionAndTheNewRefusalsMatchTheContract(t *testing.T) {
	fake := &fakeBackup{}
	e := newEnv(t, func(d *Deps) { d.Backup = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	ro, opsTok, admin := e.token(auth.RoleReadonly), e.token(auth.RoleOps), e.token(auth.RoleAdmin)
	body := map[string]any{"fullCount": 4, "fullDays": 30, "incrementalPerFull": 3, "archiveDays": 7, "keepRestorePoints": 10}

	w := e.do(req{method: "GET", path: "/api/v1/backup/repositories/1/retention", bearer: ro})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("getBackupRetention", "200", w.Body.Bytes()); err != nil {
		t.Errorf("getBackupRetention: %v\n%s", err, w.Body.String())
	}
	w = e.do(req{method: "PUT", path: "/api/v1/backup/repositories/1/retention", bearer: admin, body: body})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("setBackupRetention", "200", w.Body.Bytes()); err != nil {
		t.Errorf("setBackupRetention: %v\n%s", err, w.Body.String())
	}
	if fake.policy.FullCount != 4 || fake.policy.IncrementalPerFull != 3 || fake.policy.KeepRestorePoints != 10 {
		t.Fatalf("what the handler passed on: %+v", fake.policy)
	}
	if !forwardsToLeader(operationOf(t, "setBackupRetention")) || !forwardsToLeader(operationOf(t, "getBackupRetention")) {
		t.Error("the change and the read must be forwarded to the leader, which has the records")
	}
	var audited bool
	for _, ev := range e.audit.Events() {
		if ev.Action == "setBackupRetention" && ev.Details["fullCount"] == float64(4) || ev.Action == "setBackupRetention" && ev.Details["fullCount"] == 4 {
			audited = ev.Details["repositoryId"] != nil
		}
	}
	if !audited {
		t.Errorf("no audit event of the change with its numbers: %+v", e.audit.Events())
	}
	// the administrator alone changes it; the others read it
	for _, tok := range []string{ro, opsTok} {
		if w := e.do(req{method: "PUT", path: "/api/v1/backup/repositories/1/retention", bearer: tok, body: body}); w.Code != 403 {
			t.Errorf("a change by a role below the administrator: %d", w.Code)
		}
	}
	if w := e.do(req{method: "GET", path: "/api/v1/backup/repositories/1/retention", bearer: opsTok}); w.Code != 200 {
		t.Errorf("a read by the operator: %d", w.Code)
	}

	cases := []struct {
		name, method, path string
		body               any
		set                func()
		code               int
		problem            string
	}{
		{"no such repository", "GET", "/api/v1/backup/repositories/9/retention", nil, nil, 404, "not_found"},
		{"no such repository to change", "PUT", "/api/v1/backup/repositories/9/retention", body, nil, 404, "not_found"},
		{"off", "GET", "/api/v1/backup/repositories/1/retention", nil, func() { fake.disabled = true }, 409, "backup_disabled"},
		{"a number out of its range", "PUT", "/api/v1/backup/repositories/1/retention", body, func() {
			fake.retentionFake.err = &service.ValidationError{Field: "retention", Message: "fullCount: out of range"}
		}, 400, "validation_failed"},
		{"a member the contract does not have", "PUT", "/api/v1/backup/repositories/1/retention", map[string]any{"fullCount": 1, "fullDays": 1, "incrementalPerFull": 0, "archiveDays": 0, "keepRestorePoints": 0, "keepVerifiedDays": 3}, nil, 400, "validation_failed"},
		{"a repository that is full", "PUT", "/api/v1/backup/repositories/1/retention", body, func() { fake.retentionFake.err = service.ErrRepositoryFull }, 409, "repository_full"},
	}
	for _, c := range cases {
		fake.disabled, fake.retentionFake.err = false, nil
		if c.set != nil {
			c.set()
		}
		w := e.do(req{method: c.method, path: c.path, bearer: admin, body: c.body})
		var p struct{ Code string }
		_ = json.Unmarshal(w.Body.Bytes(), &p)
		if w.Code != c.code || p.Code != c.problem {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body.String())
			continue
		}
		if err := chk.validateSchema("Problem", w.Body.Bytes()); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	fake.disabled, fake.retentionFake.err = false, nil

	// the refusals of the planner and of the run are the codes of the contract
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{&restoreplan.Refusal{Code: restoreplan.CodeEngineMajorMismatch, Text: "the backup was made by PostgreSQL 18 and the servers run PostgreSQL 19"}, 409, "engine_major_mismatch"},
		{service.ErrRepositoryFull, 409, "repository_full"},
	} {
		var p *problem.Problem
		if !errors.As(backupProblem(c.err), &p) || string(p.Code) != c.code || p.Status != c.status {
			t.Errorf("%v: %+v, want %d %s", c.err, p, c.status, c.code)
		}
	}
}
