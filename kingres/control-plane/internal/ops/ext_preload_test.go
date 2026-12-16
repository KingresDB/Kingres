// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

func (c *extCluster) preloadIn(t *testing.T, libs []string, restart bool) (any, error) {
	t.Helper()
	return c.leader().PreparePreloadUpdate(context.Background(), "admin", api.PreloadUpdateRequest{Libraries: libs, Restart: restart, AcknowledgeDowntime: restart})
}

// A cluster whose preload list is "fxlib" now: the fake servers say so, so a read back after a change finds the new list.
func preloadCluster(t *testing.T, ids ...string) *extCluster {
	c := newExtCluster(t, ids...)
	c.store.libs = []string{"fxlib"}
	for _, id := range ids {
		c.backends[id].extra = []string{"fxlib"}
	}
	return c
}

func TestPreloadPrepareValidation(t *testing.T) {
	c := preloadCluster(t, "a")
	for name, libs := range map[string][]string{"fixed": {"kingres_ledger"}, "unknown": {"nothing_like_it"}, "twice": {"fxlib", "fxlib"}} {
		_, err := c.preloadIn(t, libs, false)
		p := wantCode(t, err, problem.ValidationFailed)
		if len(p.Errors) == 0 || p.Errors[0].Field != "/libraries" {
			t.Errorf("%s: %+v", name, p.Errors)
		}
	}
	// Restart needs the acknowledgement of the downtime.
	_, err := c.leader().PreparePreloadUpdate(context.Background(), "admin", api.PreloadUpdateRequest{Libraries: []string{"fxlib"}, Restart: true})
	p := wantCode(t, err, problem.ValidationFailed)
	if p.Errors[0].Field != "/acknowledgeDowntime" {
		t.Errorf("%+v", p.Errors)
	}
	// Adding and removing in one change is refused: the two orders are not the same.
	_, err = c.preloadIn(t, []string{"fxlib2"}, false)
	p = wantCode(t, err, problem.ValidationFailed)
	if !strings.Contains(p.Errors[0].Message, "add") {
		t.Errorf("%+v", p.Errors)
	}
}

func TestPreloadUpdateOrdersByRankAndKeepsTheHeadFirst(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	in, err := c.preloadIn(t, []string{"fxlib2", "fxlib"}, false)
	if err != nil {
		t.Fatal(err)
	}
	p := in.(preloadParams)
	if strings.Join(p.Effective, ",") != "kingres_shard,kingres_ledger,kingres_columnar,pg_stat_statements,kingres_ldap_password,fxlib,fxlib2" || strings.Join(p.Extra, ",") != "fxlib,fxlib2" || p.Direction != "add" || p.Restart {
		t.Fatalf("params %+v", p)
	}
	if len(p.Order) != 0 {
		t.Fatalf("no restart was asked for: %+v", p.Order)
	}
}

