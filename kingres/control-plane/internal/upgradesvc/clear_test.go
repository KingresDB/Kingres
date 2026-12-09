// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// clearTopo has one server that runs the target, one that runs the old version and answers, and one that does not answer (version empty).
type clearTopo struct{}

func (clearTopo) Servers(context.Context) ([]ServerInfo, error) {
	return []ServerInfo{{ID: "a", Version: "0.3.0"}, {ID: "b", Version: "0.2.0"}, {ID: "c", Version: ""}}, nil
}
func (clearTopo) Major(context.Context) (int, error) { return 18, nil }

func clearService(t *testing.T) (*Service, *jTasks, *MemRepo) {
	s, tasks, _, repo, _ := jobService(t)
	s.Topo = clearTopo{}
	if err := repo.SetMixed(context.Background(), "0.3.0"); err != nil {
		t.Fatal(err)
	}
	return s, tasks, repo
}

func wantProblem(t *testing.T, err error, code string) {
	t.Helper()
	var p *problem.Problem
	if !errors.As(err, &p) || !strings.Contains(string(p.Code), code) {
		t.Errorf("want problem %s, got %v", code, err)
	}
}

// declareUpgradeConsistent as the contract says: never under an unfinished run, the final check is required, the forced form only for a server that does not answer, and the
// routing settings are set back before the state is cleared.
func TestClearingTheStateByHand(t *testing.T) {
	ctx := context.Background()
	s, tasks, repo := clearService(t)
	var order []string
	s.FinalCheck = func(_ context.Context, target string, left []string) error {
		order = append(order, "check:"+target+":"+strings.Join(left, ","))
		return nil
	}
	s.RestoreRouting = func(context.Context) error { order = append(order, "routing"); return nil }
	// an unfinished run: refused, whatever the versions say
	tasks.open[clusterupgrade.Kind] = &task.Task{ID: 9, Kind: clusterupgrade.Kind}
	_, err := s.Clear(ctx, ClearRequest{Force: true, Confirm: "0.3.0", Servers: []string{"b", "c"}})
	wantProblem(t, err, "upgrade_in_progress")
	delete(tasks.open, clusterupgrade.Kind)
	// the mechanical form with a server that is not at the target
	_, err = s.Clear(ctx, ClearRequest{})
	wantProblem(t, err, "upgrade_not_consistent")
	// the forced form leaves out only a server that does not answer: b answers
	_, err = s.Clear(ctx, ClearRequest{Force: true, Confirm: "0.3.0", Servers: []string{"b", "c"}})
	wantProblem(t, err, "upgrade_not_consistent")
	if len(order) != 0 {
		t.Fatalf("a refused clear checked or restored: %v", order)
	}
	// c is unreachable, b is not named: b is not at the target
	_, err = s.Clear(ctx, ClearRequest{Force: true, Confirm: "0.3.0", Servers: []string{"c"}})
	wantProblem(t, err, "upgrade_not_consistent")
	// a final check that fails keeps the state and does not touch the settings
	s.Topo = jTopo{}
	jt = "0.3.0"
	defer func() { jt = "0.2.0" }()
	s.FinalCheck = func(context.Context, string, []string) error {
		return errors.New("db shop: check_cluster() reports orphan")
	}
	_, err = s.Clear(ctx, ClearRequest{})
	wantProblem(t, err, "upgrade_not_consistent")
	if st, _, _ := repo.State(ctx); st != "mixed" {
		t.Error("the state was cleared under a failed final check")
	}
	// the check passes, the settings are restored, then the state is cleared
	s.FinalCheck = func(_ context.Context, target string, left []string) error {
		order = append(order, "check:"+target)
		return nil
	}
	if _, err := s.Clear(ctx, ClearRequest{}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(order, ",") != "check:0.3.0,routing" {
		t.Errorf("order %v", order)
	}
	if st, _, _ := repo.State(ctx); st != "none" {
		t.Errorf("the state is %s", st)
	}
	// a settings restore that fails keeps the state
	_ = repo.SetMixed(ctx, "0.3.0")
	s.RestoreRouting = func(context.Context) error { return errors.New("a server did not take it") }
	_, err = s.Clear(ctx, ClearRequest{})
	wantProblem(t, err, "upgrade_not_consistent")
	if st, _, _ := repo.State(ctx); st != "mixed" {
		t.Error("the state was cleared with the settings still off")
	}
}

// The forced form with a server that does not answer clears, and the final check does not ask the server that was left out.
func TestAForcedClearLeavesOutAServerThatDoesNotAnswer(t *testing.T) {
	ctx := context.Background()
	s, _, repo := clearService(t)
	s.Topo = forcedTopo{}
	var left []string
	s.FinalCheck = func(_ context.Context, _ string, l []string) error { left = l; return nil }
	if _, err := s.Clear(ctx, ClearRequest{Force: true, Confirm: "0.3.0", Servers: []string{"c"}}); err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 || left[0] != "c" {
		t.Errorf("%v", left)
	}
	if st, _, _ := repo.State(ctx); st != "none" {
		t.Error(st)
	}
}

type forcedTopo struct{}

func (forcedTopo) Servers(context.Context) ([]ServerInfo, error) {
	return []ServerInfo{{ID: "a", Version: "0.3.0"}, {ID: "b", Version: "0.3.0"}, {ID: "c", Version: ""}}, nil
}
func (forcedTopo) Major(context.Context) (int, error) { return 18, nil }

type statesKeys struct {
	states map[string][]KeyServer
	fail   error
}

func (k statesKeys) Add(context.Context, string, []byte) error    { return k.fail }
func (k statesKeys) Retire(context.Context, string, []byte) error { return k.fail }
func (k statesKeys) States(context.Context) (map[string][]KeyServer, error) {
	return k.states, nil
}

// A key is trusted when every server lists it and pending until then, whichever way it came: an endorsed key that one server of two accepted is pending, and becomes trusted when
// the other has it; a key without an endorsement that root added on every server becomes trusted; a retired key stays retired.
func TestAKeyIsTrustedWhenEveryServerHasIt(t *testing.T) {
	ctx := context.Background()
	s, _, _, repo, _ := jobService(t)
	s.Topo = forcedTopo{} // three servers
	fp1, fp2, fp3 := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	for _, k := range []KeyRec{{Fingerprint: fp1, KeyString: "k1", State: "trusted", AddedBy: "t"}, {Fingerprint: fp2, KeyString: "k2", State: "pending", AddedBy: "t"}, {Fingerprint: fp3, KeyString: "k3", State: "retired", AddedBy: "t"}} {
		_ = repo.PutKey(ctx, k)
	}
	tr := func(ids ...string) []KeyServer {
		var out []KeyServer
		for _, id := range ids {
			out = append(out, KeyServer{ServerID: id, State: "trusted"})
		}
		return out
	}
	s.Keys = statesKeys{states: map[string][]KeyServer{fp1: append(tr("a", "b"), KeyServer{ServerID: "c", State: "absent"}), fp2: tr("a", "b", "c"), fp3: tr("a", "b", "c")}}
	s.reconcileKeys(ctx)
	got := map[string]string{}
	recs, _ := repo.Keys(ctx)
	for _, k := range recs {
		got[k.Fingerprint] = k.State
	}
	if got[fp1] != "pending" || got[fp2] != "trusted" || got[fp3] != "retired" {
		t.Errorf("%v", got)
	}
	// the helpers do not answer for a key: nothing changes
	s.Keys = statesKeys{states: map[string][]KeyServer{}}
	s.reconcileKeys(ctx)
	if recs, _ := repo.Keys(ctx); recs[0].State == "" {
		t.Error("a key lost its state")
	}
}

// A request to pause that nobody consumed belongs to the run before: a new run starts without it.
func TestAStaleRequestToPauseDoesNotPauseTheNextRun(t *testing.T) {
	ctx := context.Background()
	s, _, _, repo, _ := jobService(t)
	_ = repo.PutRelease(ctx, ReleaseRec{Version: "0.3.0", Source: "github", Stored: true, Verified: true})
	_ = repo.RequestPause(ctx)
	if _, err := s.Start(ctx, StartRequest{Version: "0.3.0", Confirm: "0.3.0", ConfirmBackup: true}, "admin"); err != nil {
		t.Fatal(err)
	}
	if p, _ := repo.PausePending(ctx); p {
		t.Error("the run started with a pause that an earlier run left")
	}
}

// The rule for a key that every server holds (ADR 0080): trusted only when every server of the cluster answers and lists it. A server that does not answer (an image server with
// no valid key file, a helper that is down) is missing from the list, and the key stays pending; a key that is only in the database has no answer and does not become trusted.
func TestAKeyIsPromotedOnlyWhenEveryServerAnswersAndHoldsIt(t *testing.T) {
	ctx := context.Background()
	s, _, _, repo, _ := jobService(t)
	s.Topo = forcedTopo{} // three servers
	fp1, fp2, fp3 := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	for _, fp := range []string{fp1, fp2, fp3} {
		_ = repo.PutKey(ctx, KeyRec{Fingerprint: fp, KeyString: "k", State: "pending", AddedBy: "t"})
	}
	tr := func(ids ...string) []KeyServer {
		var out []KeyServer
		for _, id := range ids {
			out = append(out, KeyServer{ServerID: id, State: "trusted"})
		}
		return out
	}
	// fp1: all three hold it; fp2: two answered and hold it, the third did not answer; fp3: nobody lists it
	s.Keys = statesKeys{states: map[string][]KeyServer{fp1: tr("a", "b", "c"), fp2: tr("a", "b")}}
	s.reconcileKeys(ctx)
	got := map[string]string{}
	recs, _ := repo.Keys(ctx)
	for _, k := range recs {
		got[k.Fingerprint] = k.State
	}
	if got[fp1] != "trusted" || got[fp2] != "pending" || got[fp3] != "pending" {
		t.Errorf("%v", got)
	}
	// a server that loses the key (the image of an older tag) takes the cluster back to pending
	s.Keys = statesKeys{states: map[string][]KeyServer{fp1: append(tr("a", "b"), KeyServer{ServerID: "c", State: "absent"})}}
	s.reconcileKeys(ctx)
	if recs, _ := repo.Keys(ctx); recs[0].State != "pending" {
		t.Errorf("%v", recs)
	}
}

// A trusted key is not taken back because a server did not answer (a pod that restarts during a run): the steps of a run read the trusted keys at each step. A server that says
// the key is absent takes it back.
func TestATrustedKeyStaysTrustedWhileAServerIsSilent(t *testing.T) {
	ctx := context.Background()
	s, _, _, repo, _ := jobService(t)
	s.Topo = forcedTopo{}
	fp := strings.Repeat("a", 64)
	_ = repo.PutKey(ctx, KeyRec{Fingerprint: fp, KeyString: "k", State: "trusted", AddedBy: "t"})
	s.Keys = statesKeys{states: map[string][]KeyServer{fp: {{ServerID: "a", State: "trusted"}, {ServerID: "b", State: "trusted"}}}}
	s.reconcileKeys(ctx)
	if recs, _ := repo.Keys(ctx); recs[0].State != "trusted" {
		t.Errorf("demoted for a silent server: %v", recs)
	}
	s.Keys = statesKeys{states: map[string][]KeyServer{fp: {{ServerID: "a", State: "trusted"}, {ServerID: "b", State: "absent"}}}}
	s.reconcileKeys(ctx)
	if recs, _ := repo.Keys(ctx); recs[0].State != "pending" {
		t.Errorf("a server that lost the key: %v", recs)
	}
}
