// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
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

// An operation that is not built answers 422 unsupported_operation (it has no handler), whatever the switches say.
func TestWarmupOperationsThatAreNotBuiltAnswer422(t *testing.T) {
	we := newWarmEnv(t)
	admin := we.token(auth.RoleAdmin)
	we.store.raw = []byte(`{"enabled": true, "manual": {"enabled": true}, "keeper": {"enabled": true}}`)
	for _, id := range []string{"getHostReport", "startWarmupRun", "pauseWarmupRun", "moveWalDirectory", "getWalDirectory"} {
		var op contract.Operation
		for _, o := range contract.Operations() {
			if o.ID == id {
				op = o
			}
		}
		if _, built := we.srv.warmupHandlers()[id]; built {
			t.Errorf("%s is registered", id)
			continue
		}
		wantProblem(t, we.do(req{method: op.Method, path: concretePath(op.Path), bearer: admin, body: bodyFor0(op.Method)}), 422, "unsupported_operation")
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
