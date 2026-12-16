// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
)

// warmStore is the settings document in memory; it can be made unreadable. It counts the loads.
type warmStore struct {
	mu    sync.Mutex
	raw   []byte
	fail  error
	loads int
}

func (m *warmStore) Load(context.Context) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loads++
	if m.fail != nil {
		return nil, false, m.fail
	}
	return m.raw, m.raw != nil, nil
}

func (m *warmStore) Update(_ context.Context, f func([]byte) ([]byte, error)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return m.fail
	}
	next, err := f(m.raw)
	if err != nil {
		return err
	}
	m.raw = next
	return nil
}

// warmEnv is an HTTP environment whose Warm-up core has the settings in memory and a system database that fails the test when it is used:
// whatever the handler does before it has read an "on" is visible as a call of Run.
type warmEnv struct {
	*env
	store *warmStore
	mu    sync.Mutex
	runs  int
}

func newWarmEnv(t *testing.T) *warmEnv {
	t.Helper()
	we := &warmEnv{store: &warmStore{}}
	run := func(context.Context, func(pgx.Tx) error) error {
		we.mu.Lock()
		we.runs++
		we.mu.Unlock()
		return errors.New("the system database is not reachable in this test")
	}
	r := &warmup.Reader{Store: we.store}
	core := &warmup.Core{Run: run, Reader: r, Service: &warmup.Service{Reader: r}}
	o := &ops.Ops{ServerHost: "a", Log: slog.New(slog.DiscardHandler)}
	o.UseWarmup(core)
	we.env = newEnv(t, withOps(o))
	we.env.initialize()
	return we
}

func (we *warmEnv) sessions() int {
	we.mu.Lock()
	defer we.mu.Unlock()
	return we.runs
}

// builtWarmupOperations are the operations of the tag that have a handler, with the part each needs.
func builtWarmupOperations(t *testing.T, e *env) map[string]contract.Operation {
	t.Helper()
	byID := map[string]contract.Operation{}
	for _, op := range contract.Operations() {
		byID[op.ID] = op
	}
	out := map[string]contract.Operation{}
	for id := range e.srv.warmupHandlers() {
		op, ok := byID[id]
		if !ok {
			t.Fatalf("handler %s is not an operation of the contract", id)
		}
		out[id] = op
	}
	return out
}

// Rule 1, test 3.1 of the design: with the switches off (a cluster that never wrote the document) every operation that needs a part answers
// 409 warmup_disabled before anything is read, resolved or opened. The recording system database is never used by them.
func TestWarmupOperationsAnswer409WhileOff(t *testing.T) {
	we := newWarmEnv(t)
	admin := we.token(auth.RoleAdmin)
	built := builtWarmupOperations(t, we.env)
	var gated []string
	for id := range built {
		if _, needs := warmupPart[id]; needs {
			gated = append(gated, id)
		}
	}
	sort.Strings(gated)
	if len(gated) == 0 {
		t.Fatal("no gated operation is built")
	}
	for _, id := range gated {
		op := built[id]
		before := we.sessions()
		w := we.do(req{method: op.Method, path: concretePath(op.Path), bearer: admin, body: bodyFor0(op.Method)})
		wantProblem(t, w, http.StatusConflict, "warmup_disabled")
		if we.sessions() != before {
			t.Errorf("%s used the system database before it knew the feature is on", id)
		}
	}
	// A reference of the table: the gated set is what the design lists for the built operations.
	for _, id := range []string{"pauseAllWarming", "setServerWarmupSettings", "listWarmupDatabases", "listWarmTables", "getWarmPolicy", "deleteWarmPolicy", "putWarmPolicy", "previewWarmPolicy", "adoptWarmPolicy", "getWarmupReport", "refreshWarmupReport", "listWarmupRuns", "getWarmupRun"} {
		if _, ok := built[id]; !ok {
			t.Errorf("%s is not built", id)
		}
	}
}

