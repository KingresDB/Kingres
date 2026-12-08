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
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// fakeCloneSnapshot keeps the document in memory and checks it like internal/ops does.
type fakeCloneSnapshot struct {
	cur  clonesnap.Settings
	fail error
	// planArgs are the arguments of the last plan; planFail is what the plan answers instead of a plan.
	planArgs []string
	planFail error
	// reopenArgs are the arguments of the last reopen; reopenFail is what it answers instead of a task.
	reopenArgs []string
	reopenFail error
	// cloneReq is the last request of cloneDatabase and cloneActor its actor; cloneFail is what it answers instead of a task.
	cloneReq   *clonesnap.CloneRequest
	cloneActor string
	cloneFail  error
	// The snapshots: the last calls and what they answer instead of a result.
	snapReq        *clonesnap.SnapshotRequest
	tableSnapReq   *clonesnap.TableSnapshotRequest
	tableGoBackReq *clonesnap.TableGoBackRequest
	snapUpdate     *clonesnap.SnapshotUpdate
	snapArgs       []string
	snapFail       error
	goBack         *clonesnap.GoBackRequest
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

// ClonePlan is the plan that the fake returns for the tests of getDatabaseClonePlan.
func (f *fakeCloneSnapshot) DatabaseClonePlanOf(_ context.Context, db, mode, from, strategy, purpose string) (clonesnap.Plan, error) {
	f.planArgs = []string{db, mode, from, strategy, purpose}
	if f.planFail != nil {
		return clonesnap.Plan{}, f.planFail
	}
	return clonesnap.BuildPlan(clonesnap.PlanInput{Mode: orDefault(mode, clonesnap.ModeData), Source: db, From: from, Settings: f.cur.Clone,
		Reports: []clonesnap.InstanceStorage{{ServerID: "s1", InstanceID: 1, GroupID: 1, Role: "primary", DeviceID: "d1", WalDeviceID: "d1", FsType: "0xef53",
			DataDirTotalBytes: 100 << 30, DataDirFreeBytes: 80 << 30, WalDirFreeBytes: 80 << 30, DatabaseBytes: 1 << 30, FileCopyMethodEffective: "copy", BlocksShare: clonesnap.ShareNo, CopyBytesPerSecond: 100 << 20}}}), nil
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func TestDatabaseClonePlanMatchesTheContractAndTheRoles(t *testing.T) {
	fake := &fakeCloneSnapshot{cur: clonesnap.Default()}
	e := newEnv(t, func(d *Deps) { d.CloneSnapshot = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	admin, ops, ro := e.token(auth.RoleAdmin), e.token(auth.RoleOps), e.token(auth.RoleReadonly)

	if w := e.do(req{method: "GET", path: "/api/v1/databases/sales/clone-plan", bearer: ro}); w.Code != 403 {
		t.Errorf("readonly: %d", w.Code)
	}
	if w := e.do(req{method: "GET", path: "/api/v1/databases/sales/clone-plan"}); w.Code != 401 {
		t.Errorf("no sign-in: %d", w.Code)
	}
	for name, tok := range map[string]string{"ops": ops, "admin": admin} {
		w := e.do(req{method: "GET", path: "/api/v1/databases/sales/clone-plan?mode=structure&strategy=walLog", bearer: tok})
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
		if err := chk.validateResponse("getDatabaseClonePlan", "200", w.Body.Bytes()); err != nil {
			t.Errorf("the plan does not match the contract: %v\n%s", err, w.Body.String())
		}
		if got := strings.Join(fake.planArgs, "|"); got != "sales|structure||walLog|" {
			t.Errorf("the arguments of the plan: %s", got)
		}
	}
	// A value that is not in the enum is a 400 and the service is not asked.
	fake.planArgs = nil
	if w := e.do(req{method: "GET", path: "/api/v1/databases/sales/clone-plan?mode=everything", bearer: ops}); w.Code != 400 || fake.planArgs != nil {
		t.Errorf("a wrong mode: %d %v", w.Code, fake.planArgs)
	}
	if !forwardsToLeader(operationOf(t, "getDatabaseClonePlan")) {
		t.Error("the plan is not run by the leader (the storage report is a leader-only call)")
	}
	// The refusals of the service pass through with their codes: off (403), the limit of ten seconds (429 with Retry-After).
	fake.planFail = problem.New(problem.CloneSnapshotDisabled, "off")
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/databases/sales/clone-plan", bearer: ops}), 403, "clone_snapshot_disabled")
	fake.planFail = problem.New(problem.RateLimited, "too soon").WithRetryAfter(7)
	w := e.do(req{method: "GET", path: "/api/v1/databases/sales/clone-plan", bearer: ops})
	wantProblem(t, w, 429, "rate_limited")
	if w.Header().Get("Retry-After") != "7" {
		t.Errorf("Retry-After: %q", w.Header().Get("Retry-After"))
	}
}

func (f *fakeCloneSnapshot) ReopenDatabase(_ context.Context, db, actor string) (task.Task, error) {
	f.reopenArgs = []string{db, actor}
	if f.reopenFail != nil {
		return task.Task{}, f.reopenFail
	}
	t := fakeTask("database.reopen")
	t.SubjectType, t.SubjectID = "database", db
	return t, nil
}

// reopenDatabase: the role admin, 202 with the task, always allowed (the fake has the part off), and the refusals of the service keep their codes.
func TestReopenDatabaseMatchesTheContractAndTheRoles(t *testing.T) {
	fake := &fakeCloneSnapshot{cur: clonesnap.Default()}
	e := newEnv(t, func(d *Deps) { d.CloneSnapshot = fake })
	e.initialize()
	admin, ops, ro := e.token(auth.RoleAdmin), e.token(auth.RoleOps), e.token(auth.RoleReadonly)
	for name, tok := range map[string]string{"ops": ops, "readonly": ro} {
		if w := e.do(req{method: "POST", path: "/api/v1/databases/sales/reopen", bearer: tok}); w.Code != 403 {
			t.Errorf("the role %s: %d", name, w.Code)
		}
	}
	if w := e.do(req{method: "POST", path: "/api/v1/databases/sales/reopen"}); w.Code != 401 {
		t.Errorf("no sign-in: %d", w.Code)
	}
	if fake.reopenArgs != nil {
		t.Fatalf("a refused request reached the service: %v", fake.reopenArgs)
	}
	w := e.do(req{method: "POST", path: "/api/v1/databases/sales/reopen", bearer: admin})
	if w.Code != 202 || w.Header().Get("Location") == "" || !strings.Contains(w.Body.String(), "database.reopen") {
		t.Fatalf("reopenDatabase: %d %s", w.Code, w.Body.String())
	}
	if len(fake.reopenArgs) != 2 || fake.reopenArgs[0] != "sales" || fake.reopenArgs[1] == "" {
		t.Errorf("the arguments: %v", fake.reopenArgs)
	}
	if !forwardsToLeader(operationOf(t, "reopenDatabase")) {
		t.Error("reopenDatabase is not run by the leader")
	}
	fake.reopenFail = problem.New(problem.ClosureTaskRunning, "task 12 closed it")
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/databases/sales/reopen", bearer: admin}), 409, "closure_task_running")
	fake.reopenFail = problem.New(problem.NotFound, "not closed")
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/databases/sales/reopen", bearer: admin}), 404, "not_found")
}

func (f *fakeCloneSnapshot) CloneDatabase(_ context.Context, req clonesnap.CloneRequest, actor string) (task.Task, error) {
	f.cloneReq, f.cloneActor = &req, actor
	if f.cloneFail != nil {
		return task.Task{}, f.cloneFail
	}
	t := fakeTask("database.clone")
	t.SubjectType, t.SubjectID = "database", req.Name
	return t, nil
}

// cloneDatabase: the role admin, a closed body, 202 with the task, the source of the path and the actor reach the service, and its refusals keep their codes.
func TestCloneDatabaseMatchesTheContractAndTheRoles(t *testing.T) {
	fake := &fakeCloneSnapshot{cur: clonesnap.Default()}
	e := newEnv(t, func(d *Deps) { d.CloneSnapshot = fake })
	e.initialize()
	admin, ops := e.token(auth.RoleAdmin), e.token(auth.RoleOps)
	body := `{"name":"sales_test","mode":"data","acknowledgeClosure":true,"expectedClosedSecondsMax":40}`
	if w := e.do(req{method: "POST", path: "/api/v1/databases/sales/clone", bearer: ops, body: body}); w.Code != 403 {
		t.Errorf("ops: %d", w.Code)
	}
	if w := e.do(req{method: "POST", path: "/api/v1/databases/sales/clone", body: body}); w.Code != 401 {
		t.Errorf("no sign-in: %d", w.Code)
	}
	if fake.cloneReq != nil {
		t.Fatal("a refused request reached the service")
	}
	// A body with a member that is not in the schema is refused before the service is asked.
	if w := e.do(req{method: "POST", path: "/api/v1/databases/sales/clone", bearer: admin, body: `{"name":"x","mode":"data","acknowledgeClosure":true,"expectedClosedSecondsMax":1,"bogus":1}`}); w.Code != 400 || fake.cloneReq != nil {
		t.Errorf("an unknown member: %d", w.Code)
	}
	w := e.do(req{method: "POST", path: "/api/v1/databases/sales/clone", bearer: admin, body: body})
	if w.Code != 202 || w.Header().Get("Location") == "" || !strings.Contains(w.Body.String(), "database.clone") {
		t.Fatalf("cloneDatabase: %d %s", w.Code, w.Body.String())
	}
	if r := fake.cloneReq; r == nil || r.Source != "sales" || r.Name != "sales_test" || !r.AcknowledgeClosure || r.ExpectedClosedSecondsMax != 40 || fake.cloneActor == "" {
		t.Errorf("the request that reached the service: %+v by %q", r, fake.cloneActor)
	}
	if !forwardsToLeader(operationOf(t, "cloneDatabase")) {
		t.Error("cloneDatabase is not run by the leader")
	}
	for code, st := range map[problem.Code]int{problem.CloneSnapshotDisabled: 403, problem.PlanChanged: 409, problem.DatabaseClosed: 409, problem.InsufficientDisk: 409, problem.LedgerInUse: 409, problem.NotFound: 404, problem.AlreadyExists: 409} {
		fake.cloneFail = problem.New(code, "refused")
		wantProblem(t, e.do(req{method: "POST", path: "/api/v1/databases/sales/clone", bearer: admin, body: body}), st, string(code))
	}
}

// cloneDatabaseFromSnapshot: the role admin, a closed body that has no confirmation of a closure, the database and the snapshot of the path reach the service, and the refusals
// keep their codes.
func TestCloneDatabaseFromSnapshotMatchesTheContractAndTheRoles(t *testing.T) {
	fake := &fakeCloneSnapshot{cur: clonesnap.Default()}
	e := newEnv(t, func(d *Deps) { d.CloneSnapshot = fake })
	e.initialize()
	admin, ops := e.token(auth.RoleAdmin), e.token(auth.RoleOps)
	const path = "/api/v1/databases/sales/snapshots/7/clone"
	body := `{"name":"sales_as_it_was","mode":"structure"}`
	if w := e.do(req{method: "POST", path: path, bearer: ops, body: body}); w.Code != 403 {
		t.Errorf("ops: %d", w.Code)
	}
	if w := e.do(req{method: "POST", path: path, body: body}); w.Code != 401 {
		t.Errorf("no sign-in: %d", w.Code)
	}
	// The confirmation of a closure is not a member of this body: nothing is closed.
	for _, b := range []string{`{"name":"x","acknowledgeClosure":true}`, `{"name":"x","expectedClosedSecondsMax":3}`, `{"name":"x","bogus":1}`} {
		if w := e.do(req{method: "POST", path: path, bearer: admin, body: b}); w.Code != 400 {
			t.Errorf("body %s: %d", b, w.Code)
		}
	}
	if fake.cloneReq != nil {
		t.Fatal("a refused request reached the service")
	}
	if w := e.do(req{method: "POST", path: "/api/v1/databases/sales/snapshots/0x/clone", bearer: admin, body: body}); w.Code != 400 || fake.cloneReq != nil {
		t.Errorf("a snapshot id that is not a number: %d", w.Code)
	}
	w := e.do(req{method: "POST", path: path, bearer: admin, body: body})
	if w.Code != 202 || w.Header().Get("Location") == "" || !strings.Contains(w.Body.String(), "database.clone") {
		t.Fatalf("cloneDatabaseFromSnapshot: %d %s", w.Code, w.Body.String())
	}
	if r := fake.cloneReq; r == nil || r.Source != "sales" || r.Snapshot != 7 || r.Name != "sales_as_it_was" || r.Mode != "structure" || r.AcknowledgeClosure || fake.cloneActor == "" {
		t.Errorf("the request that reached the service: %+v by %q", r, fake.cloneActor)
	}
	if !forwardsToLeader(operationOf(t, "cloneDatabaseFromSnapshot")) {
		t.Error("cloneDatabaseFromSnapshot is not run by the leader")
	}
	for code, st := range map[problem.Code]int{problem.CloneSnapshotDisabled: 403, problem.TopologyChanged: 409, problem.SnapshotNotReady: 409, problem.LedgerInUse: 409, problem.NotFound: 404, problem.AlreadyExists: 409} {
		fake.cloneFail = problem.New(code, "refused")
		wantProblem(t, e.do(req{method: "POST", path: path, bearer: admin, body: body}), st, string(code))
	}
}