func TestPreloadUpdateTask(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	in, err := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	if err != nil {
		t.Fatal(err)
	}
	tk, _ := c.engine.Submit(context.Background(), KindPreloadUpdate, task.Subject{Type: "cluster", ID: "preload"}, in, "admin")
	names := stepNames(tk)
	if names[0] != "Check the libraries on server a" || names[1] != "Check the libraries on server b" || names[2] != "Write the list on server a" || names[4] != stepPreloadRecord ||
		names[len(names)-1] != stepPreloadRead {
		t.Fatalf("steps %v", names)
	}
	got := runTask(t, c.engine, tk.ID)
	if got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	// Nothing is written before every server has been checked; the record comes after the writes; the restarts come after the record, standbys first.
	var log []string
	for _, l := range c.log {
		log = append(log, l)
	}
	idx := func(prefix string) int {
		for i, l := range log {
			if strings.HasPrefix(l, prefix) {
				return i
			}
		}
		return -1
	}
	if !(idx("write a") >= 0 && idx("write b") > idx("write a") && idx("record") > idx("write b") && idx("restart") > idx("record")) {
		t.Fatalf("log %v", log)
	}
	var restarts []string
	for _, l := range log {
		if strings.HasPrefix(l, "restart") {
			restarts = append(restarts, l)
		}
	}
	// The topology of the fixture: primaries 1 (a, group 0) and 2 (b, group 1), standbys 10 (a, group 1) and 11 (b, group 0). Standbys first, the map group last.
	if strings.Join(restarts, "|") != "restart a 10|restart b 11|restart b 2|restart a 1" && strings.Join(restarts, "|") != "restart a 10|restart b 11|restart a 1|restart b 2" {
		t.Fatalf("restarts %v", restarts)
	}
	if restarts[0] != "restart a 10" || restarts[len(restarts)-1] != "restart a 1" {
		t.Fatalf("a standby first, the map group primary last: %v", restarts)
	}
	if strings.Join(c.store.libs, ",") != "fxlib,fxlib2" {
		t.Errorf("recorded %v", c.store.libs)
	}
	for _, id := range []string{"a", "b"} {
		if strings.Join(c.cp.states[id].Preload, ",") != "kingres_shard,kingres_ledger,kingres_columnar,pg_stat_statements,kingres_ldap_password,fxlib,fxlib2" {
			t.Errorf("server %s runs %v", id, c.cp.states[id].Preload)
		}
	}
	if c.cp.applied[ApplyPreloadCheck] != 1 || c.cp.applied[ApplyPreloadWrite] != 1 {
		t.Errorf("the other server was reached %v", c.cp.applied)
	}
}

func TestPreloadRemovalRestartsPrimariesFirst(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	c.store.libs = []string{"fxlib", "fxlib2"}
	c.cp.states["a"].Preload = []string{"kingres_shard", "kingres_ledger", "kingres_columnar", "pg_stat_statements", "kingres_ldap_password", "fxlib", "fxlib2"}
	in, err := c.preloadIn(t, []string{"fxlib"}, true)
	if err != nil {
		t.Fatal(err)
	}
	p := in.(preloadParams)
	if p.Direction != "remove" || len(p.Order) != 4 {
		t.Fatalf("params %+v", p)
	}
	roles := []string{p.Order[0].Role, p.Order[1].Role, p.Order[2].Role, p.Order[3].Role}
	if strings.Join(roles, ",") != "primary,primary,standby,standby" || p.Order[1].Instance != 1 {
		t.Fatalf("order %+v: primaries first, the map group primary last of them", p.Order)
	}
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
}

func TestPreloadRemovalIsBlockedByAnInstalledExtension(t *testing.T) {
	c := preloadCluster(t, "a")
	c.store.libs = []string{"fxlib", "fxlib2"}
	c.cp.states["a"].Installed["fx_preload"] = extInstalled{Version: "1.0", Schema: "public"}
	_, err := c.preloadIn(t, []string{"fxlib2"}, false)
	p := wantCode(t, err, problem.ExtensionHasDependents)
	bl, ok := p.Reasons.([]api.TableBlocker)
	if !ok || len(bl) != 1 || !strings.Contains(bl[0].Object, "fx_preload") || !strings.Contains(bl[0].Object, "shop") || bl[0].Code != blkDependents || strings.Contains(p.Detail, "SQLSTATE") {
		t.Fatalf("problem %+v", p)
	}
	// The same removal is allowed when the extension is gone; fx_second needs no library to be created.
	delete(c.cp.states["a"].Installed, "fx_preload")
	if _, err := c.preloadIn(t, []string{"fxlib2"}, false); err != nil {
		t.Fatal(err)
	}
}

