// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The snapshots of a database: the fake service of the tests of the HTTP layer.

func fakeSnapshot(id int64) api.DatabaseSnapshot {
	now := time.Now()
	return api.DatabaseSnapshot{ID: id, DatabaseName: "sales", Label: "before-release", Kind: "manual", State: "ready", TakenAt: &now, TakenBy: "alice",
		Sizes: []api.DatabaseSnapshotSize{{GroupID: 1, InstanceID: 11, ServerID: "s1", Bytes: 1 << 20}}, TotalBytes: 1 << 20,
		Topology: api.DatabaseSnapshotTopology{Groups: 1, Servers: []string{"s1"}, CatalogTerm: 3}, CannotGoBackBecause: []string{}, CreatedAt: now}
}

func (f *fakeCloneSnapshot) ListDatabaseSnapshots(_ context.Context, db string) (api.DatabaseSnapshotList, error) {
	f.snapArgs = []string{"list", db}
	if f.snapFail != nil {
		return api.DatabaseSnapshotList{}, f.snapFail
	}
	return api.DatabaseSnapshotList{Items: []api.DatabaseSnapshot{fakeSnapshot(7)}, Limits: api.DatabaseSnapshotLimits{MaxPerDatabase: 5, Count: 1, MaxBytesPercent: 30, TotalBytes: 1 << 20}}, nil
}

func (f *fakeCloneSnapshot) GetDatabaseSnapshot(_ context.Context, db string, id int64) (api.DatabaseSnapshot, error) {
	f.snapArgs = []string{"get", db, strconv.FormatInt(id, 10)}
	if f.snapFail != nil {
		return api.DatabaseSnapshot{}, f.snapFail
	}
	return fakeSnapshot(id), nil
}

func (f *fakeCloneSnapshot) CreateDatabaseSnapshot(_ context.Context, req clonesnap.SnapshotRequest, actor string) (task.Task, error) {
	f.snapReq, f.snapArgs = &req, []string{"create", req.Database, actor}
	if f.snapFail != nil {
		return task.Task{}, f.snapFail
	}
	t := fakeTask("database.snapshot.create")
	t.SubjectType, t.SubjectID = "database", req.Database
	return t, nil
}

func (f *fakeCloneSnapshot) UpdateDatabaseSnapshot(_ context.Context, db string, id int64, u clonesnap.SnapshotUpdate) (api.DatabaseSnapshot, error) {
	f.snapUpdate, f.snapArgs = &u, []string{"update", db, strconv.FormatInt(id, 10)}
	if f.snapFail != nil {
		return api.DatabaseSnapshot{}, f.snapFail
	}
	return fakeSnapshot(id), nil
}

func (f *fakeCloneSnapshot) DeleteDatabaseSnapshot(_ context.Context, db string, id int64, confirm, actor string) (task.Task, error) {
	f.snapArgs = []string{"delete", db, strconv.FormatInt(id, 10), confirm, actor}
	if f.snapFail != nil {
		return task.Task{}, f.snapFail
	}
	t := fakeTask("database.snapshot.delete")
	t.SubjectType, t.SubjectID = "snapshot", "db:"+strconv.FormatInt(id, 10)
	return t, nil
}

