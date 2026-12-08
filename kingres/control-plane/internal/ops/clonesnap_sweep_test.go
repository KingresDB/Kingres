// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

const sweepNonce = "0123456789ab"

var sweepSeq int

// sweepNet is a cluster of databases by name: per group the private databases it holds, the groups that are down, and the drops that were asked.
type sweepNet struct {
	mu      sync.Mutex
	dbs     map[int32][]string
	down    map[int32]bool
	dropped []string
	listed  int
}

func (n *sweepNet) Topology(context.Context) (closureTopo, error) {
	var fp clonesnap.Fingerprint
	for g := int32(1); g <= 3; g++ {
		fp.Primaries = append(fp.Primaries, clonesnap.FPPrimary{Group: g, Server: "s", Instance: int(g)})
	}
	return closureTopo{FP: fp}, nil
}

func (n *sweepNet) Step(_ context.Context, g closureGroup, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.down[g.Group] {
		return clonesnap.StepResult{}, errors.New("connection refused")
	}
	switch req.Kind {
	case clonesnap.StepListPrivate:
		n.listed++
		return clonesnap.StepResult{Primary: true, Private: append([]string(nil), n.dbs[g.Group]...)}, nil
	case clonesnap.StepDropPrivate:
		for i, d := range n.dbs[g.Group] {
			if d == req.Database {
				n.dbs[g.Group] = append(n.dbs[g.Group][:i:i], n.dbs[g.Group][i+1:]...)
				n.dropped = append(n.dropped, req.Database)
				return clonesnap.StepResult{Primary: true, Renamed: true}, nil
			}
		}
		return clonesnap.StepResult{Primary: true}, nil
	}
	return clonesnap.StepResult{}, errors.New("the sweep must use no other step")
}

type sweepAudit struct {
	action, resourceID, actor, outcome string
	task                               int64
	details                            map[string]any
}

// sweepWorld makes an Ops with a task engine over a memory store and a recording audit.
func sweepWorld(t *testing.T, net *sweepNet) (*Ops, *task.MemStore, *[]sweepAudit) {
	t.Helper()
	store := task.NewMemStore()
	eng, err := task.NewEngine(store, nil, task.Options{Holder: "h", Lease: time.Minute, StoreTries: 1})
	if err != nil {
		t.Fatal(err)
	}
	var audits []sweepAudit
	var mu sync.Mutex
	o := &Ops{closureNetOverride: net}
	o.SetEngine(eng)
	o.AuditSystem = func(_ context.Context, action, rt, rid, actor, outcome string, id int64, d map[string]any) {
		mu.Lock()
		audits = append(audits, sweepAudit{action, rid, actor, outcome, id, d})
		mu.Unlock()
	}
	return o, store, &audits
}

// sweepTask puts a clone task of the given state into the store; the private name follows from the id of the store.
func sweepTask(t *testing.T, s *task.MemStore, kind string, state task.State, age time.Duration, mark string, nonce string) (task.Task, string) {
	t.Helper()
	sweepSeq++
	in := cloneInput{closureInput: closureInput{Nonce: nonce, Database: "newdb" + strconv.Itoa(sweepSeq), Source: "shop" + strconv.Itoa(sweepSeq)}, Mode: "data", Actor: "ann"}
	raw, _ := json.Marshal(in)
	tk, err := s.Create(context.Background(), task.Task{Kind: kind, State: state, SubjectType: "database", SubjectID: "newdb-" + string(state) + "-" + age.String() + mark, Input: raw, Mark: mark,
		CreatedAt: time.Now().Add(-age), UpdatedAt: time.Now().Add(-age)})
	if err != nil {
		t.Fatal(err)
	}
	return tk, in.private(tk.ID)
}

