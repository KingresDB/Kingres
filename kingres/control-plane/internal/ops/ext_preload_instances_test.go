// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The standby/preload race, part ii: the read back of the preload task, the state page and the alert look at EVERY instance, the copies included.

var (
	fixedHead = []string{"kingres_shard", "kingres_ledger", "kingres_columnar", "pg_stat_statements", "kingres_ldap_password"}
	oldList   = append(append([]string(nil), fixedHead...), "fxlib")
	newList   = append(append([]string(nil), fixedHead...), "fxlib", "fxlib2")
)

// instModel is the instances of the servers of a fake cluster: the fixture's four (ports 0, as the fixture's topology has them) and the ones a test adds.
type instModel struct {
	mu      sync.Mutex
	byHost  map[string][]*PreloadInstance
	records []preloadStandbyRec
	// later are the records that exist once the request has been accepted (armed): a copy that begins after the check of the request.
	later []preloadStandbyRec
	armed bool
	polls int
	// readyAfter: a copying instance becomes a running one with the OLD list in its file after that many reads of its server (0: never).
	readyAfter int
}

func (m *instModel) read(_ context.Context, server string) ([]PreloadInstance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []PreloadInstance
	for _, in := range m.byHost[server] {
		if in.Copying && m.readyAfter > 0 {
			m.polls++
			if m.polls >= m.readyAfter {
				in.Copying, in.Running, in.Port = false, true, 6001
				in.HasConfig, in.Configured, in.LoadedKnown, in.Loaded = true, oldList, true, oldList
				m.later = nil
			}
		}
		out = append(out, *in)
	}
	return out, nil
}

func (m *instModel) standbys(context.Context) ([]preloadStandbyRec, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := append([]preloadStandbyRec(nil), m.records...)
	if m.armed {
		out = append(out, m.later...)
	}
	return out, nil
}

// modelBackend is the fake backend that keeps the model true: a restart loads what the file has, a write puts the list into the files that are not copies.
type modelBackend struct {
	*fakePreloadBackend
	m *instModel
}

func (b modelBackend) Refresh(ctx context.Context) error {
	if err := b.fakePreloadBackend.Refresh(ctx); err != nil {
		return err
	}
	b.m.mu.Lock()
	defer b.m.mu.Unlock()
	cur := append(append([]string(nil), fixedHead...), b.extra...)
	for _, in := range b.m.byHost[b.server] {
		if !in.Copying && in.HasConfig {
			in.Configured = cur
		}
	}
	return nil
}

func (b modelBackend) Restart(ctx context.Context, id int) error {
	if err := b.fakePreloadBackend.Restart(ctx, id); err != nil {
		return err
	}
	b.m.mu.Lock()
	defer b.m.mu.Unlock()
	for _, in := range b.m.byHost[b.server] {
		if in.ID == id {
			in.Running, in.LoadedKnown, in.Loaded = true, true, in.Configured
		}
	}
	return nil
}

func fixtureInstance(id int, role string, group int) *PreloadInstance {
	return &PreloadInstance{ID: id, Role: role, Group: group, Running: true, HasConfig: true, Configured: oldList, LoadedKnown: true, Loaded: oldList}
}

// withInstances gives every Ops of the cluster the model: the four instances of the fixture, and the extra ones that the test adds to server a.
func withInstances(c *extCluster, extra ...*PreloadInstance) *instModel {
	m := &instModel{byHost: map[string][]*PreloadInstance{}}
	m.byHost["a"] = append([]*PreloadInstance{fixtureInstance(1, "primary", 0), fixtureInstance(10, "standby", 1)}, extra...)
	m.byHost["b"] = []*PreloadInstance{fixtureInstance(2, "primary", 1), fixtureInstance(11, "standby", 0)}
	for id, o := range c.ops {
		o.preloadInstancesOverride = m.read
		o.preloadStandbysOverride = m.standbys
		o.preloadBackendOverride = modelBackend{fakePreloadBackend: c.backends[id], m: m}
	}
	return m
}