// The five operations of the snapshots: the roles of the contract, the answers match the schemas, the closed bodies, the path and the actor reach the service, and the
// refusals of the service keep their codes.
func TestDatabaseSnapshotsMatchTheContractAndTheRoles(t *testing.T) {
	fake := &fakeCloneSnapshot{cur: clonesnap.Default()}
	e := newEnv(t, func(d *Deps) { d.CloneSnapshot = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	admin, ops, ro := e.token(auth.RoleAdmin), e.token(auth.RoleOps), e.token(auth.RoleReadonly)
	base := "/api/v1/databases/sales/snapshots"

	// The reads need readonly, the writes admin; nothing reaches the service without a sign-in or with too weak a role.
	for _, c := range []struct{ method, path, body, op string }{
		{"POST", base, `{"acknowledgeClosure":true,"expectedClosedSecondsMax":1}`, "createDatabaseSnapshot"},
		{"PATCH", base + "/7", `{"label":"x"}`, "updateDatabaseSnapshot"},
		{"DELETE", base + "/7?confirm=7", "", "deleteDatabaseSnapshot"},
	} {
		for name, tok := range map[string]string{"ops": ops, "readonly": ro} {
			r := req{method: c.method, path: c.path, bearer: tok}
			if c.body != "" {
				r.body = c.body
			}
			if w := e.do(r); w.Code != 403 {
				t.Errorf("%s as %s: %d", c.op, name, w.Code)
			}
		}
	}
	if w := e.do(req{method: "GET", path: base}); w.Code != 401 {
		t.Errorf("no sign-in: %d", w.Code)
	}
	if fake.snapArgs != nil {
		t.Fatalf("a refused request reached the service: %v", fake.snapArgs)
	}

	w := e.do(req{method: "GET", path: base, bearer: ro})
	if w.Code != 200 {
		t.Fatalf("listDatabaseSnapshots: %d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("listDatabaseSnapshots", "200", w.Body.Bytes()); err != nil {
		t.Errorf("the list does not match the contract: %v\n%s", err, w.Body.String())
	}
	w = e.do(req{method: "GET", path: base + "/7", bearer: ro})
	if w.Code != 200 || strings.Join(fake.snapArgs, "|") != "get|sales|7" {
		t.Fatalf("getDatabaseSnapshot: %d %v", w.Code, fake.snapArgs)
	}
	if err := chk.validateResponse("getDatabaseSnapshot", "200", w.Body.Bytes()); err != nil {
		t.Errorf("the snapshot does not match the contract: %v\n%s", err, w.Body.String())
	}
	if w := e.do(req{method: "GET", path: base + "/seven", bearer: ro}); w.Code != 400 {
		t.Errorf("an id that is not a number: %d", w.Code)
	}

	// The creation: a closed body, 202 with the task, the database of the path and the actor.
	body := `{"label":"before-release","acknowledgeClosure":true,"expectedClosedSecondsMax":40,"expireAfterDays":30}`
	if w := e.do(req{method: "POST", path: base, bearer: admin, body: `{"acknowledgeClosure":true,"expectedClosedSecondsMax":1,"bogus":1}`}); w.Code != 400 {
		t.Errorf("an unknown member: %d", w.Code)
	}
	fake.snapArgs = nil
	w = e.do(req{method: "POST", path: base, bearer: admin, body: body})
	if w.Code != 202 || w.Header().Get("Location") == "" || !strings.Contains(w.Body.String(), "database.snapshot.create") {
		t.Fatalf("createDatabaseSnapshot: %d %s", w.Code, w.Body.String())
	}
	if r := fake.snapReq; r == nil || r.Database != "sales" || r.Label != "before-release" || !r.AcknowledgeClosure || r.ExpectedClosedSecondsMax != 40 || r.ExpireAfterDays == nil || *r.ExpireAfterDays != 30 || fake.snapArgs[2] == "" {
		t.Errorf("the request that reached the service: %+v %v", r, fake.snapArgs)
	}

	// The update keeps "absent" and null apart.
	w = e.do(req{method: "PATCH", path: base + "/7", bearer: admin, body: `{"expiresAt":null}`})
	if w.Code != 200 || fake.snapUpdate == nil || !fake.snapUpdate.ExpiresSet || fake.snapUpdate.ExpiresAt != nil || fake.snapUpdate.Label != nil {
		t.Fatalf("expiresAt null: %d %+v", w.Code, fake.snapUpdate)
	}
	if err := chk.validateResponse("updateDatabaseSnapshot", "200", w.Body.Bytes()); err != nil {
		t.Errorf("the updated snapshot does not match the contract: %v", err)
	}
	w = e.do(req{method: "PATCH", path: base + "/7", bearer: admin, body: `{"label":"x","expiresAt":"2027-03-01T00:00:00Z"}`})
	if w.Code != 200 || !fake.snapUpdate.ExpiresSet || fake.snapUpdate.ExpiresAt == nil || *fake.snapUpdate.ExpiresAt != "2027-03-01T00:00:00Z" || fake.snapUpdate.Label == nil || *fake.snapUpdate.Label != "x" {
		t.Fatalf("expiresAt a time: %d %+v", w.Code, fake.snapUpdate)
	}
	w = e.do(req{method: "PATCH", path: base + "/7", bearer: admin, body: `{"label":"only"}`})
	if w.Code != 200 || fake.snapUpdate.ExpiresSet {
		t.Errorf("a label only must leave the expiry alone: %d %+v", w.Code, fake.snapUpdate)
	}
	if w := e.do(req{method: "PATCH", path: base + "/7", bearer: admin, body: `{"expiresAt":5}`}); w.Code != 400 {
		t.Errorf("an expiry that is not a time: %d", w.Code)
	}
	if w := e.do(req{method: "PATCH", path: base + "/7", bearer: admin, body: `{"bogus":1}`}); w.Code != 400 {
		t.Errorf("an unknown member: %d", w.Code)
	}

	// The delete: 202 with the task, the confirmation and the actor reach the service.
	w = e.do(req{method: "DELETE", path: base + "/7?confirm=before-release", bearer: admin})
	if w.Code != 202 || !strings.Contains(w.Body.String(), "database.snapshot.delete") || !strings.HasPrefix(strings.Join(fake.snapArgs, "|"), "delete|sales|7|before-release|") {
		t.Fatalf("deleteDatabaseSnapshot: %d %s %v", w.Code, w.Body.String(), fake.snapArgs)
	}
	for _, id := range []string{"listDatabaseSnapshots", "getDatabaseSnapshot", "createDatabaseSnapshot", "updateDatabaseSnapshot", "deleteDatabaseSnapshot"} {
		if !forwardsToLeader(operationOf(t, id)) {
			t.Errorf("%s is not run by the leader", id)
		}
	}
	for code, st := range map[problem.Code]int{problem.CloneSnapshotDisabled: 403, problem.SnapshotLimit: 409, problem.PlanChanged: 409, problem.NotFound: 404, problem.DatabaseTaskRunning: 409, problem.Forbidden: 403} {
		fake.snapFail = problem.New(code, "refused")
		wantProblem(t, e.do(req{method: "POST", path: base, bearer: admin, body: body}), st, string(code))
		wantProblem(t, e.do(req{method: "DELETE", path: base + "/7?confirm=7", bearer: admin}), st, string(code))
	}
	fake.snapFail = nil
	if w := e.do(req{method: "DELETE", path: base + "/7", bearer: admin}); w.Code != 400 {
		t.Errorf("a delete without the confirmation: %d", w.Code)
	}
}

func (f *fakeCloneSnapshot) DatabaseSnapshotGoBackPlan(_ context.Context, db string, id int64) (api.GoBackPlan, error) {
	f.snapArgs = []string{"gobackplan", db, strconv.FormatInt(id, 10)}
	if f.snapFail != nil {
		return api.GoBackPlan{}, f.snapFail
	}
	now := time.Now()
	m := func(name string) api.GoBackMethodPlan {
		return api.GoBackMethodPlan{Method: name, Available: true, Refusals: []api.GoBackNote{}, SnapshotAfter: "kept", Text: "text of " + name, ClosureAt: now}
	}
	swap := m("swap")
	swap.SnapshotAfter = "consumed"
	return api.GoBackPlan{Snapshot: fakeSnapshot(id), TakenAt: &now, AgeSeconds: 60, Checks: []api.GoBackCheck{{Code: "topology_changed", OK: true, Detail: "as it was"}},
		KeptAs: api.GoBackPlanKept{Label: "before going back to before-release"}, Methods: []api.GoBackMethodPlan{swap, m("copy"), m("copyOpen")},
		Lost: []string{"every write since"}, LogicalSlots: []string{}, Warnings: []api.GoBackNote{}}, nil
}

func (f *fakeCloneSnapshot) RevertDatabaseToSnapshot(_ context.Context, req clonesnap.GoBackRequest, actor string) (task.Task, error) {
	f.goBack, f.snapArgs = &req, []string{"goback", req.Database, strconv.FormatInt(req.Snapshot, 10), actor}
	if f.snapFail != nil {
		return task.Task{}, f.snapFail
	}
	t := fakeTask("database.snapshot.revert")
	t.SubjectType, t.SubjectID = "database", req.Database
	return t, nil
}

// Going back: the plan needs ops, the request admin; the body is closed and carries the method, which has no default; the path, the body and the actor reach the service, the
// plan matches the schema, and the refusals of the service keep their codes (design 13, 17).
func TestDatabaseSnapshotGoBackMatchesTheContractAndTheRoles(t *testing.T) {
	fake := &fakeCloneSnapshot{cur: clonesnap.Default()}
	e := newEnv(t, func(d *Deps) { d.CloneSnapshot = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	admin, ops, ro := e.token(auth.RoleAdmin), e.token(auth.RoleOps), e.token(auth.RoleReadonly)
	base := "/api/v1/databases/sales/snapshots/7"
	if w := e.do(req{method: "GET", path: base + "/go-back-plan", bearer: ro}); w.Code != 403 {
		t.Errorf("the plan as readonly: %d", w.Code)
	}
	for name, tok := range map[string]string{"ops": ops, "readonly": ro} {
		if w := e.do(req{method: "POST", path: base + "/go-back", bearer: tok, body: `{"method":"swap","confirm":"sales"}`}); w.Code != 403 {
			t.Errorf("going back as %s: %d", name, w.Code)
		}
	}
	if fake.snapArgs != nil {
		t.Fatalf("a refused request reached the service: %v", fake.snapArgs)
	}
	w := e.do(req{method: "GET", path: base + "/go-back-plan", bearer: ops})
	if w.Code != 200 || strings.Join(fake.snapArgs, "|") != "gobackplan|sales|7" {
		t.Fatalf("getDatabaseSnapshotGoBackPlan: %d %s %v", w.Code, w.Body.String(), fake.snapArgs)
	}
	if err := chk.validateResponse("getDatabaseSnapshotGoBackPlan", "200", w.Body.Bytes()); err != nil {
		t.Errorf("the plan does not match the contract: %v\n%s", err, w.Body.String())
	}
	if w := e.do(req{method: "POST", path: base + "/go-back", bearer: admin, body: `{"method":"swap","confirm":"sales","bogus":1}`}); w.Code != 400 {
		t.Errorf("an unknown member: %d", w.Code)
	}
	w = e.do(req{method: "POST", path: base + "/go-back", bearer: admin, body: `{"method":"copyOpen","confirm":"sales","acknowledge":["logicalSlotsLeft"]}`})
	if w.Code != 202 || w.Header().Get("Location") == "" || !strings.Contains(w.Body.String(), "database.snapshot.revert") {
		t.Fatalf("revertDatabaseToSnapshot: %d %s", w.Code, w.Body.String())
	}
	if r := fake.goBack; r == nil || r.Database != "sales" || r.Snapshot != 7 || r.Method != "copyOpen" || r.Confirm != "sales" || len(r.Acknowledge) != 1 || fake.snapArgs[3] == "" {
		t.Errorf("the request that reached the service: %+v %v", r, fake.snapArgs)
	}
	// A body without the method is refused by the handler: the contract requires it and no default exists.
	fake.goBack = nil
	if w := e.do(req{method: "POST", path: base + "/go-back", bearer: admin, body: `{"confirm":"sales"}`}); w.Code != 400 {
		t.Errorf("a body without the required method: %d", w.Code)
	}
	for _, id := range []string{"getDatabaseSnapshotGoBackPlan", "revertDatabaseToSnapshot"} {
		if !forwardsToLeader(operationOf(t, id)) {
			t.Errorf("%s is not run by the leader", id)
		}
	}
	for code, st := range map[problem.Code]int{problem.CloneSnapshotDisabled: 403, problem.TopologyChanged: 409, problem.SettingsChanged: 409, problem.SyncApplyInUse: 409, problem.LedgerInUse: 409,
		problem.LogicalSlotsPresent: 409, problem.SnapshotNotReady: 409, problem.NotFound: 404, problem.ValidationFailed: 400} {
		fake.snapFail = problem.New(code, "refused")
		wantProblem(t, e.do(req{method: "POST", path: base + "/go-back", bearer: admin, body: `{"method":"swap","confirm":"sales"}`}), st, string(code))
	}
}

func (f *fakeCloneSnapshot) ListOrphanDatabaseSnapshots(_ context.Context) (api.OrphanSnapshotList, error) {
	f.snapArgs = []string{"orphans"}
	if f.snapFail != nil {
		return api.OrphanSnapshotList{}, f.snapFail
	}
	s := fakeSnapshot(9)
	s.CannotGoBackBecause = []string{"database_gone"}
	return api.OrphanSnapshotList{Items: []api.DatabaseSnapshot{s}}, nil
}

// listOrphanDatabaseSnapshots: readonly may read, nothing without a sign-in, the answer matches the schema, and the leader answers it.
func TestListOrphanDatabaseSnapshotsMatchesTheContract(t *testing.T) {
	fake := &fakeCloneSnapshot{cur: clonesnap.Default()}
	e := newEnv(t, func(d *Deps) { d.CloneSnapshot = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	ro := e.token(auth.RoleReadonly)
	if w := e.do(req{method: "GET", path: "/api/v1/orphan-snapshots"}); w.Code != 401 || fake.snapArgs != nil {
		t.Fatalf("no sign-in: %d %v", w.Code, fake.snapArgs)
	}
	w := e.do(req{method: "GET", path: "/api/v1/orphan-snapshots", bearer: ro})
	if w.Code != 200 || strings.Join(fake.snapArgs, "|") != "orphans" {
		t.Fatalf("listOrphanDatabaseSnapshots: %d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("listOrphanDatabaseSnapshots", "200", w.Body.Bytes()); err != nil {
		t.Errorf("the list does not match the contract: %v\n%s", err, w.Body.String())
	}
	if !forwardsToLeader(operationOf(t, "listOrphanDatabaseSnapshots")) {
		t.Error("the list is not answered by the leader")
	}
}
