// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The tests of the review of the control-plane part of phase 15: each one fails when its fix is taken out.

// C1: writing the same list twice does not lose the previous list, and the rollback writes the list that the task recorded.
func TestC1RollbackAfterARepeatedWriteGivesTheRecordedList(t *testing.T) {
	c := preloadCluster(t, "a")
	o, ctx := c.ops["a"], context.Background()
	for i := 0; i < 2; i++ { // the step ran twice (a leader took the task over)
		if err := o.ApplyLocal(ctx, ApplyPreloadWrite, []byte(`{"extra":["fxlib","fxlib2"]}`)); err != nil {
			t.Fatal(err)
		}
	}
	if err := o.ApplyLocal(ctx, ApplyPreloadRollback, []byte(`{"extra":["fxlib"]}`)); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.backends["a"].extra, ","); got != "fxlib" {
		t.Fatalf("after the rollback the list is %q, want the recorded previous list", got)
	}
	// The whole task: a restart that fails after the write step was repeated by the engine ends with the previous list on every server.
	c = preloadCluster(t, "a", "b")
	in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	c.backends["b"].failWith[11] = "fxlib2"
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.Error == nil || got.Error.Code != string(problem.PreloadRolledBack) {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	for _, id := range []string{"a", "b"} {
		if strings.Join(c.backends[id].extra, ",") != "fxlib" {
			t.Errorf("server %s has %v", id, c.backends[id].extra)
		}
	}
}

// C2: the instance that is not what the task was made for is not restarted: the task rolls back.
func TestC2ARoleChangeStopsTheRestartsAndRollsBack(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	// Instance 11 of server b was a standby when the task was made; a failover made it a primary.
	var now []extregistry.Instance
	ins, _ := c.ops["a"].topology().Instances(context.Background())
	for _, x := range ins {
		if x.ID == 11 {
			x.Role = "primary"
		}
		now = append(now, x)
	}
	for _, o := range c.ops {
		o.preloadTopologyOverride = fakeTopology{ins: now}
	}
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Failed || got.Error == nil || got.Error.Code != string(problem.PreloadRolledBack) || !strings.Contains(got.Error.Message, "instance 11") || !strings.Contains(got.Error.Message, "primary now") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	for _, id := range []string{"a", "b"} {
		if strings.Join(c.backends[id].extra, ",") != "fxlib" {
			t.Errorf("server %s has %v", id, c.backends[id].extra)
		}
	}
	// An instance that left the catalog is not restarted either.
	c = preloadCluster(t, "a", "b")
	in, _ = c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	var gone []extregistry.Instance
	for _, x := range ins {
		if x.ID != 10 {
			gone = append(gone, x)
		}
	}
	for _, o := range c.ops {
		o.preloadTopologyOverride = fakeTopology{ins: gone}
	}
	got = c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.Error == nil || got.Error.Code != string(problem.PreloadRolledBack) || !strings.Contains(got.Error.Message, "not in the catalog") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	for _, l := range c.log {
		if l == "restart a 10" && strings.Count(strings.Join(c.log, "|"), "restart a 10") > 1 {
			t.Errorf("the missing instance was restarted: %v", c.log)
		}
	}
}

// C3: an update keeps the objects that depend on the extension; it is the removal that is refused while there are dependents.
func TestC3UpdateIsAllowedWithDependentsAndRefusedWhenNotInstalled(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	ctx := context.Background()
	_, err := c.leader().PrepareUpdateExtension(ctx, "admin", "shop", "fx_pure", api.UpdateExtensionRequest{Version: "9.9"})
	wantCode(t, err, problem.NotFound)
	c.install("fx_pure", "1.0")
	c.cp.deps["fx_pure"] = []api.ExtensionDependent{{Kind: "column", Name: "table public.t column c"}}
	in, err := c.leader().PrepareUpdateExtension(ctx, "admin", "shop", "fx_pure", api.UpdateExtensionRequest{Version: "9.9"})
	if err != nil {
		t.Fatalf("an update with dependents: %v", err)
	}
	if got := c.run(t, KindExtensionUpdate, "extension", "shop/fx_pure", in); got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	// The removal of the same extension is refused.
	_, err = c.leader().PrepareRemoveExtension(ctx, "admin", "shop", "fx_pure")
	wantCode(t, err, problem.ExtensionHasDependents)
}