func TestCloneLeftoverVerdict(t *testing.T) {
	now := time.Now()
	in := cloneInput{closureInput: closureInput{Nonce: sweepNonce}}
	raw, _ := json.Marshal(in)
	mk := func(mut func(*task.Task)) task.Task {
		tk := task.Task{ID: 7, Kind: KindDatabaseClone, State: task.Failed, Input: raw, UpdatedAt: now.Add(-time.Hour)}
		if mut != nil {
			mut(&tk)
		}
		return tk
	}
	name := in.private(7)
	for _, c := range []struct {
		what  string
		name  string
		tk    task.Task
		found bool
		want  bool
	}{
		{"a failed clone", name, mk(nil), true, true},
		{"a canceled clone is a failed one", name, mk(func(t *task.Task) { t.Error = &task.Error{Code: task.CodeCanceled} }), true, true},
		{"a running clone", name, mk(func(t *task.Task) { t.State = task.Running }), true, false},
		{"a paused clone", name, mk(func(t *task.Task) { t.State = task.Paused }), true, false},
		{"a pending clone", name, mk(func(t *task.Task) { t.State = task.Pending }), true, false},
		{"a clone that is done", name, mk(func(t *task.Task) { t.State = task.Done }), true, false},
		{"a clone past its commit point", name, mk(func(t *task.Task) { t.Mark = cloneCommitMark(name) }), true, false},
		{"a mark that could not be read counts as committed", name, mk(func(t *task.Task) { t.Mark = task.MarkUnreadable }), true, false},
		{"a clone that ended a moment ago", name, mk(func(t *task.Task) { t.UpdatedAt = now.Add(-10 * time.Second) }), true, false},
		{"a task that is not a clone (the kept copy of a going back)", name, mk(func(t *task.Task) { t.Kind = KindDatabaseSnapshotRevert }), true, false},
		{"no such task", name, task.Task{}, false, false},
		{"another nonce in the name", "kingres_clone_7_ffffffffffff", mk(nil), true, false},
		{"another id in the name", "kingres_clone_8_" + sweepNonce, mk(nil), true, false},
		{"a snapshot database", "kingres_snap_7_" + sweepNonce, mk(nil), true, false},
		{"a user database", "shop", mk(nil), true, false},
		{"a name that only starts like the prefix", "kingres_clone_7_" + sweepNonce + "x", mk(nil), true, false},
		{"a name with an id that is not a number", "kingres_clone_x_" + sweepNonce, mk(nil), true, false},
	} {
		if got, why := cloneLeftoverVerdict(c.name, c.tk, c.found, now); got != c.want || (!got && why == "") {
			t.Errorf("%s: sweep %v (%q), want %v", c.what, got, why, c.want)
		}
	}
}

func TestSweepDropsOnlyTheLeftoversOfEndedClones(t *testing.T) {
	net := &sweepNet{dbs: map[int32][]string{}, down: map[int32]bool{}}
	o, store, audits := sweepWorld(t, net)
	failed, failedName := sweepTask(t, store, KindDatabaseClone, task.Failed, time.Hour, "", sweepNonce)
	_, runningName := sweepTask(t, store, KindDatabaseClone, task.Running, time.Hour, "", sweepNonce)
	_, recentName := sweepTask(t, store, KindDatabaseClone, task.Failed, 5*time.Second, "", sweepNonce)
	_, revertName := sweepTask(t, store, KindDatabaseSnapshotRevert, task.Failed, time.Hour, "", sweepNonce)
	committed, committedName := sweepTask(t, store, KindDatabaseClone, task.Failed, time.Hour, "", sweepNonce)
	_ = committed
	net.dbs[1] = []string{failedName, runningName}
	net.dbs[2] = []string{recentName, revertName, "kingres_clone_999_" + sweepNonce}
	net.dbs[3] = []string{committedName}
	// the failed clone left a copy on group 3 as well, which is up
	res, err := o.SweepCloneLeftovers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(net.dropped)
	// committedName is of a failed task with no commit mark here, so it is a leftover too
	want := []string{committedName, failedName}
	sort.Strings(want)
	if strings.Join(net.dropped, ",") != strings.Join(want, ",") {
		t.Errorf("dropped %v, want %v", net.dropped, want)
	}
	for _, keep := range []string{runningName, recentName, revertName, "kingres_clone_999_" + sweepNonce} {
		for _, d := range net.dropped {
			if d == keep {
				t.Errorf("%s must be left alone", keep)
			}
		}
	}
	if len(res.Removed) != 2 || len(res.Waiting) != 2 || len(res.Unknown) != 2 || len(res.Unreachable) != 0 {
		t.Errorf("the pass: %+v", res)
	}
	if len(*audits) != 2 {
		t.Fatalf("%d audit events, want 2", len(*audits))
	}
	for _, a := range *audits {
		if a.action != "cloneDatabase" || a.actor != "system" || a.outcome != "success" || !strings.HasPrefix(a.resourceID, "newdb") || a.details["phase"] != "leftoverRemoved" || a.task < 1 {
			t.Errorf("audit event: %+v", a)
		}
	}
	_ = failed
	// a second pass finds nothing to do
	net.dropped = nil
	res, err = o.SweepCloneLeftovers(context.Background())
	if err != nil || len(net.dropped) != 0 || len(res.Removed) != 0 || len(*audits) != 2 {
		t.Errorf("the second pass: %v %v %+v audits=%d", err, net.dropped, res, len(*audits))
	}
}