// The master switch alone is not enough for a part, and a part alone is not enough without the master switch: the 409 names the one that is off.
func TestWarmupGateNamesTheSwitchThatIsOff(t *testing.T) {
	we := newWarmEnv(t)
	admin := we.token(auth.RoleAdmin)
	path := "/api/v1/warmup/tables"
	we.store.raw = []byte(`{"enabled": false, "keeper": {"enabled": true}}`)
	m := wantProblem(t, we.do(req{method: "GET", path: path, bearer: admin}), 409, "warmup_disabled")
	if d, _ := m["detail"].(string); d == "" || !contains(d, "master switch") {
		t.Errorf("part on, master off: detail %q", d)
	}
	we.store.raw = []byte(`{"enabled": true, "keeper": {"enabled": false}}`)
	m = wantProblem(t, we.do(req{method: "GET", path: path, bearer: admin}), 409, "warmup_disabled")
	if d, _ := m["detail"].(string); !contains(d, `"keeper"`) {
		t.Errorf("master on, part off: detail %q", d)
	}
	// Both on: the gate lets the handler go on to the system database (which is not reachable here: 5xx or 503, never 409).
	we.store.raw = []byte(`{"enabled": true, "keeper": {"enabled": true}}`)
	before := we.sessions()
	w := we.do(req{method: "GET", path: path, bearer: admin})
	if w.Code == http.StatusConflict {
		t.Errorf("both switches on: still 409: %s", w.Body.String())
	}
	if we.sessions() == before {
		t.Error("both switches on: the handler did not go on to the system database")
	}
}

// A failed read is not "off": the answer is 503 and nothing is started or read.
func TestWarmupGateAnswers503WhenTheSettingsCannotBeRead(t *testing.T) {
	we := newWarmEnv(t)
	admin := we.token(auth.RoleAdmin)
	we.store.fail = errors.New("the system database is down")
	before := we.sessions()
	w := we.do(req{method: "GET", path: "/api/v1/warmup/runs", bearer: admin})
	wantProblem(t, w, http.StatusServiceUnavailable, "service_unavailable")
	if we.sessions() != before {
		t.Error("an unreadable switch let the handler read the system database")
	}
	if w.Header().Get("Retry-After") == "" {
		t.Error("no Retry-After on the 503")
	}
}

// The switch is read at every request: no copy is kept in the handler.
func TestWarmupGateReadsTheSwitchAtEveryRequest(t *testing.T) {
	we := newWarmEnv(t)
	admin := we.token(auth.RoleAdmin)
	for i := 0; i < 3; i++ {
		before := we.store.loads
		wantProblem(t, we.do(req{method: "GET", path: "/api/v1/warmup/runs", bearer: admin}), 409, "warmup_disabled")
		if we.store.loads <= before {
			t.Fatalf("request %d did not read the settings", i)
		}
	}
	we.store.raw = []byte(`{"enabled": true, "manual": {"enabled": true}}`)
	if w := we.do(req{method: "GET", path: "/api/v1/warmup/runs", bearer: admin}); w.Code == http.StatusConflict {
		t.Error("a change of the stored switch was not seen by the next request")
	}
	we.store.raw = []byte(`{"enabled": false, "manual": {"enabled": true}}`)
	wantProblem(t, we.do(req{method: "GET", path: "/api/v1/warmup/runs", bearer: admin}), 409, "warmup_disabled")
}

// The roles of the contract hold: a read needs kingres_readonly, a change of the settings needs kingres_admin, the pause kingres_ops.
func TestWarmupOperationsNeedTheirRole(t *testing.T) {
	we := newWarmEnv(t)
	for id, op := range builtWarmupOperations(t, we.env) {
		if op.Role == "none" {
			continue // a setup operation: the setup token, not a role (see TestCheckSetupMemoryNeedsTheSetupTokenAndReportsTheHost)
		}
		path := concretePath(op.Path)
		if w := we.do(req{method: op.Method, path: path, body: bodyFor0(op.Method)}); w.Code != http.StatusUnauthorized {
			t.Errorf("%s without credentials: %d, want 401", id, w.Code)
		}
		switch op.Role {
		case "kingres_admin":
			if w := we.do(req{method: op.Method, path: path, bearer: we.token(auth.RoleReadonly), body: bodyFor0(op.Method)}); w.Code != http.StatusForbidden {
				t.Errorf("%s as readonly: %d, want 403", id, w.Code)
			}
		case "kingres_ops":
			if w := we.do(req{method: op.Method, path: path, bearer: we.token(auth.RoleReadonly), body: bodyFor0(op.Method)}); w.Code != http.StatusForbidden {
				t.Errorf("%s as readonly: %d, want 403", id, w.Code)
			}
		}
	}
}