// C4: what depends on an extension, and what a feature is used for, is read on every server, and a server that cannot be read stops the answer.
func TestC4TheGuardsLookAtEveryServer(t *testing.T) {
	ctx := context.Background()
	// A dependent that exists only on server b.
	c := newExtCluster(t, "a", "b")
	c.install("fx_pure", "1.0")
	c.cp.depsOn["b|fx_pure"] = []api.ExtensionDependent{{Kind: "view", Name: "view v"}}
	rp, err := c.leader().PlanRemoveExtension(ctx, "shop", "fx_pure")
	if err != nil || rp.CanRemove || rp.Count != 1 {
		t.Fatalf("%+v %v", rp, err)
	}
	_, err = c.leader().PrepareRemoveExtension(ctx, "admin", "shop", "fx_pure")
	wantCode(t, err, problem.ExtensionHasDependents)
	// A server whose dependents cannot be read: the removal is refused, not allowed.
	c = newExtCluster(t, "a", "b")
	c.install("fx_pure", "1.0")
	c.cp.depsErr["b"] = true
	_, err = c.leader().PrepareRemoveExtension(ctx, "admin", "shop", "fx_pure")
	if err == nil {
		t.Fatal("the removal was allowed while a server could not be read")
	}
	if _, err = c.leader().PlanRemoveExtension(ctx, "shop", "fx_pure"); err == nil {
		t.Fatal("the plan of a removal was made while a server could not be read")
	}
	// The same at the first step of a task that was made before.
	c.cp.depsErr["b"] = false
	in, _ := c.leader().PrepareRemoveExtension(ctx, "admin", "shop", "fx_pure")
	c.cp.depsErr["b"] = true
	got := c.run(t, KindExtensionRemove, "extension", "shop/fx_pure", in)
	if got.State != task.Failed || len(c.cp.calls) != 0 {
		t.Fatalf("%s %+v calls %v", got.State, got.Error, c.cp.calls)
	}
	// A feature in use on server b only blocks the switch.
	c = newExtCluster(t, "a", "b")
	c.cp.featuresOn["b"] = map[string]featureUse{"sharding": {Known: true, Count: 2, Objects: []string{"public.orders"}}}
	if p := plan(t, c, "fx_free", "on"); p.Allowed || blockerCodes(p.Blockers) != blkFeatureInUse {
		t.Fatalf("plan %+v", p)
	}
	// The library of an extension that is installed on server b only is not removed.
	c = preloadCluster(t, "a", "b")
	c.store.libs = []string{"fxlib", "fxlib2"}
	c.cp.states["b"].Installed["fx_preload"] = extInstalled{Version: "1.0", Schema: "public"}
	_, err = c.preloadIn(t, []string{"fxlib2"}, false)
	wantCode(t, err, problem.ExtensionHasDependents)
	// A server that cannot be read: nothing is removed.
	delete(c.cp.states["b"].Installed, "fx_preload")
	c.cp.down["b"] = true
	_, err = c.preloadIn(t, []string{"fxlib2"}, false)
	if err == nil {
		t.Fatal("a library was removed while a server could not be read")
	}
}

// C5: a write that fails on one server puts the previous list back on the others.
func TestC5AFailedWriteIsRolledBack(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	c.backends["b"].failSet = extErr(problem.ServerRequirementMissing, "disk full")
	in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Failed || got.Error == nil || got.Error.Code != string(problem.PreloadRolledBack) || !strings.Contains(got.Error.Message, "server b") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	for _, id := range []string{"a", "b"} {
		if strings.Join(c.backends[id].extra, ",") != "fxlib" {
			t.Errorf("server %s has %v", id, c.backends[id].extra)
		}
	}
	if strings.Join(c.store.libs, ",") != "fxlib" {
		t.Errorf("the record is %v", c.store.libs)
	}
	for _, l := range c.log {
		if strings.HasPrefix(l, "restart") {
			t.Fatalf("an instance was restarted after a failed write: %v", c.log)
		}
	}
}