// The case of the cluster test: the server is down at the pass, so its group is skipped and named; on the pass after it answers the leftover is dropped.
func TestSweepWaitsForAServerThatIsDownAndDropsOnItsReturn(t *testing.T) {
	net := &sweepNet{dbs: map[int32][]string{}, down: map[int32]bool{2: true}}
	o, store, audits := sweepWorld(t, net)
	_, name := sweepTask(t, store, KindDatabaseClone, task.Failed, time.Hour, "", sweepNonce)
	net.dbs[2] = []string{name}
	res, err := o.SweepCloneLeftovers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(net.dropped) != 0 || len(res.Unreachable) != 1 || res.Unreachable[0] != 2 {
		t.Fatalf("while the server is down: dropped %v, %+v", net.dropped, res)
	}
	net.down[2] = false
	res, err = o.SweepCloneLeftovers(context.Background())
	if err != nil || len(net.dropped) != 1 || net.dropped[0] != name || len(res.Removed) != 1 || len(res.Unreachable) != 0 || len(*audits) != 1 {
		t.Fatalf("after the return: %v dropped %v %+v audits %d", err, net.dropped, res, len(*audits))
	}
}

// A drop that fails (the server went down between the list and the drop) is not an error of the pass and is tried again.
func TestSweepSurvivesAFailingDrop(t *testing.T) {
	net := &sweepNet{dbs: map[int32][]string{}, down: map[int32]bool{}}
	o, store, _ := sweepWorld(t, net)
	_, name := sweepTask(t, store, KindDatabaseClone, task.Failed, time.Hour, "", sweepNonce)
	net.dbs[1] = []string{name}
	o.closureNetOverride = &failingDrop{sweepNet: net}
	res, err := o.SweepCloneLeftovers(context.Background())
	if err != nil || len(res.Removed) != 0 || len(res.Unreachable) != 1 {
		t.Fatalf("%v %+v", err, res)
	}
}

type failingDrop struct{ *sweepNet }

func (f *failingDrop) Step(ctx context.Context, g closureGroup, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	if req.Kind == clonesnap.StepDropPrivate {
		return clonesnap.StepResult{}, errors.New("connection reset")
	}
	return f.sweepNet.Step(ctx, g, req)
}

func TestSweepWithoutAnEngineDoesNothing(t *testing.T) {
	o := &Ops{closureNetOverride: &sweepNet{}}
	res, err := o.SweepCloneLeftovers(context.Background())
	if err != nil || len(res.Removed) != 0 {
		t.Fatalf("%v %+v", err, res)
	}
}