// Every operation of the tag has a handler now: none answers 422 unsupported_operation because it is not built.
func TestEveryWarmupOperationIsBuilt(t *testing.T) {
	we := newWarmEnv(t)
	handlers := we.srv.warmupHandlers()
	for _, op := range contract.Operations() {
		if op.Tag != "Warm-up" {
			continue
		}
		if _, ok := handlers[op.ID]; !ok {
			t.Errorf("%s has no handler", op.ID)
		}
	}
}

// The host report is behind the master switch like the rest of the tag: off, both operations answer 409 warmup_disabled before any read.
func TestTheHostReportOperationsAnswerWarmupDisabledWhileItIsOff(t *testing.T) {
	we := newWarmEnv(t)
	admin := we.token(auth.RoleAdmin)
	we.store.raw = []byte(`{"enabled": false}`)
	for _, id := range []string{"getHostReport", "refreshHostReport"} {
		var op contract.Operation
		for _, o := range contract.Operations() {
			if o.ID == id {
				op = o
			}
		}
		wantProblem(t, we.do(req{method: op.Method, path: concretePath(op.Path), bearer: admin, body: bodyFor0(op.Method)}), 409, "warmup_disabled")
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

// checkSetupMemory works with the setup token only, reads the host and writes nothing; it is not behind the switch of Warm-up.
func TestCheckSetupMemoryNeedsTheSetupTokenAndReportsTheHost(t *testing.T) {
	e := newEnv(t)
	tok := readToken(t, e)
	path := "/api/v1/setup/memory-check"
	wantProblem(t, e.do(req{method: "POST", path: path, body: map[string]any{}}), 401, "setup_token_invalid")
	w := e.do(req{method: "POST", path: path, header: map[string]string{"X-Setup-Token": tok}, body: map[string]any{}})
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	m := decode(t, w)
	if _, ok := m["hugePages"].(map[string]any); !ok || m["reasons"] == nil || m["warnings"] == nil {
		t.Errorf("answer %v", m)
	}
	w = e.do(req{method: "POST", path: path, header: map[string]string{"X-Setup-Token": tok}, body: map[string]any{"walDirectory": "/var/lib/kingres/wal"}})
	if ws, _ := decode(t, w)["warnings"].([]any); len(ws) != 1 {
		t.Errorf("a WAL directory is not checked yet and the answer must say so: %s", w.Body.String())
	}
	wantProblem(t, e.do(req{method: "POST", path: path, header: map[string]string{"X-Setup-Token": tok}, body: map[string]any{"bogus": 1}}), 400, "validation_failed")
	e.initialize()
	wantProblem(t, e.do(req{method: "POST", path: path, header: map[string]string{"X-Setup-Token": tok}, body: map[string]any{}}), 422, "node_state_invalid")
}

// Switching a database on is behind the parts manual or keeper and reads them before any database is looked at; the body is closed and needs enabled.
func TestSetWarmupDatabaseOnNeedsAPart(t *testing.T) {
	we := newWarmEnv(t)
	admin := we.token(auth.RoleAdmin)
	path := "/api/v1/warmup/databases/shop"
	before := we.sessions()
	wantProblem(t, we.do(req{method: "PUT", path: path, bearer: admin, body: map[string]any{"enabled": true}}), 409, "warmup_disabled")
	we.store.raw = []byte(`{"enabled": true, "advice": {"enabled": true}}`) // another part is no substitute
	wantProblem(t, we.do(req{method: "PUT", path: path, bearer: admin, body: map[string]any{"enabled": true}}), 409, "warmup_disabled")
	if we.sessions() != before {
		t.Error("the system database was used before the gate was passed")
	}
	wantProblem(t, we.do(req{method: "PUT", path: path, bearer: admin, body: map[string]any{"enabled": true, "revokePublic": true}}), 409, "warmup_disabled")
	wantProblem(t, we.do(req{method: "PUT", path: path, bearer: admin, body: map[string]any{}}), 400, "validation_failed")
	wantProblem(t, we.do(req{method: "PUT", path: path, bearer: admin, body: map[string]any{"enabled": true, "x": 1}}), 400, "validation_failed")
	wantProblem(t, we.do(req{method: "PUT", path: path, bearer: we.token(auth.RoleOps), body: map[string]any{"enabled": true}}), 403, "forbidden")
}

// With a memory quota the check shows the figures of the calculator for the one instance the setup creates and what a profile would be refused for;
// balanced is never refused, and a bad profile is a 400 that names the field.
func TestCheckSetupMemoryShowsTheCalculatorForTheProfile(t *testing.T) {
	old := cluster.PhysicalMB
	cluster.PhysicalMB = func() (int64, bool) { return 4096, true }
	defer func() { cluster.PhysicalMB = old }()
	e := newEnv(t)
	tok := readToken(t, e)
	path := "/api/v1/setup/memory-check"
	post := func(body map[string]any) *httptest.ResponseRecorder {
		return e.do(req{method: "POST", path: path, header: map[string]string{"X-Setup-Token": tok}, body: body})
	}
	m := decode(t, post(map[string]any{"memoryQuota": map[string]any{"totalMegabytes": 4096, "profile": "analytic"}}))
	mem, _ := m["memory"].(map[string]any)
	if mem == nil || mem["physicalMegabytes"] != float64(4096) || mem["ceilingPercent"] != float64(50) {
		t.Fatalf("memory figures: %v", m)
	}
	if r, _ := mem["refused"].([]any); len(r) != 1 || r[0].(map[string]any)["reason"] != "memory_overcommitted" {
		t.Errorf("analytic on the whole memory: %v", mem["refused"])
	}
	if l, _ := mem["largestQuotaMegabytes"].(float64); l < 512 || l >= 4096 {
		t.Errorf("largest quota %v", mem["largestQuotaMegabytes"])
	}
	m = decode(t, post(map[string]any{"memoryQuota": map[string]any{"totalMegabytes": 4096}}))
	if r, _ := m["memory"].(map[string]any)["refused"].([]any); len(r) != 0 {
		t.Errorf("a quota alone is accepted as before: %v", r)
	}
	if _, has := decode(t, post(map[string]any{}))["memory"]; has {
		t.Error("figures without a quota")
	}
	wantProblem(t, post(map[string]any{"memoryQuota": map[string]any{"totalMegabytes": 4096, "profile": "fast"}}), 400, "validation_failed")
}

// fakeSetup is the setup service of a server that can manage an instance; it records what it was asked to start.
type fakeSetup struct {
	inits []api.InitClusterRequest
	joins []api.JoinClusterRequest
	// joinErr is what Join answers (nil: a task).
	joinErr error
}

func (f *fakeSetup) Enabled() bool { return true }
func (f *fakeSetup) Init(r api.InitClusterRequest, _ string) (task.Task, error) {
	f.inits = append(f.inits, r)
	return task.Task{ID: 1}, nil
}
func (f *fakeSetup) Join(r api.JoinClusterRequest, _ string) (task.Task, error) {
	f.joins = append(f.joins, r)
	if f.joinErr != nil {
		return task.Task{}, f.joinErr
	}
	return task.Task{ID: 2}, nil
}
func (f *fakeSetup) Joinable() bool { return true }

// The memory profile at the setup and the join is checked on this machine before a task starts: balanced is accepted as in 0.2.0, a profile the
// calculator refuses is 409 and starts nothing, and the accepted profile reaches the service.
func TestInitAndJoinRefuseAProfileTheCalculatorRefuses(t *testing.T) {
	old := cluster.PhysicalMB
	cluster.PhysicalMB = func() (int64, bool) { return 4096, true }
	defer func() { cluster.PhysicalMB = old }()
	fs := &fakeSetup{}
	dir := t.TempDir()
	e := newEnv(t, func(d *Deps) { d.SetupService, d.DataDir = fs, dir })
	tok := readToken(t, e)
	initBody := func(q map[string]any) map[string]any {
		return map[string]any{"clusterName": "c", "admin": map[string]any{"username": "admin", "password": "a-very-long-password"},
			"dataPaths": map[string]any{"dataDirectory": dir}, "memoryQuota": q}
	}
	post := func(path string, body map[string]any) *httptest.ResponseRecorder {
		return e.do(req{method: "POST", path: path, header: map[string]string{"X-Setup-Token": tok}, body: body})
	}
	w := post("/api/v1/setup/init-cluster", initBody(map[string]any{"totalMegabytes": 4096, "profile": "analytic"}))
	wantProblem(t, w, 409, "memory_overcommitted")
	if len(fs.inits) != 0 {
		t.Fatal("a refused profile started the setup")
	}
	if w := post("/api/v1/setup/init-cluster", initBody(map[string]any{"totalMegabytes": 4096})); w.Code != 202 {
		t.Fatalf("balanced on the whole memory is accepted as before: %d %s", w.Code, w.Body.String())
	}
	if w := post("/api/v1/setup/init-cluster", initBody(map[string]any{"totalMegabytes": 2048, "profile": "cache"})); w.Code != 202 {
		t.Fatalf("cache on half: %d %s", w.Code, w.Body.String())
	}
	if len(fs.inits) != 2 || fs.inits[1].MemoryQuota.Profile != "cache" {
		t.Errorf("the profile did not reach the service: %+v", fs.inits)
	}
	join := func(q map[string]any) map[string]any {
		return map[string]any{"existingNodeAddress": "10.0.0.1:8091", "admin": map[string]any{"username": "admin", "password": "x"},
			"dataPaths": map[string]any{"dataDirectory": dir}, "memoryQuota": q, "allowUnpinned": true}
	}
	wantProblem(t, post("/api/v1/setup/join-cluster", join(map[string]any{"totalMegabytes": 4096, "profile": "analytic"})), 409, "memory_overcommitted")
	if len(fs.joins) != 0 {
		t.Fatal("a refused profile started the join")
	}
	if w := post("/api/v1/setup/join-cluster", join(map[string]any{"totalMegabytes": 2048, "profile": "cache"})); w.Code != 202 {
		t.Fatalf("join with cache: %d %s", w.Code, w.Body.String())
	}
	if len(fs.joins) != 1 || fs.joins[0].MemoryQuota.Profile != "cache" {
		t.Errorf("the profile did not reach the service: %+v", fs.joins)
	}
}

// The body of `kingres-cli warmup policy set` and `warmup policy preview` carries only the options that a flag names; the options that are absent keep the stored value of an existing policy and the defaults of a new one (WarmPolicyOptionsInput).
// Such a body passes the validation of the request and reaches the handler (here it answers 409 warmup_disabled, since the switches are off), not 400 validation_failed.
func TestAWarmPolicyWithPartialOptionsPassesTheValidation(t *testing.T) {
	we := newWarmEnv(t)
	admin := we.token(auth.RoleAdmin)
	base := contract.BasePath + "/databases/sales/schemas/public/tables/orders/warm-policy"
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"PUT", base, map[string]any{"options": map[string]any{"priority": 200, "toast": true}}},
		{"POST", base + "/preview", map[string]any{"options": map[string]any{"indexes": true}}},
		{"POST", base + "/preview", map[string]any{}},
	} {
		w := we.do(req{method: c.method, path: c.path, bearer: admin, body: c.body})
		wantProblem(t, w, http.StatusConflict, "warmup_disabled")
	}
}