func TestPreloadCheckFailsBeforeAnythingIsWritten(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	c.backends["b"].libs["fxlib2"] = false // the file is missing on b
	in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Failed || got.Error == nil || got.Error.Code != string(problem.ServerRequirementMissing) || !strings.Contains(got.Error.Message, "fxlib2") || !strings.Contains(got.Error.Message, "server b") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	for _, l := range c.log {
		if strings.HasPrefix(l, "write") || strings.HasPrefix(l, "record") || strings.HasPrefix(l, "restart") {
			t.Fatalf("something was written before the check passed: %v", c.log)
		}
	}
	// The scratch instance that does not start is the other refusal, with the log in the message.
	c = preloadCluster(t, "a", "b")
	c.backends["a"].scratchBad = "fxlib2"
	in, _ = c.preloadIn(t, []string{"fxlib", "fxlib2"}, false)
	got = c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Failed || !strings.Contains(got.Error.Message, "scratch") || !strings.Contains(got.Error.Message, "could not access file") || len(c.log) != 0 {
		t.Fatalf("%s %+v log %v", got.State, got.Error, c.log)
	}
}

func TestPreloadCheckTaskChecksEveryServerAndFailsAtTheEnd(t *testing.T) {
	c := preloadCluster(t, "a", "b", "c")
	c.backends["a"].scratchBad = "fxlib2"
	c.backends["c"].libs["fxlib2"] = false
	in, err := c.leader().PreparePreloadCheck(context.Background(), "admin", api.PreloadCheckRequest{Libraries: []string{"fxlib", "fxlib2"}})
	if err != nil {
		t.Fatal(err)
	}
	got := c.run(t, KindPreloadCheck, "cluster", "preload", in)
	if got.State != task.Failed || got.Error == nil || !strings.Contains(got.Error.Message, "server a") || !strings.Contains(got.Error.Message, "server c") || strings.Contains(got.Error.Message, "server b") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if len(got.Steps) != 3 {
		t.Fatalf("one step per server: %v", stepNames(got))
	}
	for _, s := range got.Steps {
		if s.State != task.StepDone && s.State != task.StepFailed {
			t.Errorf("step %s is %s: every server is checked", s.Name, s.State)
		}
	}
	if len(c.log) != 0 {
		t.Fatalf("a check writes nothing: %v", c.log)
	}
	// All good: done.
	c = preloadCluster(t, "a", "b")
	in, _ = c.leader().PreparePreloadCheck(context.Background(), "admin", api.PreloadCheckRequest{Libraries: []string{"fxlib"}})
	if got := c.run(t, KindPreloadCheck, "cluster", "preload", in); got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	// An invalid list is refused before a task exists.
	_, err = c.leader().PreparePreloadCheck(context.Background(), "admin", api.PreloadCheckRequest{Libraries: []string{"kingres_shard"}})
	wantCode(t, err, problem.ValidationFailed)
}

func TestPreloadRollbackWhenAnInstanceDoesNotComeBack(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	// The standby 11 of b does not come back with the new list (with the previous list it does).
	c.backends["b"].failWith[11] = "fxlib2"
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Failed || got.Error == nil || got.Error.Code != string(problem.PreloadRolledBack) {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if !strings.Contains(got.Error.Message, "instance 11") || !strings.Contains(got.Error.Message, "server b") || strings.Contains(got.Error.Message, "start them by hand") {
		t.Errorf("message %q", got.Error.Message)
	}
	// The previous list is back on every server and in the record, and the instance was restarted again with it.
	if strings.Join(c.store.libs, ",") != "fxlib" {
		t.Errorf("the record is %v", c.store.libs)
	}
	for _, id := range []string{"a", "b"} {
		if strings.Join(c.backends[id].extra, ",") != "fxlib" {
			t.Errorf("server %s has the list %v", id, c.backends[id].extra)
		}
	}
	n := 0
	for _, l := range c.log {
		if l == "restart b 11" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("instance 11 was restarted %d times, want 2: %v", n, c.log)
	}
	// The instance that had been restarted with the new list before it (10 of server a) is restarted again with the old one, before the failed one: the
	// order of a removal, the map group last.
	var tail []string
	for _, l := range c.log {
		if strings.HasPrefix(l, "restart") {
			tail = append(tail, l)
		}
	}
	if got := strings.Join(tail, "|"); got != "restart a 10|restart b 11|restart a 10|restart b 11" {
		t.Errorf("restarts %s", got)
	}
	if !strings.Contains(got.Error.Message, "2 instances") {
		t.Errorf("message %q", got.Error.Message)
	}
	// No further instance was restarted after the failure.
	last := c.log[len(c.log)-1]
	if last != "restart b 11" {
		t.Errorf("the last action is %q", last)
	}
	// When the instance does not come back with the previous list either, the message says so.
	c = preloadCluster(t, "a", "b")
	in, _ = c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	c.backends["b"].failWith[11] = "*"
	got = c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.Error == nil || got.Error.Code != string(problem.PreloadRolledBack) || !strings.Contains(got.Error.Message, "start them by hand") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
}

func TestPreloadWithoutRestartLeavesTheInstancesAlone(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, false)
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	for _, l := range c.log {
		if strings.HasPrefix(l, "restart") {
			t.Fatalf("an instance was restarted: %v", c.log)
		}
	}
	// The configured list is the new one on every server; the running one is not.
	if strings.Join(c.cp.states["b"].PreloadConfigured, ",") != "kingres_shard,kingres_ledger,kingres_columnar,pg_stat_statements,kingres_ldap_password,fxlib,fxlib2" || len(c.cp.states["b"].Preload) != 6 {
		t.Errorf("b %v / %v", c.cp.states["b"].PreloadConfigured, c.cp.states["b"].Preload)
	}
}