// C6: what could not be checked is not allowed, and a feature that could not be read is "unknown", not free.
func TestC6WhatCannotBeCheckedIsNotAllowed(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.install("fx_pure", "1.0")
	c.cp.featErrOn["b"] = true
	c.cp.depsErr["b"] = true
	p := plan(t, c, "fx_free", "on")
	if p.Allowed || !strings.Contains(blockerCodes(p.Blockers), blkNotChecked) {
		t.Fatalf("a feature that cannot be read: %+v", p)
	}
	if q := plan(t, c, "fx_pure", "off"); q.Allowed || !strings.Contains(blockerCodes(q.Blockers), blkNotChecked) {
		t.Fatalf("a dependent that cannot be read: %+v", q)
	}
	cat, err := c.leader().GetDatabaseExtensionCatalogue(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range cat.Items {
		if (e.Name == "fx_free" || e.Name == "fx_pure") && (e.Switch.CanTurnOn || e.Switch.CanTurnOff) {
			t.Errorf("%s can be switched while it could not be checked: %+v", e.Name, e.Switch)
		}
	}
	// The feature set says "unknown" for the features of the catalogues that could not be read.
	fs, err := c.leader().GetDatabaseFeatureSet(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fs.Features {
		if f.Feature != "columnar" && (f.State != "unknown" || f.Known || f.InUseCount != nil) {
			t.Errorf("%s is %+v", f.Feature, f)
		}
	}
	// A server that is not reachable is the same.
	c = newExtCluster(t, "a", "b")
	c.cp.down["b"] = true
	if p := plan(t, c, "fx_free", "on"); p.Allowed {
		t.Fatalf("with a server down: %+v", p)
	}
}

// C8: a library whose file does not have the digest of the registry is refused on that server.
func TestC8ALibraryWithAnotherDigestIsRefused(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	c.backends["b"].libSHA = dBad
	in, err := c.preloadIn(t, []string{"fxlib", "fxsig"}, false)
	if err != nil {
		t.Fatal(err)
	}
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Failed || got.Error == nil || got.Error.Code != string(problem.ExtensionVersionMismatch) || !strings.Contains(got.Error.Message, "server b") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	for _, l := range c.log {
		if strings.HasPrefix(l, "write") {
			t.Fatalf("a list was written after a failed check: %v", c.log)
		}
	}
	// Both files must have the digest: the library that PostgreSQL loads and the verified copy in the extensions directory that it links to. Either one with another digest
	// is refused (the library of the directory with the right digest is not enough when the copy differs, and the other way round).
	for _, ext := range []string{dGood, dBad} {
		for _, lib := range []string{dGood, dBad} {
			c = preloadCluster(t, "a", "b")
			c.backends["b"].libSHA = lib
			c.backends["b"].extFiles["fx_signed/fxsig.so"] = ext
			in, _ = c.preloadIn(t, []string{"fxlib", "fxsig"}, false)
			got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
			if want := ext == dGood && lib == dGood; (got.State == task.Done) != want {
				t.Fatalf("the library %s, the copy %s: %s %+v", lib, ext, got.State, got.Error)
			}
		}
	}
	c = preloadCluster(t, "a", "b")
	in, _ = c.preloadIn(t, []string{"fxlib", "fxsig"}, false)
	if got := c.run(t, KindPreloadUpdate, "cluster", "preload", in); got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
}

// C9: the alerts compare every server with the record, also when the servers agree, and report a list that is empty or a file that is not valid.
func TestC9PreloadAlertsCompareWithTheRecord(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.store.libs = []string{"fxlib", "fxlib2"} // the record has a library that no server has: every server agrees, every server differs from the record
	al := newMemAlerts()
	if err := c.leader().CheckExtensionAlerts(context.Background(), al); err != nil {
		t.Fatal(err)
	}
	if al.keys() != "preloadDiffers server:a\npreloadDiffers server:b" {
		t.Fatalf("alerts %q", al.keys())
	}
	// A server with an empty list.
	c = newExtCluster(t, "a", "b")
	c.cp.states["a"].PreloadConfigured = nil
	al = newMemAlerts()
	_ = c.leader().CheckExtensionAlerts(context.Background(), al)
	if al.keys() != "preloadDiffers server:a" {
		t.Fatalf("alerts %q", al.keys())
	}
	// A file of this server that is not valid.
	c = newExtCluster(t, "a", "b")
	c.backends["a"].extraErr = errors.New("the file has a line that is not a library")
	al = newMemAlerts()
	_ = c.leader().CheckExtensionAlerts(context.Background(), al)
	if al.keys() != "preloadDiffers server:a" || !strings.Contains(al.open[partsched.OpenAlert{Kind: AlertPreloadDiffers, Subject: "server:a"}], "not valid") {
		t.Fatalf("alerts %q", al.keys())
	}
}

// C9: libraryPresent is not "false" when the files could not be read, and a restart plan comes only with the blocker that it answers.
func TestC9LibraryPresentAndRestartPlan(t *testing.T) {
	c := newExtCluster(t, "a")
	c.cp.states["a"].DigestsErr = "the files could not be read"
	c.cp.states["a"].Digests = map[string]string{}
	out := c.leader().GetExtensionPackages(context.Background())
	for _, s := range out.Items {
		for _, e := range s.Extensions {
			if e.Name == "fx_files" && e.LibraryPresent != nil {
				t.Errorf("libraryPresent is %v while the files could not be read", *e.LibraryPresent)
			}
		}
	}
	// The library is loaded: no blocker, so no restart plan either.
	c = newExtCluster(t, "a", "b")
	if p := plan(t, c, "fx_preload", "on"); p.RestartPlan != nil {
		t.Fatalf("a restart plan without a blocker: %+v", p.RestartPlan)
	}
}

// C9: a name that belongs to a refused extension is refused, also with the escape hatch.
func TestAlsoRefusesIsNeverLetThroughByTheEscapeHatch(t *testing.T) {
	for _, hatch := range []bool{false, true} {
		c := newExtCluster(t, "a")
		c.leader().ExtAllowUnlisted = hatch
		c.cp.states["a"].Available["fx_refused_bgw"] = "1.0"
		p := plan(t, c, "fx_refused_bgw", "on")
		if p.Allowed || !strings.Contains(blockerCodes(p.Blockers), blkRefused) {
			t.Fatalf("hatch %v: %+v", hatch, p)
		}
		_, err := c.install1(t, "fx_refused_bgw", "1.0")
		wantCode(t, err, problem.ExtensionRefused)
	}
}

// P2: a step that is run again after the instance was restarted does not restart it again, and a rollback that was interrupted goes on where it stopped.
func TestP2RestartStepsResumeFromTheRecord(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	tk, err := c.engine.Submit(context.Background(), KindPreloadUpdate, task.Subject{Type: "cluster", ID: "preload"}, in, "admin")
	if err != nil {
		t.Fatal(err)
	}
	c.store.prog = preloadProgress{Task: tk.ID, Restarted: []int{10, 11}}
	got := runTask(t, c.engine, tk.ID)
	if got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	var restarts []string
	for _, l := range c.log {
		if strings.HasPrefix(l, "restart") {
			restarts = append(restarts, l)
		}
	}
	if len(restarts) != 2 || strings.Contains(strings.Join(restarts, "|"), " 10") || strings.Contains(strings.Join(restarts, "|"), " 11") {
		t.Errorf("the recorded instances were restarted again: %v", restarts)
	}
	// The rollback that was begun: the instances that were restarted again with the old list are not restarted a third time.
	c = preloadCluster(t, "a", "b")
	in, _ = c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	tk, _ = c.engine.Submit(context.Background(), KindPreloadUpdate, task.Subject{Type: "cluster", ID: "preload"}, in, "admin")
	c.store.prog = preloadProgress{Task: tk.ID, Restarted: []int{10}, RollingBack: true, RolledBack: []int{10}}
	c.backends["b"].failWith[11] = "fxlib2"
	got = runTask(t, c.engine, tk.ID)
	if got.Error == nil || got.Error.Code != string(problem.PreloadRolledBack) {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	for _, l := range c.log {
		if l == "restart a 10" {
			t.Fatalf("an instance that was rolled back already was restarted: %v", c.log)
		}
	}
}

// P3: the digests of a server are read once in the time that they are kept, and at most two reads of the servers run at once.
func TestP3DigestsAreCachedAndReadsAreThrottled(t *testing.T) {
	var digestReads atomic.Int32
	o := &Ops{ServerHost: "a"}
	o.extQueryOverride = func(_ context.Context, _, _, sql string) (string, error) {
		if strings.Contains(sql, "sha256") {
			digestReads.Add(1)
			return `{"$extdir/x/x.so": "` + dGood + `"}`, nil
		}
		if strings.Contains(sql, "WHERE name IN (") {
			return `{}`, nil
		}
		return `{"major":18,"available":{},"installed":{},"preload":"","configured":null,"pending":false}`, nil
	}
	rd := pgExtReader{o: o}
	for i := 0; i < 3; i++ {
		st, err := rd.ServerState(context.Background(), "a", "postgres", []string{"$extdir/x/x.so"})
		if err != nil || st.Digests["$extdir/x/x.so"] != dGood {
			t.Fatalf("%+v %v", st, err)
		}
	}
	if n := digestReads.Load(); n != 1 {
		t.Fatalf("the files were read %d times", n)
	}
	rd.o.digestCache.Range(func(k, _ any) bool { rd.o.digestCache.Delete(k); return true })
	if _, err := rd.ServerState(context.Background(), "a", "postgres", []string{"$extdir/x/x.so"}); err != nil || digestReads.Load() != 2 {
		t.Fatalf("a cleared cache reads again: %d %v", digestReads.Load(), err)
	}
	// An error is not kept.
	o2 := &Ops{ServerHost: "a"}
	var fail atomic.Bool
	fail.Store(true)
	o2.extQueryOverride = func(_ context.Context, _, _, sql string) (string, error) {
		if strings.Contains(sql, "sha256") {
			if fail.Load() {
				return "", errors.New("down")
			}
			return `{"$extdir/x/x.so": null}`, nil
		}
		if strings.Contains(sql, "WHERE name IN (") {
			return `{}`, nil
		}
		return `{"major":18,"available":{},"installed":{},"preload":"","configured":null,"pending":false}`, nil
	}
	rd2 := pgExtReader{o: o2}
	if st, _ := rd2.ServerState(context.Background(), "a", "postgres", []string{"$extdir/x/x.so"}); st.DigestsErr == "" {
		t.Fatal("the error was lost")
	}
	fail.Store(false)
	if st, _ := rd2.ServerState(context.Background(), "a", "postgres", []string{"$extdir/x/x.so"}); st.DigestsErr != "" {
		t.Fatalf("an error was kept: %+v", st)
	}
	// Throttle: twenty reads at once, never more than two inside the readers.
	var cur, peak atomic.Int32
	c := newExtCluster(t, "a", "b")
	c.leader().extReaderOverride = slowReader{inner: c.cp, cur: &cur, peak: &peak}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.leader().gather(context.Background(), "shop", nil)
		}()
	}
	wg.Wait()
	if peak.Load() > 2 || peak.Load() == 0 {
		t.Fatalf("%d reads of the servers ran at once", peak.Load())
	}
	// A request that ends while it waits for its turn does not read.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	o3 := &Ops{ServerHost: "a"}
	o3.extSemOnce.Do(func() { o3.extSem = make(chan struct{}, 2) })
	o3.extSem <- struct{}{}
	o3.extSem <- struct{}{}
	if g := o3.gather(ctx, "shop", nil); len(g.missing) != 1 || g.missing[0].Reason != "timeout" {
		t.Fatalf("%+v", g)
	}
	_ = fmt.Sprint(time.Second)
}

type slowReader struct {
	inner     extReader
	cur, peak *atomic.Int32
}

func (s slowReader) ServerState(ctx context.Context, server, db string, paths []string) (extServerState, error) {
	n := s.cur.Add(1)
	for {
		p := s.peak.Load()
		if n <= p || s.peak.CompareAndSwap(p, n) {
			break
		}
	}
	time.Sleep(5 * time.Millisecond)
	defer s.cur.Add(-1)
	return s.inner.ServerState(ctx, server, db, paths)
}

func (s slowReader) FeatureUse(ctx context.Context, server, db string) (map[string]featureUse, error) {
	return s.inner.FeatureUse(ctx, server, db)
}

func (s slowReader) Dependents(ctx context.Context, server, db, ext string) (int, []api.ExtensionDependent, error) {
	return s.inner.Dependents(ctx, server, db, ext)
}

// C2: the list that a joining server is given is the cluster's record, in the order of the registry.
func TestC2PreloadRecordForAJoiningServer(t *testing.T) {
	c := newExtCluster(t, "a")
	c.store.libs = []string{"fxlib2", "fxlib"}
	got, err := c.leader().PreloadRecord(context.Background())
	if err != nil || strings.Join(got, ",") != "fxlib,fxlib2" {
		t.Fatalf("%v %v", got, err)
	}
}

// P1: a relation that has the name of one of the extension but that the extension did not make is never read: the feature is "not known", and the content
// query is not sent. The query that decides it asks for membership of the extension, the schema and the owner.
func TestP1ARelationOfAnotherOwnerIsNeverRead(t *testing.T) {
	var contentQueries []string
	o := &Ops{ServerHost: "a"}
	o.extQueryOverride = func(_ context.Context, _, _, sql string) (string, error) {
		if strings.Contains(sql, "s(extversion, reason)") { // the check of extguard comes first: the schema of the extension is trusted
			return "ok", nil
		}
		if strings.Contains(sql, "pg_depend d") && strings.Contains(sql, "to_regclass") { // the ownership query
			switch {
			case strings.Contains(sql, "to_regclass('kingres.timepart_policy')"):
				return "foreign", nil
			case strings.Contains(sql, "to_regclass('kingres.bucket_move')"):
				return "absent", nil
			}
			return "ok", nil
		}
		contentQueries = append(contentQueries, sql)
		return `{"n": 2, "objs": ["x", "y"]}`, nil
	}
	use, err := pgExtReader{o: o}.FeatureUse(context.Background(), "a", "shop")
	if err != nil {
		t.Fatal(err)
	}
	if u := use["timepart"]; u.Known || u.Count != 0 || len(u.Objects) != 0 {
		t.Errorf("a foreign relation was read: %+v", u)
	}
	if u := use["moves"]; !u.Known || u.Count != 0 {
		t.Errorf("an absent relation is not in use: %+v", u)
	}
	if u := use["ledger"]; !u.Known || u.Count != 2 {
		t.Errorf("a relation of the extension is read: %+v", u)
	}
	for _, q := range contentQueries {
		if strings.Contains(q, "kingres.timepart_policy") {
			t.Errorf("the content of a foreign relation was queried: %s", q)
		}
	}
	// What the ownership query asks.
	q := ownerSQL("kingres.timepart_policy", "kingres_timepart")
	for _, want := range []string{"deptype = 'e'", "e.extname = 'kingres_timepart'", "n.nspname = 'kingres'", "n.nspowner = e.extowner"} {
		if !strings.Contains(q, want) {
			t.Errorf("the ownership query lacks %q: %s", want, q)
		}
	}
	// A server that cannot answer the ownership query is an error, never "free".
	o.extQueryOverride = func(context.Context, string, string, string) (string, error) { return "", errors.New("down") }
	if _, err := (pgExtReader{o: o}).FeatureUse(context.Background(), "a", "shop"); err == nil {
		t.Error("an unreadable server gave an answer")
	}
}

// The schema kingres of a database is read only after extguard has found it the extension's own: when the check says that the extension or its schema is
// untrusted ("foreign") or that the extension is absent, nothing of the schema is queried, whatever the ownership of the relation says.
func TestFeatureUseAsksExtguardBeforeAnyRelationOfKingres(t *testing.T) {
	for _, tc := range []struct {
		trust     string
		wantKnown bool
	}{{"foreign", false}, {"absent", true}} {
		var asked []string
		o := &Ops{ServerHost: "a"}
		o.extQueryOverride = func(_ context.Context, _, _, sql string) (string, error) {
			asked = append(asked, sql)
			if strings.Contains(sql, "s(extversion, reason)") {
				return tc.trust, nil
			}
			if strings.Contains(sql, "pg_depend d") {
				return "ok", nil // the ownership of a relation: it may not be reached
			}
			return `{"n": 0, "objs": []}`, nil // the features that read no relation of kingres (columnar, sketch, pushdown) are still read
		}
		use, err := pgExtReader{o: o}.FeatureUse(context.Background(), "a", "shop")
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{"sharding", "moves", "timepart", "ledger"} {
			if u := use[f]; u.Known != tc.wantKnown || u.Count != 0 || len(u.Objects) != 0 {
				t.Errorf("trust %s: feature %s was read: %+v", tc.trust, f, u)
			}
		}
		for _, q := range asked {
			if !strings.Contains(q, "s(extversion, reason)") && strings.Contains(q, "kingres.") {
				t.Errorf("trust %s: a relation of kingres was queried after the check said so: %s", tc.trust, q)
			}
		}
	}
}

// N1: a failover that starts while the restarts of a preload change go on is found by its task, not by the catalog (which changes late): the preload task pauses
// before the next restart, restarts nothing more, and leaves the lists as they are; it goes on when it is resumed.
func TestN1AFailoverBetweenTwoPreloadRestartsPausesTheTask(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	calls := 0
	for _, o := range c.ops {
		o.preloadFailoverOverride = func(context.Context) (string, error) {
			calls++
			if calls > 2 { // two restarts go through, then a failover task exists
				return "server.failover", nil
			}
			return "", nil
		}
	}
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Paused {
		t.Fatalf("the task is %s, want paused: %+v", got.State, got.Error)
	}
	n := 0
	for _, l := range c.log {
		if strings.HasPrefix(l, "restart") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d instances were restarted, want the 2 before the failover: %v", n, c.log)
	}
	if !strings.Contains(got.Detail, "server.failover") {
		t.Errorf("the detail does not say why: %q", got.Detail)
	}
	// A hazard that cannot be read pauses it too.
	c = preloadCluster(t, "a", "b")
	in, _ = c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	for _, o := range c.ops {
		o.preloadFailoverOverride = func(context.Context) (string, error) { return "", errors.New("the system database is down") }
	}
	if got := c.run(t, KindPreloadUpdate, "cluster", "preload", in); got.State != task.Paused {
		t.Errorf("an unreadable system database: %s %+v", got.State, got.Error)
	}
	for _, l := range c.log {
		if strings.HasPrefix(l, "restart") {
			t.Errorf("an instance was restarted without knowing that no failover runs: %v", c.log)
		}
	}
}

// N1, the rollback: it restarts the instances again, so it meets a failover just the same. It stops where it is, with the progress recorded, and the roles that it
// uses are the ones of now.
func TestN1TheRollbackAlsoStopsForAFailover(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	c.backends["b"].failWith[11] = "fxlib2" // instance 11 of server b does not come back: the rollback starts
	hazard := false
	for _, o := range c.ops {
		o.preloadFailoverOverride = func(context.Context) (string, error) {
			if hazard {
				return "server.failover", nil
			}
			return "", nil
		}
	}
	// the failover starts at the moment the rollback begins: after the lists were written back
	for _, b := range c.backends {
		b.onRestartFail = func() { hazard = true }
	}
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Paused {
		t.Fatalf("the task is %s, want paused: %+v", got.State, got.Error)
	}
	restarts := 0
	for _, l := range c.log {
		if strings.HasPrefix(l, "restart") {
			restarts++
		}
	}
	if restarts > 3 {
		t.Errorf("the rollback restarted instances while a failover runs: %v", c.log)
	}
	if strings.Join(c.store.libs, ",") != "fxlib" {
		t.Errorf("the record is %v: the lists are written back before the restarts", c.store.libs)
	}
}

// A library of a bundled entry that has no digests for the platform of the server is not accepted: the loop over the digests would be empty and pass it.
func TestAPreloadLibraryWithoutDigestsForThePlatformIsRefused(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	for _, s := range c.cp.states {
		s.Platform = "el9" // the fixture registry has digests of the default platform only
	}
	in, err := c.preloadIn(t, []string{"fxlib", "fxsig"}, false)
	if err != nil {
		t.Fatal(err)
	}
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Failed || got.Error == nil || got.Error.Code != string(problem.ServerRequirementMissing) || !strings.Contains(got.Error.Message, "no digests") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	for _, l := range c.log {
		if strings.HasPrefix(l, "write") {
			t.Fatalf("a list was written: %v", c.log)
		}
	}
	// the default platform passes, as before
	c = preloadCluster(t, "a", "b")
	in, _ = c.preloadIn(t, []string{"fxlib", "fxsig"}, false)
	if got := c.run(t, KindPreloadUpdate, "cluster", "preload", in); got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
}