func quickReadBack(t *testing.T, wait time.Duration) {
	t.Helper()
	w, p := preloadCopyWait, preloadReadPoll
	preloadCopyWait, preloadReadPoll = wait, time.Millisecond
	t.Cleanup(func() { preloadCopyWait, preloadReadPoll = w, p })
}

func countLog(c *extCluster, want string) int {
	n := 0
	for _, l := range c.log {
		if l == want {
			n++
		}
	}
	return n
}

// A standby that is not in the catalog and runs the old list (it was copied while the list changed): the restart order of the task does not name it, the read
// back finds it and restarts it, after the instances of the order.
func TestReadBackRestartsAStandbyThatRunsTheOldList(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	withInstances(c, &PreloadInstance{ID: 100, Port: 6001, Role: "standby", Group: 1, Running: true, HasConfig: true, Configured: oldList, LoadedKnown: true, Loaded: oldList})
	in, err := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	if err != nil {
		t.Fatal(err)
	}
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if n := countLog(c, "restart a 100"); n != 1 {
		t.Fatalf("the standby that was not in the order was restarted %d times, want once: %v", n, c.log)
	}
	last := ""
	for _, l := range c.log {
		if strings.HasPrefix(l, "restart") {
			last = l
		}
	}
	if last != "restart a 100" {
		t.Errorf("the instances of the order come first, the read back after them: last restart %q in %v", last, c.log)
	}
}

// The standby is being copied when the read back begins: the step waits, and when the copy is over it has the old list in its file (it was rendered before the
// list was written): the list is written again and the standby is restarted. The task ends done.
func TestReadBackWaitsForTheCopyAndRepairsIt(t *testing.T) {
	quickReadBack(t, time.Minute)
	c := preloadCluster(t, "a", "b")
	m := withInstances(c, &PreloadInstance{ID: 100, Role: "standby", Group: 1, Copying: true})
	m.readyAfter = 3
	m.later = []preloadStandbyRec{{Group: 1, Server: "a", InstanceID: 100, State: "creating"}}
	in, err := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	m.armed = true
	if err != nil {
		t.Fatal(err)
	}
	got := c.runSettled(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Done {
		t.Fatalf("%s %+v %q", got.State, got.Error, got.Detail)
	}
	if countLog(c, "restart a 100") != 1 {
		t.Errorf("the copied standby was not restarted once: %v", c.log)
	}
	if countLog(c, "write a fxlib,fxlib2 (unchanged)") < 1 {
		t.Errorf("the list was not written again on the server of the copy: %v", c.log)
	}
}

// A copy that does not finish within the bound: the task PAUSES and names the instance; it is neither done nor failed. The same for a standby that a record names
// and that its server does not report (the copy has not begun there).
func TestReadBackPausesWhenTheCopyDoesNotFinish(t *testing.T) {
	quickReadBack(t, 30*time.Millisecond)
	for name, setup := range map[string]func(*extCluster) *instModel{
		"copying": func(c *extCluster) *instModel {
			m := withInstances(c, &PreloadInstance{ID: 100, Role: "standby", Group: 1, Copying: true})
			m.later = []preloadStandbyRec{{Group: 1, Server: "a", InstanceID: 100, State: "rebuilding"}}
			return m
		},
		"recorded only": func(c *extCluster) *instModel {
			m := withInstances(c)
			m.later = []preloadStandbyRec{{Group: 1, Server: "a", InstanceID: 100, State: "creating"}}
			return m
		},
	} {
		c := preloadCluster(t, "a", "b")
		m := setup(c)
		in, err := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
		m.armed = true
		if err != nil {
			t.Fatal(err)
		}
		got := c.runSettled(t, KindPreloadUpdate, "cluster", "preload", in)
		if got.State != task.Paused {
			t.Fatalf("%s: the task is %s, want paused: %+v", name, got.State, got.Error)
		}
		if !strings.Contains(got.Detail, "instance 100") || !strings.Contains(got.Detail, "server a") || !strings.Contains(got.Detail, "group 1") {
			t.Errorf("%s: the pause does not name the instance: %q", name, got.Detail)
		}
		if strings.Join(c.store.libs, ",") != "fxlib,fxlib2" {
			t.Errorf("%s: the list is recorded: %v", name, c.store.libs)
		}
	}
}

// Without a restart the read back does not wait for a copy and does not restart anything: it only sees that the files have the list.
func TestReadBackOfATaskWithoutRestartLeavesTheInstancesAlone(t *testing.T) {
	quickReadBack(t, 30*time.Millisecond)
	c := preloadCluster(t, "a", "b")
	m := withInstances(c, &PreloadInstance{ID: 100, Role: "standby", Group: 1, Copying: true},
		&PreloadInstance{ID: 101, Port: 6002, Role: "standby", Group: 1, Running: true, HasConfig: true, Configured: oldList, LoadedKnown: true, Loaded: oldList})
	m.later = []preloadStandbyRec{{Group: 1, Server: "a", InstanceID: 100, State: "creating"}}
	in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, false)
	m.armed = true
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	for _, l := range c.log {
		if strings.HasPrefix(l, "restart") {
			t.Errorf("a task without restart restarted something: %v", c.log)
		}
	}
}

