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

// The snapshots of a table: the fake service of the tests of the HTTP layer.

func fakeTableSnapshot(id int64) api.TableSnapshot {
	now := time.Now()
	rows, bytes := int64(1200), int64(1<<20)
	return api.TableSnapshot{ID: id, DatabaseName: "sales", Schema: "public", Table: "orders", Label: "before-import", State: "ready", TableClass: "ordinary", SnapshotTable: "t7_0123456789ab",
		Rows: &rows, Bytes: &bytes, TakenAt: &now, TakenBy: "alice", CannotGoBackBecause: []string{}, CreatedAt: now}
}

func (f *fakeCloneSnapshot) ListTableSnapshots(_ context.Context, db, schema, table string) (api.TableSnapshotList, error) {
	f.snapArgs = []string{"tlist", db, schema, table}
	if f.snapFail != nil {
		return api.TableSnapshotList{}, f.snapFail
	}
	return api.TableSnapshotList{Items: []api.TableSnapshot{fakeTableSnapshot(7)}, Limits: api.TableSnapshotLimits{MaxPerTable: 3, Count: 1, MaxBytes: 1 << 30, TotalBytes: 1 << 20}}, nil
}

func (f *fakeCloneSnapshot) TableSnapshotPlan(_ context.Context, db, schema, table string) (api.TableSnapshotPlan, error) {
	f.snapArgs = []string{"tplan", db, schema, table}
	if f.snapFail != nil {
		return api.TableSnapshotPlan{}, f.snapFail
	}
	rows := int64(1200)
	return api.TableSnapshotPlan{Database: db, Schema: schema, Table: table, TableClass: "ordinary", Layout: "heap", Rows: &rows, Bytes: 1 << 20, Cut: "statement", Snapshots: 1,
		Limits: api.TableSnapshotLimits{MaxPerTable: 3, Count: 1, MaxBytes: 1 << 30, TotalBytes: 1 << 20}, Warnings: []string{"a warning"}, Refusals: []api.GoBackNote{}}, nil
}

func (f *fakeCloneSnapshot) CreateTableSnapshot(_ context.Context, req clonesnap.TableSnapshotRequest, actor string) (task.Task, error) {
	f.tableSnapReq, f.snapArgs = &req, []string{"tcreate", req.Database, req.Schema, req.Table, actor}
	if f.snapFail != nil {
		return task.Task{}, f.snapFail
	}
	t := fakeTask("table.snapshot.create")
	t.SubjectType, t.SubjectID = "table", req.Database+"/"+req.Schema+"."+req.Table
	return t, nil
}

func (f *fakeCloneSnapshot) GetTableSnapshot(_ context.Context, db, schema, table string, id int64) (api.TableSnapshot, error) {
	f.snapArgs = []string{"tget", db, schema, table, strconv.FormatInt(id, 10)}
	if f.snapFail != nil {
		return api.TableSnapshot{}, f.snapFail
	}
	return fakeTableSnapshot(id), nil
}

func (f *fakeCloneSnapshot) UpdateTableSnapshot(_ context.Context, db, schema, table string, id int64, u clonesnap.SnapshotUpdate) (api.TableSnapshot, error) {
	f.snapUpdate, f.snapArgs = &u, []string{"tupdate", db, schema, table, strconv.FormatInt(id, 10)}
	if f.snapFail != nil {
		return api.TableSnapshot{}, f.snapFail
	}
	return fakeTableSnapshot(id), nil
}

func (f *fakeCloneSnapshot) DeleteTableSnapshot(_ context.Context, db, schema, table string, id int64, confirm, actor string) (task.Task, error) {
	f.snapArgs = []string{"tdelete", db, schema, table, strconv.FormatInt(id, 10), confirm, actor}
	if f.snapFail != nil {
		return task.Task{}, f.snapFail
	}
	t := fakeTask("table.snapshot.delete")
	t.SubjectType, t.SubjectID = "snapshot", "table:"+strconv.FormatInt(id, 10)
	return t, nil
}

