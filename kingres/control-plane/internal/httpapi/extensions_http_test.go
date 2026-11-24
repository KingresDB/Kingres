// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
)

// extensionOperationIDs are the operations of contract 0.30.0 (tag Extensions).
var extensionOperationIDs = []string{
	"listExtensionCatalog", "getExtensionCatalogEntry", "getExtensionPackages", "listDatabaseExtensions", "installDatabaseExtension",
	"updateDatabaseExtension", "removeDatabaseExtension", "getDatabaseExtensionCatalogue", "planDatabaseExtensionSwitch",
	"getDatabaseFeatureSet", "getPreloadLibraries", "setPreloadLibraries", "checkPreloadLibraries", "planPreloadLibraries",
}

// Every operation of contract 0.30.0 is routed, needs its role and, on a server that manages no instance, answers 422 unsupported_operation to a caller that
// has the role.
func TestExtensionOperationsNeedTheirRoleAndAnInstance(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	byID := map[string]contract.Operation{}
	for _, op := range contract.Operations() {
		byID[op.ID] = op
	}
	for _, id := range extensionOperationIDs {
		op, ok := byID[id]
		if !ok {
			t.Fatalf("%s is not an operation of the contract", id)
		}
		if _, ok := e.srv.handlers()[id]; !ok {
			t.Errorf("%s has no handler", id)
		}
		path := concretePath(op.Path)
		if w := e.do(req{method: op.Method, path: path, body: bodyFor0(op.Method)}); w.Code != http.StatusUnauthorized {
			t.Errorf("%s without credentials: status %d, want 401", id, w.Code)
		}
		if op.Role == "kingres_admin" {
			if w := e.do(req{method: op.Method, path: path, bearer: e.token(auth.RoleReadonly), body: bodyFor0(op.Method)}); w.Code != http.StatusForbidden {
				t.Errorf("%s as readonly: status %d, want 403", id, w.Code)
			}
		}
		wantProblem(t, e.do(req{method: op.Method, path: path, bearer: e.token(auth.RoleAdmin), body: bodyFor0(op.Method)}), 422, "unsupported_operation")
	}
}

func withOps(o *ops.Ops) func(*Deps) { return func(d *Deps) { d.Ops = o } }

// The registry is served from the embedded file; a name that the registry has not is 404; the route of the files of the servers is not taken for a name.
func TestExtensionCatalogOverHTTP(t *testing.T) {
	e := newEnv(t, withOps(&ops.Ops{ServerHost: "a", Log: slog.New(slog.DiscardHandler)}))
	e.initialize()
	ro := e.token(auth.RoleReadonly)
	m := decode(t, e.do(req{method: "GET", path: "/api/v1/extensions", bearer: ro}))
	items, _ := m["items"].([]any)
	names := map[string]map[string]any{}
	for _, it := range items {
		x := it.(map[string]any)
		names[x["name"].(string)] = x
	}
	for _, n := range []string{"plpgsql", "pg_stat_statements", "citus", "timescaledb"} {
		if names[n] == nil {
			t.Errorf("%s is not in the catalog", n)
		}
	}
	if c := names["citus"]; c["status"] != "refused" || c["bundled"] != false || c["overlaps"] != "sharding" || c["compatibility"].(map[string]any)["colour"] != "red" {
		t.Errorf("citus %+v", c)
	}
	if m["revision"] == "" || m["revision"] == nil {
		t.Error("no revision")
	}
	if w := e.do(req{method: "GET", path: "/api/v1/extensions/citus", bearer: ro}); w.Code != 200 || decode(t, w)["name"] != "citus" {
		t.Errorf("citus: %d %s", w.Code, w.Body.String())
	}
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/extensions/not-in-it", bearer: ro}), 404, "not_found")
	// The files of the servers: a server that cannot be read is listed as missing, not an error, and the route is not the one of an extension named "packages".
	w := e.do(req{method: "GET", path: "/api/v1/extensions/packages", bearer: ro})
	if w.Code != 200 {
		t.Fatalf("packages: %d %s", w.Code, w.Body.String())
	}
	if p := decode(t, w); p["partial"] != true {
		t.Errorf("packages %+v", p)
	}
	// A plan for a database that is not there is never made.
	if w := e.do(req{method: "POST", path: "/api/v1/databases/shop/extensions/citus/switch-plan", bearer: ro, body: map[string]any{"state": "on"}}); w.Code == 200 {
		t.Errorf("a plan was made for a database that does not exist: %s", w.Body.String())
	}
	// The cluster overview says nothing about unsupported use by default.
	if m := decode(t, e.do(req{method: "GET", path: "/api/v1/cluster", bearer: ro})); m["unsupported"] != nil {
		t.Errorf("unsupported is shown while the escape hatch is off: %v", m["unsupported"])
	}
}

// The cluster status shows the unsupported flag while the escape hatch is on.
func TestClusterStatusShowsTheEscapeHatch(t *testing.T) {
	e := newEnv(t, withOps(&ops.Ops{ServerHost: "a", ExtAllowUnlisted: true, Log: slog.New(slog.DiscardHandler)}))
	e.initialize()
	m := decode(t, e.do(req{method: "GET", path: "/api/v1/cluster", bearer: e.token(auth.RoleReadonly)}))
	if m["unsupported"] != true {
		t.Fatalf("cluster %+v", m)
	}
	if r, _ := m["unsupportedReasons"].([]any); len(r) != 1 {
		t.Errorf("reasons %v", m["unsupportedReasons"])
	}
}

// An operation that starts a task records the task in the audit event as a field (contract 0.30.0), not only as a detail.
func TestAuditEventCarriesTheTaskItStarted(t *testing.T) {
	e := newEnvWith(t, func(s *Server) map[string]handlerFunc {
		m := s.handlers()
		m["installDatabaseExtension"] = func(c *call, w http.ResponseWriter, r *http.Request) error {
			c.addDetails(map[string]any{"taskId": int64(77)})
			w.WriteHeader(http.StatusAccepted)
			return nil
		}
		m["checkPreloadLibraries"] = func(c *call, w http.ResponseWriter, r *http.Request) error {
			w.WriteHeader(http.StatusAccepted)
			return nil
		}
		return m
	})
	e.initialize()
	admin := e.token(auth.RoleAdmin)
	if w := e.do(req{method: "POST", path: "/api/v1/databases/shop/extensions", bearer: admin, body: map[string]any{"name": "x"}}); w.Code != 202 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if w := e.do(req{method: "POST", path: "/api/v1/cluster/preload/check", bearer: admin, body: map[string]any{"libraries": []string{}}}); w.Code != 202 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	evs, err := e.audit.Query(context.Background(), audit.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	var got = map[string]*int64{}
	for _, ev := range evs {
		got[ev.Action] = ev.TaskID
	}
	if got["installDatabaseExtension"] == nil || *got["installDatabaseExtension"] != 77 {
		t.Errorf("install: %v", got["installDatabaseExtension"])
	}
	if v, ok := got["checkPreloadLibraries"]; !ok || v != nil {
		t.Errorf("an event of an action that started no task has no task id: %v %v", v, ok)
	}
}