// The file of a running instance has another list after the write (a write that did not reach it) and the repeated write does not help: the task fails and says which.
func TestReadBackFailsForAnInstanceThatKeepsTheOldFile(t *testing.T) {
	quickReadBack(t, 30*time.Millisecond)
	c := preloadCluster(t, "a", "b")
	m := withInstances(c)
	// an instance that the write never reaches (no config line is rewritten for it): it says it has no copy in progress but keeps the old list
	m.byHost["b"] = append(m.byHost["b"], &PreloadInstance{ID: 100, Port: 6001, Role: "standby", Group: 0, Running: true, HasConfig: true, Configured: oldList, LoadedKnown: true, Loaded: oldList, Copying: false})
	for _, o := range c.ops {
		be := o.preloadBackendOverride.(modelBackend)
		o.preloadBackendOverride = stubbornBackend{modelBackend: be}
	}
	in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Failed || got.Error == nil || !strings.Contains(got.Error.Message, "instance 100") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
}

// stubbornBackend does not bring the file of instance 100 up to date.
type stubbornBackend struct{ modelBackend }

func (b stubbornBackend) Refresh(ctx context.Context) error {
	b.m.mu.Lock()
	var keep []*PreloadInstance
	for _, in := range b.m.byHost[b.server] {
		if in.ID == 100 {
			in.Copying = true // out of the way of the model's refresh
			keep = append(keep, in)
		}
	}
	b.m.mu.Unlock()
	err := b.modelBackend.Refresh(ctx)
	b.m.mu.Lock()
	for _, in := range keep {
		in.Copying = false
	}
	b.m.mu.Unlock()
	return err
}

// The request is refused while a standby record is creating or rebuilding, and not when every standby is ready.
func TestPrepareRefusesWhileAStandbyIsBeingCopied(t *testing.T) {
	for _, state := range []string{"creating", "rebuilding"} {
		c := preloadCluster(t, "a", "b")
		m := withInstances(c)
		m.records = []preloadStandbyRec{{Group: 1, Server: "b", InstanceID: 12, State: state}}
		_, err := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
		p := wantCode(t, err, problem.OperationInProgress)
		if !strings.Contains(p.Detail, "instance 12") || !strings.Contains(p.Detail, "group 1") || !strings.Contains(p.Detail, "server b") {
			t.Errorf("%s: the refusal does not name the copy: %q", state, p.Detail)
		}
	}
	c := preloadCluster(t, "a", "b")
	m := withInstances(c)
	m.records = []preloadStandbyRec{{Group: 1, Server: "b", InstanceID: 12, State: "ready"}}
	if _, err := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true); err != nil {
		t.Fatalf("a streaming standby does not stop the change: %v", err)
	}
}