func TestPreloadReadBackFindsADifferingServer(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, false)
	// b writes the list but a stale managed file comes back: the read back sees another list.
	c.backends["b"].f = c.cp
	stale := &staleRefresh{fakePreloadBackend: c.backends["b"]}
	c.ops["b"].preloadBackendOverride = stale
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Failed || got.Error == nil || got.Error.Step != stepPreloadRead || !strings.Contains(got.Error.Message, "b has the list") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
}

// After a restart the running list must be the new one: a restart that did not load it is found by the read back.
func TestPreloadReadBackFindsAnInstanceThatDidNotLoadTheList(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	c.ops["b"].preloadBackendOverride = &idleRestart{fakePreloadBackend: c.backends["b"]}
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Failed || got.Error == nil || got.Error.Step != stepPreloadRead || !strings.Contains(got.Error.Message, "b runs the list") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
}

// idleRestart restarts without loading the new list.
type idleRestart struct{ *fakePreloadBackend }

func (i *idleRestart) Restart(context.Context, int) error { return nil }

type staleRefresh struct{ *fakePreloadBackend }

func (s *staleRefresh) Refresh(context.Context) error { return nil }

func TestPreloadStepsAreExcludedWhileAnotherRuns(t *testing.T) {
	c := preloadCluster(t, "a")
	in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, false)
	if _, err := c.engine.Submit(context.Background(), KindPreloadUpdate, task.Subject{Type: "cluster", ID: "preload"}, in, "admin"); err != nil {
		t.Fatal(err)
	}
	_, err := c.preloadIn(t, []string{"fxlib", "fxlib2"}, false)
	wantCode(t, err, problem.OperationInProgress)
	_, err = c.leader().PreparePreloadCheck(context.Background(), "admin", api.PreloadCheckRequest{Libraries: []string{"fxlib"}})
	wantCode(t, err, problem.OperationInProgress)
}

func TestGetPreloadLibraries(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	c.cp.states["b"].PreloadPending = true
	c.cp.states["b"].PreloadConfigured = []string{"kingres_shard", "kingres_ledger", "kingres_columnar", "pg_stat_statements", "kingres_ldap_password", "fxlib", "fxlib2"}
	out, err := c.leader().GetPreloadLibraries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(out.Fixed, ",") != "kingres_shard,kingres_ledger,kingres_columnar,pg_stat_statements,kingres_ldap_password" || strings.Join(out.Extra, ",") != "fxlib" || strings.Join(out.Effective, ",") != "kingres_shard,kingres_ledger,kingres_columnar,pg_stat_statements,kingres_ldap_password,fxlib" {
		t.Fatalf("lists %+v", out)
	}
	by := map[string]api.PreloadServerState{}
	for _, s := range out.Servers {
		by[s.ServerID] = s
	}
	if s := by["a"]; s.Differs || s.PendingRestart || len(s.Running) != 6 {
		t.Errorf("a %+v", s)
	}
	if s := by["b"]; !s.Differs || !s.PendingRestart {
		t.Errorf("b %+v", s)
	}
	c.cp.down["b"] = true
	out, _ = c.leader().GetPreloadLibraries(context.Background())
	if !out.Partial || len(out.Servers) != 1 {
		t.Errorf("with b down %+v", out)
	}
}

