// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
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
	// fences, when set, makes the net refuse a step that changes something the way internalapi does: no token in the context is refused, a token is checked by the registry.
	fences *fence.Registry
	// skipGroups are the groups that SweepTopology leaves out (a server that cannot report its instances).
	skipGroups []int32
}

func (n *sweepNet) Topology(context.Context) (closureTopo, error) {
	var fp clonesnap.Fingerprint
	for g := int32(1); g <= 3; g++ {
		fp.Primaries = append(fp.Primaries, clonesnap.FPPrimary{Group: g, Server: "s", Instance: int(g)})
	}
	return closureTopo{FP: fp}, nil
}

func (n *sweepNet) Step(ctx context.Context, g closureGroup, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.down[g.Group] {
		return clonesnap.StepResult{}, errors.New("connection refused")
	}
	if n.fences != nil && !clonesnap.ReadOnlyStep(req.Kind) {
		tok, ok := fence.From(ctx)
		if !ok {
			return clonesnap.StepResult{}, errors.New("400 bad_request: A step that changes a database must carry the fence header of the task run it is made for.")
		}
		if err := n.fences.Check(tok); err != nil {
			return clonesnap.StepResult{}, errors.New("409 fenced: " + err.Error())
		}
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
	res, err := o.SweepCloneLeftovers(context.Background(), 1)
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
	res, err = o.SweepCloneLeftovers(context.Background(), 1)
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
	res, err := o.SweepCloneLeftovers(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(net.dropped) != 0 || len(res.Unreachable) != 1 || res.Unreachable[0] != 2 {
		t.Fatalf("while the server is down: dropped %v, %+v", net.dropped, res)
	}
	net.down[2] = false
	res, err = o.SweepCloneLeftovers(context.Background(), 1)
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
	res, err := o.SweepCloneLeftovers(context.Background(), 1)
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
	res, err := o.SweepCloneLeftovers(context.Background(), 1)
	if err != nil || len(res.Removed) != 0 {
		t.Fatalf("%v %+v", err, res)
	}
}

// SweepTopology makes the fake net a topology that can skip groups, as the live net does for a server that cannot report its instances.
func (n *sweepNet) SweepTopology(ctx context.Context) (closureTopo, []int32, error) {
	t, err := n.Topology(ctx)
	if err != nil || len(n.skipGroups) == 0 {
		return t, nil, err
	}
	var keep []clonesnap.FPPrimary
	for _, p := range t.FP.Primaries {
		skip := false
		for _, g := range n.skipGroups {
			skip = skip || p.Group == g
		}
		if !skip {
			keep = append(keep, p)
		}
	}
	t.FP.Primaries = keep
	return t, n.skipGroups, nil
}

// The drop carries the fence token of the sweep under the term of the job: a net that enforces the header as internalapi does accepts it, refuses a call without a
// token, and refuses the term of a leader that was overtaken (the reported bug: the drop of a leftover on another server was answered 400 and never made).
func TestSweepDropCarriesTheFenceTokenOfTheTerm(t *testing.T) {
	net := &sweepNet{dbs: map[int32][]string{}, down: map[int32]bool{}, fences: fence.NewRegistry()}
	o, store, _ := sweepWorld(t, net)
	_, name := sweepTask(t, store, KindDatabaseClone, task.Failed, time.Hour, "", sweepNonce)
	net.dbs[2] = []string{name}
	// a leader of term 7 drops it
	res, err := o.SweepCloneLeftovers(context.Background(), 7)
	if err != nil || len(net.dropped) != 1 || len(res.Removed) != 1 || len(res.Unreachable) != 0 {
		t.Fatalf("term 7: %v dropped %v %+v", err, net.dropped, res)
	}
	// a leader of term 6 (overtaken) is refused and the database stays
	_, name2 := sweepTask(t, store, KindDatabaseClone, task.Failed, time.Hour, "", sweepNonce)
	net.dbs[2] = []string{name2}
	net.dropped = nil
	res, err = o.SweepCloneLeftovers(context.Background(), 6)
	if err != nil || len(net.dropped) != 0 || len(res.Removed) != 0 || len(res.Unreachable) != 1 || res.Unreachable[0] != 2 {
		t.Fatalf("term 6 after 7: %v dropped %v %+v", err, net.dropped, res)
	}
	// the current leader (term 7 again, or a newer one) drops it
	if _, err = o.SweepCloneLeftovers(context.Background(), 8); err != nil || len(net.dropped) != 1 || net.dropped[0] != name2 {
		t.Fatalf("term 8: %v dropped %v", err, net.dropped)
	}
	// the token is the reserved sweep task under the term, and no task of the engine can carry that number
	if err := net.fences.Check(fence.Token{Task: CloneSweepFenceTask, Epoch: 7}); !errors.Is(err, fence.ErrFenced) {
		t.Errorf("the registry did not record the sweep token: %v", err)
	}
	if CloneSweepFenceTask != 1<<42 {
		t.Error("the sweep fence number must stay 1<<42 (the internalapi test and the numbers of the credential store, 1<<40 and 1<<41, rely on it)")
	}
}

// A server that cannot report its instances costs the pass its groups only: the other groups are swept and the skipped ones are named.
func TestSweepGoesOnWithTheGroupsThatCanBeRead(t *testing.T) {
	net := &sweepNet{dbs: map[int32][]string{}, down: map[int32]bool{}, skipGroups: []int32{3}}
	o, store, _ := sweepWorld(t, net)
	_, a := sweepTask(t, store, KindDatabaseClone, task.Failed, time.Hour, "", sweepNonce)
	_, b := sweepTask(t, store, KindDatabaseClone, task.Failed, time.Hour, "", sweepNonce)
	net.dbs[1], net.dbs[3] = []string{a}, []string{b}
	res, err := o.SweepCloneLeftovers(context.Background(), 1)
	if err != nil || len(net.dropped) != 1 || net.dropped[0] != a || len(res.Unreachable) != 1 || res.Unreachable[0] != 3 {
		t.Fatalf("%v dropped %v %+v", err, net.dropped, res)
	}
}

// A private database whose task row is gone is logged once per name, at warning, and never dropped.
func TestSweepLogsAnOrphanOncePerName(t *testing.T) {
	net := &sweepNet{dbs: map[int32][]string{}, down: map[int32]bool{}}
	o, _, _ := sweepWorld(t, net)
	var buf bytes.Buffer
	o.Log = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	name := "kingres_clone_987654_" + sweepNonce
	// The record of logged names lives as long as the process: forget this name so that the test also passes with -count above 1.
	sweepOrphanLogged.Delete(name)
	net.dbs[1] = []string{name}
	for i := 0; i < 3; i++ {
		res, err := o.SweepCloneLeftovers(context.Background(), 1)
		if err != nil || len(res.Unknown) != 1 || len(net.dropped) != 0 {
			t.Fatalf("%v %+v %v", err, res, net.dropped)
		}
	}
	if n := strings.Count(buf.String(), name); n != 1 || !strings.Contains(buf.String(), "level=WARN") {
		t.Errorf("the orphan was logged %d times:\n%s", n, buf.String())
	}
}