// GET /cluster/preload: a standby that runs another list than the record makes the server differ, and the instances are listed, the ones that are behind first.
func TestPreloadStateListsEveryInstanceAndDiffersForAStandby(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	standby := &PreloadInstance{ID: 100, Port: 6001, Role: "standby", Group: 1, Running: true, HasConfig: true, Configured: oldList, LoadedKnown: true, Loaded: fixedHead}
	m := withInstances(c, standby, &PreloadInstance{ID: 101, Role: "standby", Group: 0, Copying: true})
	m.records = []preloadStandbyRec{{Group: 0, Server: "a", InstanceID: 101, State: "creating"}}
	out, err := c.leader().GetPreloadLibraries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var a, b = out.Servers[0], out.Servers[1]
	if a.ServerID != "a" {
		a, b = b, a
	}
	if !a.Differs {
		t.Errorf("server a runs a standby with another list, and says it does not differ: %+v", a)
	}
	if b.Differs || len(b.Instances) != 2 {
		t.Errorf("server b is as the record says: %+v", b)
	}
	if len(a.Instances) != 4 {
		t.Fatalf("server a has 4 instances: %+v", a.Instances)
	}
	states := map[int32]string{}
	for _, in := range a.Instances {
		states[in.InstanceID] = in.State
	}
	if states[100] != "running" || states[101] != "copying" || states[1] != "running" {
		t.Errorf("states %v", states)
	}
	if first := a.Instances[0]; first.InstanceID == 1 || first.InstanceID == 10 {
		t.Errorf("the instances that are behind come first: %+v", a.Instances)
	}
	for _, in := range a.Instances {
		if in.InstanceID == 100 && (!in.PendingRestart || strings.Join(in.Running, ",") != strings.Join(fixedHead, ",") || strings.Join(in.Configured, ",") != strings.Join(oldList, ",")) {
			t.Errorf("instance 100: %+v", in)
		}
		if in.InstanceID == 101 && in.Running != nil {
			t.Errorf("a copy runs nothing: %+v", in)
		}
	}
}