func TestPreloadApplyKindsOnTheLocalServer(t *testing.T) {
	c := preloadCluster(t, "a")
	o := c.ops["a"]
	ctx := context.Background()
	if err := o.ApplyLocal(ctx, ApplyPreloadWrite, []byte(`{"extra":["fxlib","fxlib2"]}`)); err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.backends["a"].extra, ",") != "fxlib,fxlib2" {
		t.Fatalf("written %v", c.backends["a"].extra)
	}
	if err := o.ApplyLocal(ctx, ApplyPreloadRollback, []byte(`{"extra":["fxlib"]}`)); err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.backends["a"].extra, ",") != "fxlib" {
		t.Fatalf("rolled back %v", c.backends["a"].extra)
	}
	for _, bad := range []string{`{"extra":["Bad;Name"]}`, `{"extra":["a"],"nope":1}`} {
		if err := o.ApplyLocal(ctx, ApplyPreloadWrite, []byte(bad)); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
	if err := o.ApplyLocal(ctx, ApplyPreloadCheck, []byte(`{"effective":["Bad;Name"]}`)); err == nil {
		t.Error("an invalid library name was accepted by the check")
	}
	if err := o.ApplyLocal(ctx, ApplyPreloadRestart, []byte(`{"instance":10}`)); err != nil {
		t.Fatal(err)
	}
	if len(c.backends["a"].restarts) != 1 || c.backends["a"].restarts[0] != 10 {
		t.Fatalf("restarts %v", c.backends["a"].restarts)
	}
	// The check reports its refusals with the code that crosses the internal API.
	err := o.ApplyLocal(ctx, ApplyPreloadCheck, []byte(`{"effective":["kingres_shard","nothing_here"]}`))
	var ce *internalapi.CallError
	if !asCallError(err, &ce) || ce.Code != string(problem.ServerRequirementMissing) || ce.SQLState != "KE004" || strings.Contains(ce.Message, "SQLSTATE") {
		t.Fatalf("check: %v", err)
	}
}