// The six operations of the snapshots of a table: the roles of the contract, the answers match the schemas, the closed bodies, the path and the actor reach the service, the
// plan route is not taken for an id, and the refusals of the service keep their codes.
func TestTableSnapshotsMatchTheContractAndTheRoles(t *testing.T) {
	fake := &fakeCloneSnapshot{cur: clonesnap.Default()}
	e := newEnv(t, func(d *Deps) { d.CloneSnapshot = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	admin, ops, ro := e.token(auth.RoleAdmin), e.token(auth.RoleOps), e.token(auth.RoleReadonly)
	base := "/api/v1/databases/sales/schemas/public/tables/orders/snapshots"

	for _, c := range []struct{ method, path, body, op string }{
		{"POST", base, `{"label":"x"}`, "createTableSnapshot"},
		{"PATCH", base + "/7", `{"label":"x"}`, "updateTableSnapshot"},
		{"DELETE", base + "/7?confirm=7", "", "deleteTableSnapshot"},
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
	if w := e.do(req{method: "GET", path: base + "/plan", bearer: ro}); w.Code != 403 {
		t.Errorf("the plan as readonly: %d", w.Code)
	}
	if w := e.do(req{method: "GET", path: base}); w.Code != 401 {
		t.Errorf("no sign-in: %d", w.Code)
	}
	if fake.snapArgs != nil {
		t.Fatalf("a refused request reached the service: %v", fake.snapArgs)
	}

	w := e.do(req{method: "GET", path: base, bearer: ro})
	if w.Code != 200 || strings.Join(fake.snapArgs, "|") != "tlist|sales|public|orders" {
		t.Fatalf("listTableSnapshots: %d %v", w.Code, fake.snapArgs)
	}
	if err := chk.validateResponse("listTableSnapshots", "200", w.Body.Bytes()); err != nil {
		t.Errorf("the list does not match the contract: %v\n%s", err, w.Body.String())
	}
	w = e.do(req{method: "GET", path: base + "/plan", bearer: ops})
	if w.Code != 200 || strings.Join(fake.snapArgs, "|") != "tplan|sales|public|orders" {
		t.Fatalf("getTableSnapshotPlan: %d %v %s", w.Code, fake.snapArgs, w.Body.String())
	}
	if err := chk.validateResponse("getTableSnapshotPlan", "200", w.Body.Bytes()); err != nil {
		t.Errorf("the plan does not match the contract: %v\n%s", err, w.Body.String())
	}
	w = e.do(req{method: "GET", path: base + "/7", bearer: ro})
	if w.Code != 200 || strings.Join(fake.snapArgs, "|") != "tget|sales|public|orders|7" {
		t.Fatalf("getTableSnapshot: %d %v", w.Code, fake.snapArgs)
	}
	if err := chk.validateResponse("getTableSnapshot", "200", w.Body.Bytes()); err != nil {
		t.Errorf("the snapshot does not match the contract: %v\n%s", err, w.Body.String())
	}
	if w := e.do(req{method: "GET", path: base + "/seven", bearer: ro}); w.Code != 400 {
		t.Errorf("an id that is not a number: %d", w.Code)
	}

	body := `{"label":"before-import","note":"n","expireAfterDays":30}`
	if w := e.do(req{method: "POST", path: base, bearer: admin, body: `{"label":"x","bogus":1}`}); w.Code != 400 {
		t.Errorf("an unknown member: %d", w.Code)
	}
	w = e.do(req{method: "POST", path: base, bearer: admin, body: body})
	if w.Code != 202 || w.Header().Get("Location") == "" || !strings.Contains(w.Body.String(), "table.snapshot.create") {
		t.Fatalf("createTableSnapshot: %d %s", w.Code, w.Body.String())
	}
	if r := fake.tableSnapReq; r == nil || r.Database != "sales" || r.Schema != "public" || r.Table != "orders" || r.Label != "before-import" || r.ExpireAfterDays == nil || *r.ExpireAfterDays != 30 || fake.snapArgs[4] == "" {
		t.Errorf("the request that reached the service: %+v %v", r, fake.snapArgs)
	}
	w = e.do(req{method: "PATCH", path: base + "/7", bearer: admin, body: `{"expiresAt":null}`})
	if w.Code != 200 || fake.snapUpdate == nil || !fake.snapUpdate.ExpiresSet || fake.snapUpdate.ExpiresAt != nil || fake.snapUpdate.Label != nil {
		t.Fatalf("expiresAt null: %d %+v", w.Code, fake.snapUpdate)
	}
	if err := chk.validateResponse("updateTableSnapshot", "200", w.Body.Bytes()); err != nil {
		t.Errorf("the updated snapshot does not match the contract: %v", err)
	}
	if w := e.do(req{method: "PATCH", path: base + "/7", bearer: admin, body: `{"bogus":1}`}); w.Code != 400 {
		t.Errorf("an unknown member: %d", w.Code)
	}
	w = e.do(req{method: "DELETE", path: base + "/7?confirm=before-import", bearer: admin})
	if w.Code != 202 || !strings.Contains(w.Body.String(), "table.snapshot.delete") || !strings.HasPrefix(strings.Join(fake.snapArgs, "|"), "tdelete|sales|public|orders|7|before-import|") {
		t.Fatalf("deleteTableSnapshot: %d %s %v", w.Code, w.Body.String(), fake.snapArgs)
	}
	if w := e.do(req{method: "DELETE", path: base + "/7", bearer: admin}); w.Code != 400 {
		t.Errorf("a delete without the confirmation: %d", w.Code)
	}
	// a confirmation is a label (at most 80 characters) or an id, so a longer one can match no snapshot and is refused as the contract's maxLength says
	if w := e.do(req{method: "DELETE", path: base + "/7?confirm=" + strings.Repeat("a", clonesnap.SnapshotMaxLabel+1), bearer: admin}); w.Code != 400 {
		t.Errorf("a confirmation of %d characters: %d", clonesnap.SnapshotMaxLabel+1, w.Code)
	}
	for _, id := range []string{"listTableSnapshots", "getTableSnapshotPlan", "createTableSnapshot", "getTableSnapshot", "updateTableSnapshot", "deleteTableSnapshot"} {
		if !forwardsToLeader(operationOf(t, id)) {
			t.Errorf("%s is not run by the leader", id)
		}
	}
	for code, st := range map[problem.Code]int{problem.CloneSnapshotDisabled: 403, problem.SnapshotLimit: 409, problem.TableNotSupported: 409, problem.TableIsLedger: 409, problem.NotFound: 404, problem.Forbidden: 403} {
		fake.snapFail = problem.New(code, "refused")
		wantProblem(t, e.do(req{method: "POST", path: base, bearer: admin, body: body}), st, string(code))
		wantProblem(t, e.do(req{method: "GET", path: base + "/plan", bearer: ops}), st, string(code))
	}
}