// The alert: an instance that runs another list than the record is reported at the second evaluation in a row, with its own subject; its file with another list at
// the first; a copy is not reported.
func TestPreloadDiffersAlertLooksAtEveryInstance(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	m := withInstances(c,
		&PreloadInstance{ID: 100, Port: 6001, Role: "standby", Group: 1, Running: true, HasConfig: true, Configured: oldList, LoadedKnown: true, Loaded: fixedHead},
		&PreloadInstance{ID: 101, Port: 6002, Role: "standby", Group: 0, Running: true, HasConfig: true, Configured: fixedHead, LoadedKnown: true, Loaded: fixedHead},
		&PreloadInstance{ID: 102, Role: "standby", Group: 0, Copying: true})
	subjects := func() []string {
		f, _, _, err := c.leader().extFindings(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		var s []string
		for _, x := range f {
			if x.kind == AlertPreloadDiffers {
				s = append(s, x.subject)
			}
		}
		return s
	}
	first := strings.Join(subjects(), ",")
	if first != "server:a|aspect:instance:101" {
		t.Errorf("first evaluation: the file with another list is reported, the running list waits: %q", first)
	}
	second := strings.Join(subjects(), ",")
	if second != "server:a|aspect:instance:100,server:a|aspect:instance:101" {
		t.Errorf("second evaluation: %q", second)
	}
	// the standby is restarted: its alert is gone at the next evaluation, and one evaluation without a difference forgets the count
	m.mu.Lock()
	m.byHost["a"][2].Loaded = oldList
	m.mu.Unlock()
	if got := strings.Join(subjects(), ","); got != "server:a|aspect:instance:101" {
		t.Errorf("after the restart: %q", got)
	}
}

// An instance that an operator stopped on purpose, and an instance whose server's service is being stopped, are never started by the read back: the task pauses and
// names it (and nothing was restarted for it). An instance that merely does not run is started.
func TestReadBackDoesNotStartWhatAnOperatorStoppedOrWhatTheServiceStops(t *testing.T) {
	for name, tc := range map[string]struct {
		in   PreloadInstance
		want string
	}{
		"operator": {PreloadInstance{ID: 100, Port: 6001, Role: "standby", Group: 1, Running: false, HasConfig: true, Configured: oldList, Held: "operator"}, "stopped on purpose"},
		"service":  {PreloadInstance{ID: 100, Port: 6001, Role: "standby", Group: 1, Running: true, HasConfig: true, Configured: oldList, LoadedKnown: true, Loaded: oldList, Held: "service"}, "being stopped"},
	} {
		c := preloadCluster(t, "a", "b")
		in := tc.in
		withInstances(c, &in)
		task1, err := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
		if err != nil {
			t.Fatal(err)
		}
		got := c.run(t, KindPreloadUpdate, "cluster", "preload", task1)
		if got.State != task.Paused {
			t.Fatalf("%s: the task is %s, want paused: %+v", name, got.State, got.Error)
		}
		if !strings.Contains(got.Detail, "instance 100") || !strings.Contains(got.Detail, tc.want) {
			t.Errorf("%s: the pause does not name the instance and the reason: %q", name, got.Detail)
		}
		if countLog(c, "restart a 100") != 0 {
			t.Errorf("%s: the held instance was restarted: %v", name, c.log)
		}
	}
	// the same instance, stopped and not held (it crashed): it is started by the read back
	c := preloadCluster(t, "a", "b")
	withInstances(c, &PreloadInstance{ID: 100, Port: 6001, Role: "standby", Group: 1, Running: false, HasConfig: true, Configured: oldList})
	in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	if got := c.run(t, KindPreloadUpdate, "cluster", "preload", in); got.State != task.Done || countLog(c, "restart a 100") != 1 {
		t.Fatalf("%s %+v %v", got.State, got.Error, c.log)
	}
}

func TestHeldReason(t *testing.T) {
	o := &Ops{}
	if r := o.heldReason(false, true); r != "" {
		t.Errorf("a running server: %q", r)
	}
	o.life.set(StateStopped, true)
	if r := o.heldReason(false, true); r != "operator" {
		t.Errorf("the primaries of a server that an operator stopped: %q", r)
	}
	if r := o.heldReason(false, false); r != "" {
		t.Errorf("a standby is not held by the stop of the server's primaries: %q", r)
	}
	if r := o.heldReason(true, false); r != "service" {
		t.Errorf("a service that stops holds every instance: %q", r)
	}
}

// A paused preload task is resumed by resumeTask and goes on from where it paused; another kind and a task that is not paused are refused.
func TestResumeTaskContinuesAPausedPreloadChange(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	hazard := true
	for _, o := range c.ops {
		o.preloadFailoverOverride = func(context.Context) (string, error) {
			if hazard {
				return "server.failover", nil
			}
			return "", nil
		}
	}
	tk, _ := c.engine.Submit(context.Background(), KindPreloadUpdate, task.Subject{Type: "cluster", ID: "preload"}, in, "admin")
	if got := runTask(t, c.engine, tk.ID); got.State != task.Paused {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	hazard = false
	if _, err := c.leader().ResumeTask(context.Background(), tk.ID); err != nil {
		t.Fatal(err)
	}
	c.leader().wg.Wait()
	got, _ := c.engine.Get(context.Background(), tk.ID)
	if got.State != task.Done {
		t.Fatalf("after the resume: %s %+v", got.State, got.Error)
	}
	_, err := c.leader().ResumeTask(context.Background(), tk.ID)
	wantCode(t, err, problem.OperationInProgress)
	// another kind of task
	other, _ := c.engine.Submit(context.Background(), KindPreloadCheck, task.Subject{Type: "cluster", ID: "preload"}, in, "admin")
	_, err = c.leader().ResumeTask(context.Background(), other.ID)
	wantCode(t, err, problem.UnsupportedOp)
}

// The planned restart steps of the task's order do not start an instance that an operator stopped on purpose, or one whose server's service is being stopped:
// the step pauses and names it, nothing is restarted for it.
func TestPlannedRestartStepPausesForAHeldInstance(t *testing.T) {
	for name, held := range map[string]string{"operator": "operator", "service": "service"} {
		c := preloadCluster(t, "a", "b")
		m := withInstances(c)
		m.byHost["a"][0].Held = held // the primary 1 of server a, the last of the order
		in, err := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
		if err != nil {
			t.Fatal(err)
		}
		got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
		if got.State != task.Paused {
			t.Fatalf("%s: the task is %s, want paused: %+v", name, got.State, got.Error)
		}
		if !strings.Contains(got.Detail, "instance 1") || !strings.Contains(got.Detail, "server a") {
			t.Errorf("%s: the pause does not name the instance: %q", name, got.Detail)
		}
		if countLog(c, "restart a 1") != 0 {
			t.Errorf("%s: the held instance was restarted: %v", name, c.log)
		}
		if countLog(c, "restart a 10") != 1 {
			t.Errorf("%s: the instances before it were restarted: %v", name, c.log)
		}
	}
}

// The rollback does not start an instance that has been stopped by an operator (or whose service is stopping) since its restart: the old list is written for
// it and the error names it; the others are restarted with the old list as before.
func TestRollbackDoesNotStartAHeldInstance(t *testing.T) {
	for name, held := range map[string]string{"operator": "operator", "service": "service"} {
		c := preloadCluster(t, "a", "b")
		m := withInstances(c)
		c.backends["b"].failWith[11] = "fxlib2"
		c.backends["b"].onRestartFail = func() { m.byHost["a"][1].Held = held } // after the standby 10 of a was restarted, before the rollback
		in, _ := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
		got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
		if got.State != task.Failed || got.Error == nil || got.Error.Code != string(problem.PreloadRolledBack) {
			t.Fatalf("%s: %s %+v", name, got.State, got.Error)
		}
		if !strings.Contains(got.Error.Message, "instance 10 on server a (not restarted:") || !strings.Contains(got.Error.Message, "starts with the previous list when it is started") {
			t.Errorf("%s: the error does not name the held instance: %q", name, got.Error.Message)
		}
		if n := countLog(c, "restart a 10"); n != 1 {
			t.Errorf("%s: the held instance was restarted by the rollback (%d restarts): %v", name, n, c.log)
		}
		if n := countLog(c, "restart b 11"); n != 2 {
			t.Errorf("%s: the other instance was not restarted with the old list (%d): %v", name, n, c.log)
		}
		if strings.Join(c.store.libs, ",") != "fxlib" {
			t.Errorf("%s: the record is %v", name, c.store.libs)
		}
	}
}

// runSettled runs a task the way the polling loop does: a run that ends with task.Later leaves the task running with a short lease, and the next claim (after
// the lease has run out by the clock of the store) runs the step again. It returns the task when it is done, failed or paused.
func (c *extCluster) runSettled(t *testing.T, kind, subjType, subjID string, in any) task.Task {
	t.Helper()
	tk, err := c.engine.Submit(context.Background(), kind, task.Subject{Type: subjType, ID: subjID}, in, "admin")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 600; i++ {
		_ = c.engine.RunNow(context.Background(), tk.ID, nil)
		got, gerr := c.engine.Get(context.Background(), tk.ID)
		if gerr != nil {
			t.Fatal(gerr)
		}
		if got.State != task.Running && got.State != task.Pending {
			return got
		}
		c.clk.Add(10 * time.Second)
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("the task did not settle")
	return task.Task{}
}

// The wait for a copy does not hold the polling loop: a run of the read back that meets a copy ENDS with the task still running, the step pending and the
// detail naming the copy, and the bound of the wait is measured from the recorded start (a second pass finds the same start).
func TestReadBackEndsItsRunWhileItWaitsForACopy(t *testing.T) {
	quickReadBack(t, 300*time.Millisecond)
	c := preloadCluster(t, "a", "b")
	m := withInstances(c, &PreloadInstance{ID: 100, Role: "standby", Group: 1, Copying: true})
	in, err := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	if err != nil {
		t.Fatal(err)
	}
	m.later = []preloadStandbyRec{{Group: 1, Server: "a", InstanceID: 100, State: "creating"}}
	m.armed = true
	tk, _ := c.engine.Submit(context.Background(), KindPreloadUpdate, task.Subject{Type: "cluster", ID: "preload"}, in, "admin")
	started := time.Now()
	_ = c.engine.RunNow(context.Background(), tk.ID, nil)
	if time.Since(started) > 200*time.Millisecond {
		t.Fatalf("the run lasted %v: it waited inside the run", time.Since(started))
	}
	got, _ := c.engine.Get(context.Background(), tk.ID)
	last := got.Steps[len(got.Steps)-1]
	if got.State != task.Running || last.State != task.StepPending || !strings.Contains(got.Detail, "Waiting for the copy of instance 100") {
		t.Fatalf("after the first pass: %s, last step %s, detail %q", got.State, last.State, got.Detail)
	}
	since1 := c.store.prog.WaitSince
	if since1 == "" {
		t.Fatal("the start of the wait is not recorded")
	}
	c.clk.Add(10 * time.Second)
	_ = c.engine.RunNow(context.Background(), tk.ID, nil)
	if c.store.prog.WaitSince != since1 {
		t.Errorf("the start of the wait moved: %q then %q", since1, c.store.prog.WaitSince)
	}
	time.Sleep(350 * time.Millisecond)
	c.clk.Add(10 * time.Second)
	_ = c.engine.RunNow(context.Background(), tk.ID, nil)
	if got, _ = c.engine.Get(context.Background(), tk.ID); got.State != task.Paused {
		t.Fatalf("after the bound: %s, want paused", got.State)
	}
	if c.store.prog.WaitSince != "" {
		t.Errorf("a paused task keeps the start of the wait: %q", c.store.prog.WaitSince)
	}
}

// A server of an earlier version answers 404 to the call that reads its instances (a rolling upgrade that is not finished): the change of the list is refused
// at the request, and the task, if it was made before, fails at its first step; nothing is written or restarted in either case.
func TestPreloadChangeIsRefusedWhileAServerDoesNotKnowTheInstancesCall(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	m := withInstances(c)
	in, err := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	if err != nil {
		t.Fatal(err)
	}
	old := &peerclient.APIError{Status: 404, Code: "not_found", Message: "No such call."}
	for _, o := range c.ops {
		o.preloadInstancesOverride = func(ctx context.Context, server string) ([]PreloadInstance, error) {
			if server == "b" {
				return nil, old
			}
			return m.read(ctx, server)
		}
	}
	_, err = c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	p := wantCode(t, err, problem.ServerRequirementMissing)
	if !strings.Contains(p.Detail, "finish the upgrade of every server first") || !strings.Contains(p.Detail, "server b") {
		t.Errorf("the refusal does not say what to do: %q", p.Detail)
	}
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Failed || got.Error == nil || got.Error.Code != string(problem.ServerRequirementMissing) || !strings.Contains(got.Error.Message, "finish the upgrade") {
		t.Fatalf("the task: %s %+v", got.State, got.Error)
	}
	if len(c.log) != 0 {
		t.Fatalf("something was written or restarted before the refusal: %v", c.log)
	}
	if strings.Join(c.store.libs, ",") != "fxlib" {
		t.Errorf("the record changed: %v", c.store.libs)
	}
	// A server that cannot be reached is not an unsupported one: the request goes on (the check of the task deals with it).
	for _, o := range c.ops {
		o.preloadInstancesOverride = func(ctx context.Context, server string) ([]PreloadInstance, error) {
			if server == "b" {
				return nil, errors.New("connection refused")
			}
			return m.read(ctx, server)
		}
	}
	if _, err := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true); err != nil {
		t.Errorf("an unreachable server was taken for an old one: %v", err)
	}
}

// flakyProgressStore fails its first reads of the progress record (the system database restarts while the read back waits for a copy).
type flakyProgressStore struct {
	active func() bool // the failures begin when the read back is waiting (the planned restarts before it are not what this tests)
	*fakePreloadStore
	failures int
}

func (s *flakyProgressStore) Progress(ctx context.Context) (preloadProgress, error) {
	if s.failures > 0 && s.active() {
		s.failures--
		return preloadProgress{}, errors.New("failed to connect: the database system is starting up (SQLSTATE 57P03)")
	}
	return s.fakePreloadStore.Progress(ctx)
}

// A store that cannot be read while the read back waits for a copy is not a failure of the task: the pass is repeated (task.Later) and the task ends done when
// the copy is over, never step_failed.
func TestReadBackWaitsThroughTheErrorsOfTheStore(t *testing.T) {
	quickReadBack(t, time.Minute)
	c := preloadCluster(t, "a", "b")

	flaky := &flakyProgressStore{fakePreloadStore: c.store, failures: 4, active: func() bool { return countLog(c, "restart a 1") > 0 }}
	for _, o := range c.ops {
		o.preloadStoreOverride = flaky
	}
	m := withInstances(c, &PreloadInstance{ID: 100, Role: "standby", Group: 1, Copying: true})
	m.readyAfter = 40 // the copy is still going on when the read back begins, however many times the planned restarts looked at it
	in, err := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	if err != nil {
		t.Fatal(err)
	}
	m.later = []preloadStandbyRec{{Group: 1, Server: "a", InstanceID: 100, State: "creating"}}
	m.armed = true
	got := c.runSettled(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Done {
		t.Fatalf("%s %+v %q", got.State, got.Error, got.Detail)
	}
	if flaky.failures != 0 {
		t.Errorf("%d failures of the store were not met", flaky.failures)
	}
}

// A server that is unreachable at the request and at the first step may be back, and old, at the first write: the peers are asked again just before the first
// write, and the change is refused with nothing written.
func TestPreloadChangeAsksThePeersAgainBeforeTheFirstWrite(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	m := withInstances(c)
	var calls int
	for _, o := range c.ops {
		o.preloadInstancesOverride = func(ctx context.Context, server string) ([]PreloadInstance, error) {
			if server == "b" {
				calls++
				if calls <= 2 { // the request and the first step
					return nil, errors.New("connection refused")
				}
				return nil, &peerclient.APIError{Status: 404, Code: "not_found", Message: "No such call."}
			}
			return m.read(ctx, server)
		}
	}
	in, err := c.preloadIn(t, []string{"fxlib", "fxlib2"}, true)
	if err != nil {
		t.Fatalf("the request: %v", err)
	}
	got := c.run(t, KindPreloadUpdate, "cluster", "preload", in)
	if got.State != task.Failed || got.Error == nil || got.Error.Code != string(problem.ServerRequirementMissing) || !strings.Contains(got.Error.Message, "finish the upgrade") {
		t.Fatalf("the task: %s %+v", got.State, got.Error)
	}
	if calls < 3 {
		t.Errorf("the peer was asked %d times, want a third time at the write step", calls)
	}
	if len(c.log) != 0 {
		t.Fatalf("something was written or restarted: %v", c.log)
	}
	if strings.Join(c.store.libs, ",") != "fxlib" {
		t.Errorf("the record changed: %v", c.store.libs)
	}
}

// The refusal of resumeTask for a failed server join says what to do (issue: it said only which kinds can be resumed).
func TestResumeRefusalOfAServerAddSaysToAddAgain(t *testing.T) {
	if got := resumeRefusal("server.add"); !strings.Contains(got, "addServer") || !strings.Contains(got, "cleaned up") {
		t.Errorf("server.add: %q", got)
	}
	if got := resumeRefusal("backup.run"); !strings.Contains(got, "preload") {
		t.Errorf("another kind: %q", got)
	}
}