// The plan of a preload change needs no database: the direction, what is added and removed, the blockers and the restart plan.
func TestPlanPreloadLibraries(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	ctx := context.Background()
	// Adding.
	p, err := c.leader().PlanPreload(ctx, api.PreloadCheckRequest{Libraries: []string{"fxlib", "fxlib2"}})
	if err != nil {
		t.Fatal(err)
	}
	if p.Direction != "add" || strings.Join(p.Added, ",") != "fxlib2" || len(p.Removed) != 0 || !p.Allowed || len(p.Blockers) != 0 || p.RestartPlan == nil ||
		p.RestartPlan.Direction != "add" || len(p.RestartPlan.Steps) != 4 || p.RestartPlan.Steps[0].Role != "standby" ||
		strings.Join(p.Effective, ",") != "kingres_shard,kingres_ledger,kingres_columnar,pg_stat_statements,kingres_ldap_password,fxlib,fxlib2" {
		t.Fatalf("add %+v", p)
	}
	// Removing: primaries first.
	c.store.libs = []string{"fxlib", "fxlib2"}
	p, err = c.leader().PlanPreload(ctx, api.PreloadCheckRequest{Libraries: []string{"fxlib"}})
	if err != nil || p.Direction != "remove" || strings.Join(p.Removed, ",") != "fxlib2" || !p.Allowed || p.RestartPlan.Steps[0].Role != "primary" {
		t.Fatalf("remove %+v %v", p, err)
	}
	// Removing a library that an installed extension needs is a blocker with the extension and the database.
	c.cp.states["a"].Installed["fx_second"] = extInstalled{Version: "1.0", Schema: "public"}
	p, _ = c.leader().PlanPreload(ctx, api.PreloadCheckRequest{Libraries: []string{"fxlib"}})
	if !p.Allowed {
		t.Fatalf("an extension that needs no library loaded does not block: %+v", p.Blockers)
	}
	c.store.libs = []string{"fxlib"}
	c.cp.states["a"].Installed["fx_preload"] = extInstalled{Version: "1.0", Schema: "public"}
	p, _ = c.leader().PlanPreload(ctx, api.PreloadCheckRequest{Libraries: nil})
	if p.Allowed || len(p.Blockers) != 1 || p.Blockers[0].Code != blkDependents || !strings.Contains(p.Blockers[0].Objects[0], "fx_preload") || p.Direction != "remove" {
		t.Fatalf("blocked removal %+v", p)
	}
	// Adding and removing at once.
	delete(c.cp.states["a"].Installed, "fx_preload")
	p, _ = c.leader().PlanPreload(ctx, api.PreloadCheckRequest{Libraries: []string{"fxlib2"}})
	if p.Allowed || len(p.Blockers) != 1 || p.Blockers[0].Code != "mixedDirection" || p.RestartPlan != nil || p.Direction != "none" {
		t.Fatalf("mixed %+v", p)
	}
	// No change: nothing to restart.
	p, _ = c.leader().PlanPreload(ctx, api.PreloadCheckRequest{Libraries: []string{"fxlib"}})
	if !p.Allowed || p.Direction != "none" || p.RestartPlan != nil || p.Added == nil || p.Removed == nil {
		t.Fatalf("no change %+v", p)
	}
	// An invalid list is a validation error, as for the change itself; a plan writes nothing and starts no task.
	_, err = c.leader().PlanPreload(ctx, api.PreloadCheckRequest{Libraries: []string{"kingres_shard"}})
	wantCode(t, err, problem.ValidationFailed)
	if len(c.log) != 0 {
		t.Fatalf("a plan wrote something: %v", c.log)
	}
}

