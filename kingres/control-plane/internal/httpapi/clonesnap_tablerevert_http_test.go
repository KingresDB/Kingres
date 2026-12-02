// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// Going back to a snapshot of a table: the fake service of the tests of the HTTP layer.

func (f *fakeCloneSnapshot) TableSnapshotGoBackPlan(_ context.Context, db, schema, table string, id int64, keepBefore bool) (api.TableGoBackPlan, error) {
	f.snapArgs = []string{"tgoplan", db, schema, table, strconv.FormatInt(id, 10), strconv.FormatBool(keepBefore)}
	if f.snapFail != nil {
		return api.TableGoBackPlan{}, f.snapFail
	}
	rows := int64(1200)
	return api.TableGoBackPlan{Snapshot: fakeTableSnapshot(id), TableClass: "ordinary", Rows: &rows, Bytes: 1 << 20, SnapshotRows: &rows,
		Lock: api.TableGoBackLock{Scope: "local", EstimatedSeconds: 3, MaxHoldSeconds: 600, WaitSeconds: 30}, KeepBefore: api.TableGoBackKeep{Enabled: keepBefore, ExtraBytes: 1 << 20, ExtraSnapshots: 1},
		Publications: []string{}, Lost: []string{"Every change made to public.orders since the snapshot is gone."}, Warnings: []string{}, Refusals: []api.GoBackNote{}}, nil
}

func (f *fakeCloneSnapshot) RevertTableToSnapshot(_ context.Context, req clonesnap.TableGoBackRequest, actor string) (task.Task, error) {
	f.tableGoBackReq, f.snapArgs = &req, []string{"tgoback", req.Database, req.Schema, req.Table, strconv.FormatInt(req.Snapshot, 10), actor}
	if f.snapFail != nil {
		return task.Task{}, f.snapFail
	}
	t := fakeTask("table.snapshot.revert")
	t.SubjectType, t.SubjectID = "table", req.Database+"/"+req.Schema+"."+req.Table
	return t, nil
}

// The two operations of going back a table: the roles of the contract, the answer of the plan matches the schema, the closed body, the path, the query and the actor reach the
// service, the leader answers the plan, and the refusals of the service keep their codes.
func TestTableGoBackMatchesTheContractAndTheRoles(t *testing.T) {
	fake := &fakeCloneSnapshot{cur: clonesnap.Default()}
	e := newEnv(t, func(d *Deps) { d.CloneSnapshot = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	admin, ops, ro := e.token(auth.RoleAdmin), e.token(auth.RoleOps), e.token(auth.RoleReadonly)
	base := "/api/v1/databases/sales/schemas/public/tables/orders/snapshots/7"

	for name, tok := range map[string]string{"ops": ops, "readonly": ro} {
		if w := e.do(req{method: "POST", path: base + "/go-back", bearer: tok, body: `{"confirm":"public.orders"}`}); w.Code != 403 {
			t.Errorf("revertTableToSnapshot as %s: %d", name, w.Code)
		}
	}
	if w := e.do(req{method: "GET", path: base + "/go-back-plan", bearer: ro}); w.Code != 403 {
		t.Errorf("the plan as readonly: %d", w.Code)
	}
	if w := e.do(req{method: "GET", path: base + "/go-back-plan"}); w.Code != 401 {
		t.Errorf("no sign-in: %d", w.Code)
	}
	if fake.snapArgs != nil {
		t.Fatalf("a refused request reached the service: %v", fake.snapArgs)
	}

	w := e.do(req{method: "GET", path: base + "/go-back-plan", bearer: ops})
	if w.Code != 200 || strings.Join(fake.snapArgs, "|") != "tgoplan|sales|public|orders|7|true" {
		t.Fatalf("getTableSnapshotGoBackPlan: %d %v %s", w.Code, fake.snapArgs, w.Body.String())
	}
	if err := chk.validateResponse("getTableSnapshotGoBackPlan", "200", w.Body.Bytes()); err != nil {
		t.Errorf("the plan does not match the contract: %v\n%s", err, w.Body.String())
	}
	if w = e.do(req{method: "GET", path: base + "/go-back-plan?keepBefore=false", bearer: ops}); w.Code != 200 || fake.snapArgs[5] != "false" {
		t.Errorf("keepBefore=false: %d %v", w.Code, fake.snapArgs)
	}
	if w = e.do(req{method: "GET", path: base + "/go-back-plan?keepBefore=maybe", bearer: ops}); w.Code != 400 {
		t.Errorf("keepBefore that is not a boolean: %d", w.Code)
	}
	if w = e.do(req{method: "GET", path: "/api/v1/databases/sales/schemas/public/tables/orders/snapshots/seven/go-back-plan", bearer: ops}); w.Code != 400 {
		t.Errorf("an id that is not a number: %d", w.Code)
	}

	if w = e.do(req{method: "POST", path: base + "/go-back", bearer: admin, body: `{"confirm":"public.orders","bogus":1}`}); w.Code != 400 {
		t.Errorf("an unknown member: %d", w.Code)
	}
	w = e.do(req{method: "POST", path: base + "/go-back", bearer: admin, body: `{"confirm":"public.orders","keepBefore":false,"acknowledge":["tableReplaced"]}`})
	if w.Code != 202 || w.Header().Get("Location") == "" || !strings.Contains(w.Body.String(), "table.snapshot.revert") {
		t.Fatalf("revertTableToSnapshot: %d %s", w.Code, w.Body.String())
	}
	if r := fake.tableGoBackReq; r == nil || r.Database != "sales" || r.Schema != "public" || r.Table != "orders" || r.Snapshot != 7 || r.Confirm != "public.orders" || r.KeepBefore == nil || *r.KeepBefore ||
		len(r.Acknowledge) != 1 || r.Acknowledge[0] != "tableReplaced" || fake.snapArgs[5] == "" {
		t.Errorf("the request that reached the service: %+v %v", r, fake.snapArgs)
	}
	for _, id := range []string{"getTableSnapshotGoBackPlan", "revertTableToSnapshot"} {
		if !forwardsToLeader(operationOf(t, id)) {
			t.Errorf("%s is not run by the leader", id)
		}
	}
	for code, st := range map[problem.Code]int{problem.CloneSnapshotDisabled: 403, problem.TableReferenced: 409, problem.TableChanged: 409, problem.SnapshotNotReady: 409, problem.RestoreCountMismatch: 409, problem.NotFound: 404} {
		fake.snapFail = problem.New(code, "refused")
		wantProblem(t, e.do(req{method: "POST", path: base + "/go-back", bearer: admin, body: `{"confirm":"public.orders"}`}), st, string(code))
		wantProblem(t, e.do(req{method: "GET", path: base + "/go-back-plan", bearer: ops}), st, string(code))
	}
}