// Problem.reasons has the shape of Problem.blockers: one entry for each object.
func TestReasonsOfBlockers(t *testing.T) {
	r := reasonsOf("fx_free", []api.SwitchBlocker{
		{Code: blkFeatureInUse, Reason: "uses sharding", Objects: []string{"public.a", "public.b"}},
		{Code: blkRefused, Reason: "refused", Objects: []string{}},
	})
	if len(r) != 3 || r[0] != (api.TableBlocker{Code: blkFeatureInUse, Object: "public.a", Message: "uses sharding"}) || r[1].Object != "public.b" || r[2] != (api.TableBlocker{Code: blkRefused, Object: "fx_free", Message: "refused"}) {
		t.Fatalf("%+v", r)
	}
	if got := reasonsOf("x", nil); got == nil || len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

// A rollback after a failure of a primary: the instances that run the new list are restarted again in the order of the opposite direction (adding is undone
// like a removal), so the primary first, and the instances that do not come back with the old list are all named.
func TestPreloadRollbackOrderAndEveryInstanceThatDoesNotComeBack(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	c.backends["b"].failWith[2] = "fxlib2" // the primary of group 1 on b
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Failed || got.Error == nil || got.Error.Code != string(problem.PreloadRolledBack) || !strings.Contains(got.Error.Message, "3 instances") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	var restarts []string
	for _, l := range c.log {
		if strings.HasPrefix(l, "restart") {
			restarts = append(restarts, l)
		}
	}
	// The standbys a 10 and b 11 and the primary b 2 ran the new list; the primary comes back first, then the standbys (the map group last).
	if want := "restart a 10|restart b 11|restart b 2|restart b 2|restart a 10|restart b 11"; strings.Join(restarts, "|") != want {
		t.Fatalf("restarts %s, want %s", strings.Join(restarts, "|"), want)
	}
	// Two instances that do not come back with the old list are both named.
	c = preloadCluster(t, "a", "b")
	in, _ = c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	c.backends["b"].failWith[2] = "fxlib2"
	c.backends["a"].failOld[10] = true
	c.backends["b"].failOld[11] = true
	got = c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	m := got.Error.Message
	if !strings.Contains(m, "instance 10 on server a") || !strings.Contains(m, "instance 11 on server b") || !strings.Contains(m, "start them by hand") {
		t.Fatalf("message %q", m)
	}
}

// A member of a larger cluster that was started without the internal API (no Fanout) must not start a change whose restarts name other servers, and a
// step that must run on another server answers with an error instead of calling a nil Fanout.
func TestPreloadWithoutTheInternalAPIRefusesOtherServers(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	c.leader().Fanout = nil
	_, err := c.preloadIn(t, nil, true)
	p := wantCode(t, err, problem.ServerRequirementMissing)
	if !strings.Contains(p.Detail, "internal-listen") {
		t.Errorf("the problem does not name the setting: %q", p.Detail)
	}
	if len(c.store.libs) != 1 {
		t.Errorf("the record was changed: %v", c.store.libs)
	}
	// Without a restart nothing names another server: the change is accepted.
	if _, err := c.preloadIn(t, nil, false); err != nil {
		t.Errorf("a change without restarts on a server without the internal API: %v", err)
	}
}

func TestOnEveryServerWithoutFanoutReturnsAnError(t *testing.T) {
	o := &Ops{ServerHost: "a"}
	called := false
	err := o.onEveryServer(context.Background(), &task.Env{}, []string{"a", "b"}, "do it",
		func() error { return nil },
		func(string) error { called = true; return nil })
	var ee *extError
	if !errors.As(err, &ee) || ee.code != problem.ServerRequirementMissing || !strings.Contains(ee.msg, "internal-listen") || !strings.Contains(ee.msg, "b") {
		t.Fatalf("error = %v", err)
	}
	if called {
		t.Error("the remote call was made")
	}
}

// A task that wrote the record and did not finish the restarts leaves servers that run another list than the record holds. A repeated request of the same
// list (and the undo) must restart what runs the other list, not find "nothing to change" and fail at the read back for ever.
func TestPreloadRequestWhoseRecordIsAlreadyThereRestartsWhatRunsAnotherList(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	fixed := c.leader().fixedPreload()
	c.cp.mu.Lock()
	for _, s := range []string{"a", "b"} {
		c.cp.states[s].Preload = append([]string(nil), fixed...) // runs the fixed head only; the record holds fxlib
	}
	c.cp.mu.Unlock()
	in, err := c.preloadIn(t, []string{"fxlib"}, true)
	if err != nil {
		t.Fatal(err)
	}
	p := in.(preloadParams)
	if p.Direction != "add" || len(p.Order) == 0 {
		t.Fatalf("direction %q, %d restart steps: a record that is already there must still restart what runs another list", p.Direction, len(p.Order))
	}
	// When every server runs the list there is nothing to restart.
	c.cp.mu.Lock()
	for _, s := range []string{"a", "b"} {
		c.cp.states[s].Preload = append(append([]string(nil), fixed...), "fxlib")
	}
	c.cp.mu.Unlock()
	in, err = c.preloadIn(t, []string{"fxlib"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if p = in.(preloadParams); len(p.Order) != 0 {
		t.Fatalf("%d restart steps although every server runs the list", len(p.Order))
	}
}

func (c *extCluster) runs(server string, libs ...string) {
	c.cp.mu.Lock()
	defer c.cp.mu.Unlock()
	c.cp.states[server].Preload = append(append([]string(nil), c.leader().fixedPreload()...), libs...)
}

// Only the servers that run another list are restarted, and a server that cannot be read is a refusal.
func TestPreloadRepeatedRequestRestartsOnlyWhatDiffersAndRefusesWhatItCannotRead(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	c.runs("a", "fxlib")
	c.runs("b")
	in, err := c.preloadIn(t, []string{"fxlib"}, true)
	if err != nil {
		t.Fatal(err)
	}
	p := in.(preloadParams)
	if len(p.Order) == 0 {
		t.Fatal("nothing to restart although b runs another list")
	}
	for _, st := range p.Order {
		if st.Server != "b" {
			t.Fatalf("server %s is restarted although it runs the list: %+v", st.Server, p.Order)
		}
	}
	c.cp.mu.Lock()
	c.cp.down["b"] = true
	c.cp.mu.Unlock()
	if _, err = c.preloadIn(t, []string{"fxlib"}, true); err == nil || !strings.Contains(err.Error(), "cannot be read") {
		var pr *problem.Problem
		if !errors.As(err, &pr) || len(pr.Errors) == 0 || !strings.Contains(pr.Errors[0].Message, "cannot be read") {
			t.Fatalf("an unreadable server must be a refusal: %v", err)
		}
	}
}

// The removal check for dependent extensions also runs when the record already holds the list and the direction comes from what the servers run.
func TestPreloadRepeatedRemovalIsBlockedByAnInstalledExtension(t *testing.T) {
	c := preloadCluster(t, "a")
	c.store.libs = nil
	c.runs("a", "fxlib")
	c.cp.states["a"].Installed["fx_preload"] = extInstalled{Version: "1.0", Schema: "public"}
	_, err := c.preloadIn(t, nil, true)
	wantCode(t, err, problem.ExtensionHasDependents)
}

// The service of the server that holds an instance was told to stop: the instance is not started, the change is not rolled back (a rollback restarts
// instances, and would start this one behind the stop), and the task stands down as for a lost lease, to be run again.
func TestPreloadRestartRefusedBecauseTheServiceIsStoppingDoesNotRollBack(t *testing.T) {
	// The instance is on the other server (the answer crosses the internal API as a code) or on the server that runs the task (the sentinel).
	for name, at := range map[string]struct {
		server string
		id     int
	}{"another server": {"b", 11}, "this server": {"a", 10}} {
		c := preloadCluster(t, "a", "b")
		in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
		c.backends[at.server].restartErr = map[int]error{at.id: fmt.Errorf("the instance did not come back: %w", instance.ErrServiceStopping)}
		got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
		if got.State == task.Failed || got.State == task.Done || got.Error != nil {
			t.Fatalf("%s: the task is %s %+v: it must stand down, not fail and not finish", name, got.State, got.Error)
		}
		if strings.Join(c.store.libs, ",") != "fxlib,fxlib2" {
			t.Errorf("%s: the record was rolled back: %v", name, c.store.libs)
		}
		for _, l := range c.log {
			if strings.HasPrefix(l, "rollback") || strings.Contains(l, "previous") {
				t.Errorf("%s: a rollback ran: %v", name, c.log)
			}
		}
		after := false
		for _, l := range c.log {
			if l == fmt.Sprintf("restart %s %d", at.server, at.id) {
				after = true
			} else if after && strings.HasPrefix(l, "restart") {
				t.Errorf("%s: an instance was restarted after the refusal: %v", name, c.log)
			}
		}
	}
}

// The rollback of a failed restart meets the stop of the service: the instance that must come back with the old list is not started, and the run stands down
// (no failure that says "start them by hand", which would be wrong: the next start of the service starts it).
func TestPreloadRollbackMeetingTheStopOfTheServiceStandsDown(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	c.backends["b"].restartErrs = map[int][]error{11: {errors.New("the instance did not come back"), fmt.Errorf("x: %w", instance.ErrServiceStopping)}}
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State == task.Failed || got.State == task.Done || got.Error != nil {
		t.Fatalf("the task is %s %+v: it must stand down", got.State, got.Error)
	}
}
