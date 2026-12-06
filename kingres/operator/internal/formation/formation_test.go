// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package formation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------

func assertFormed(t *testing.T, f *Fake, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("kdb-%d.kingres-hl.db.svc", i)
		if f.State[id] != "clustered" || f.ClusterID[id] != "cluster-1" {
			t.Errorf("%s: %s %s", id, f.State[id], f.ClusterID[id])
		}
	}
	if f.Rec == nil || f.Rec.Phase != PhaseComplete || f.Rec.ClusterID != "cluster-1" {
		t.Errorf("record: %+v", f.Rec)
	}
	if f.Inits != 1 {
		t.Errorf("initCluster took effect %d times, want exactly 1 (K5)", f.Inits)
	}
	if len(f.Members) != n-1 {
		t.Errorf("members added: %v", f.Members)
	}
}

func TestFormsACluster(t *testing.T) {
	f := NewFake(3)
	if err := f.NewFormer(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertFormed(t, f, 3)
	if !f.Escrow || f.AutoFail {
		t.Errorf("escrow %v (want on), automatic failover %v (want off, K-i)", f.Escrow, f.AutoFail)
	}
	if f.Calls["addServer"] != 2 {
		t.Errorf("addServer calls: %d", f.Calls["addServer"])
	}
}

func TestOneServer(t *testing.T) {
	f := NewFake(1)
	if err := f.NewFormer(1).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.Rec.Phase != PhaseComplete || f.Calls["addServer"] != 0 {
		t.Errorf("%+v %v", f.Rec, f.Calls)
	}
}

func TestAutoFailoverOnlyWhenAsked(t *testing.T) {
	f := NewFake(3)
	fm := f.NewFormer(3)
	fm.Cfg.Initial.AutoFailover = true
	if err := fm.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !f.AutoFail {
		t.Errorf("automatic failover was asked for and is off")
	}
}

// T4: a kill at every step, then the next pass; the result is one cluster of
// three, formed once, every time.
func TestKilledAtEveryStep(t *testing.T) {
	probe := NewFake(3)
	if err := probe.NewFormer(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	total := probe.Count
	if total < 20 {
		t.Fatalf("only %d calls: the probe is not a formation", total)
	}
	for k := 1; k <= total; k++ {
		f := NewFake(3)
		f.KillAt = k
		err := runKillable(f.NewFormer(3))
		if !errors.Is(err, errKilled) {
			t.Fatalf("kill at %d: %v", k, err)
		}
		f.KillAt = 0
		if err := f.NewFormer(3).Run(context.Background()); err != nil {
			t.Fatalf("kill at call %d, second pass: %v (record %+v, log %v)", k, err, f.Rec, f.RecordLog)
		}
		assertFormed(t, f, 3)
		if t.Failed() {
			t.Fatalf("kill at call %d", k)
		}
	}
}

// A third pass changes nothing.
func TestSecondRunIsANoOp(t *testing.T) {
	f := NewFake(3)
	if err := f.NewFormer(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := f.Calls["addServer"] + f.Calls["initCluster"] + f.Calls["escrow"] + f.Calls["createRole"]
	if err := f.NewFormer(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	after := f.Calls["addServer"] + f.Calls["initCluster"] + f.Calls["escrow"] + f.Calls["createRole"]
	if before != after {
		t.Errorf("a pass over a formed cluster made %d changing calls", after-before)
	}
}

// T5: the record is there and the pods are empty: stop, change nothing.
func TestRecordedButPodsEmpty(t *testing.T) {
	for _, phase := range []string{PhaseInitialised, PhaseComplete} {
		f := NewFake(3)
		f.Rec = &Record{Phase: phase, Initiator: "kdb-0.kingres-hl.db.svc", ClusterID: "cluster-1"}
		err := f.NewFormer(3).Run(context.Background())
		if !errors.Is(err, ErrRecordedButEmpty) {
			t.Fatalf("%s: %v", phase, err)
		}
		if f.Calls["initCluster"] != 0 {
			t.Errorf("%s: initCluster was called", phase)
		}
	}
}

// T33: the record Initiating and pod 0 untouched: resume with initCluster.
func TestInitiatingResumes(t *testing.T) {
	f := NewFake(3)
	f.Rec = &Record{Phase: PhaseInitiating, Initiator: "kdb-0.kingres-hl.db.svc"}
	if err := f.NewFormer(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertFormed(t, f, 3)
}

// The status was deleted after the formation: adopt, no second initCluster (T5).
func TestAdoptsAFormedClusterWithoutARecord(t *testing.T) {
	f := NewFake(3)
	if err := f.NewFormer(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.Rec = nil
	n := f.Calls["initCluster"]
	if err := f.NewFormer(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.Calls["initCluster"] != n {
		t.Errorf("a second initCluster")
	}
	if f.Rec == nil || f.Rec.Phase != PhaseComplete || f.Rec.ClusterID != "cluster-1" {
		t.Errorf("the record was not rebuilt: %+v", f.Rec)
	}
}

// A scale-up: the new pod is added, the others are left alone.
func TestScaleUpAddsOnlyTheNewPod(t *testing.T) {
	f := NewFake(4)
	// Three servers were formed earlier; pod 3 is new.
	three := f.NewFormer(3)
	if err := three.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := f.NewFormer(4).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.Calls["initCluster"] != 1 || f.Calls["addServer"] != 3 || len(f.Members) != 3 {
		t.Errorf("calls %v members %v", f.Calls, f.Members)
	}
}

// Th13 and T19a: a pod that the StatefulSet does not own gets nothing.
func TestPodNotOwnedByTheStatefulSet(t *testing.T) {
	f := NewFake(3)
	f.Owner["kdb-2"] = "someone-else"
	err := f.NewFormer(3).Run(context.Background())
	if !errors.Is(err, ErrNotOwned) {
		t.Fatalf("%v", err)
	}
	if f.Calls["initCluster"] != 0 || f.Calls["addServer"] != 0 {
		t.Errorf("something was done: %v", f.Calls)
	}
}

// T19a: the two pins differ, or one is missing: nothing is sent to the new server.
func TestPinMismatch(t *testing.T) {
	cases := map[string]func(*Fake){
		"the log says another pin": func(f *Fake) {
			f.Logs["kdb-1"] = strings.Replace(f.Logs["kdb-1"], pin1, pin2, 1)
		},
		"no line in the log": func(f *Fake) { f.Logs["kdb-1"] = `{"msg":"starting"}` + "\n" },
		"only the second message": func(f *Fake) {
			f.Logs["kdb-1"] = fmt.Sprintf("{\"msg\":\"bootstrap certificate of the internal API\",\"sha256\":%q}\n", pin1)
		},
		"REST gives none":    func(f *Fake) { f.Pins["kdb-1.kingres-hl.db.svc"] = "" },
		"REST gives garbage": func(f *Fake) { f.Pins["kdb-1.kingres-hl.db.svc"] = "xyz" },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			f := NewFake(3)
			// The log matches the REST pin by default; break one side.
			mut(f)
			err := f.NewFormer(3).Run(context.Background())
			if !errors.Is(err, ErrPinMismatch) {
				t.Fatalf("%v", err)
			}
			if f.Calls["addServer"] != 0 {
				t.Errorf("addServer was called although the pins disagree")
			}
			if f.State["kdb-1.kingres-hl.db.svc"] != "uninitialized" {
				t.Errorf("server 1 was changed")
			}
		})
	}
}

func TestIdentityConflict(t *testing.T) {
	f := NewFake(3)
	f.State["kdb-0.kingres-hl.db.svc"], f.ClusterID["kdb-0.kingres-hl.db.svc"] = "clustered", "a"
	f.State["kdb-1.kingres-hl.db.svc"], f.ClusterID["kdb-1.kingres-hl.db.svc"] = "clustered", "b"
	if err := f.NewFormer(3).Run(context.Background()); !errors.Is(err, ErrIdentityConflict) {
		t.Fatalf("%v", err)
	}
	f = NewFake(3)
	f.State["kdb-1.kingres-hl.db.svc"] = "standalone"
	if err := f.NewFormer(3).Run(context.Background()); !errors.Is(err, ErrIdentityConflict) {
		t.Fatalf("standalone: %v", err)
	}
	if f.Calls["initCluster"]+f.Calls["addServer"] != 0 {
		t.Errorf("something was changed")
	}
}

// An empty pod whose id is still in the catalog is a lost volume: not added twice.
func TestServerLost(t *testing.T) {
	f := NewFake(3)
	if err := f.NewFormer(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.State["kdb-2.kingres-hl.db.svc"] = "uninitialized"
	f.Tokens["kdb-2.kingres-hl.db.svc"] = SetupToken(fkey, "kdb-2.kingres-hl.db.svc")
	n := f.Calls["addServer"]
	err := f.NewFormer(3).Run(context.Background())
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "ServerLost") {
		t.Fatalf("%v", err)
	}
	if f.Calls["addServer"] != n {
		t.Errorf("a lost server was added again")
	}
}

func TestSetupFailsThenRetries(t *testing.T) {
	f := NewFake(1)
	fm := f.NewFormer(1)
	// The first task fails: the node stays uninitialized with a failed task.
	f.InitErr = []error{nil}
	f.Tasks["kdb-0.kingres-hl.db.svc"] = &SetupTask{State: "failed", Error: "disk"}
	if err := fm.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.Calls["initCluster"] != 1 {
		t.Errorf("initCluster %d", f.Calls["initCluster"])
	}
}

func TestSetupGivesUp(t *testing.T) {
	f := NewFake(1)
	fm := f.NewFormer(1)
	fm.SetupRetries = 2
	id := "kdb-0.kingres-hl.db.svc"
	f.Tasks[id] = &SetupTask{State: "failed", Error: "disk full"}
	// Every InitCluster succeeds but the task is made to fail at once.
	fm.REST = &failingSetup{Fake: f}
	err := fm.Run(context.Background())
	if !errors.Is(err, ErrFormationFailed) || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("%v", err)
	}
}

type failingSetup struct{ *Fake }

func (s *failingSetup) InitCluster(ctx context.Context, id, token string, r InitRequest) error {
	s.Calls["initCluster"]++
	s.Tasks[id] = &SetupTask{State: "failed", Error: "disk full"}
	return nil
}

// initial.networkRules reach the setup request of the first server, once, and nothing else is sent with them.
func TestNetworkRulesGoToTheSetupRequest(t *testing.T) {
	f := NewFake(3)
	fm := f.NewFormer(3)
	fm.Cfg.Initial.NetworkRules = []NetworkRule{{Source: "10.244.0.0/16", Description: "pods"}}
	if err := fm.Run(context.Background()); err != nil {
		t.Fatalf("%v", err)
	}
	if f.Calls["initCluster"] != 1 || len(f.InitRules) != 1 || f.InitRules[0].Source != "10.244.0.0/16" || f.InitRules[0].Description != "pods" {
		t.Errorf("the rules did not reach initCluster: %d calls, %+v", f.Calls["initCluster"], f.InitRules)
	}
}

// Without rules the setup request carries none (the default rules only).
func TestNoNetworkRulesNoneInTheSetupRequest(t *testing.T) {
	f := NewFake(1)
	if err := f.NewFormer(1).Run(context.Background()); err != nil {
		t.Fatalf("%v", err)
	}
	if len(f.InitRules) != 0 {
		t.Errorf("rules were sent: %+v", f.InitRules)
	}
}

func TestShortFormationKeyIsRefused(t *testing.T) {
	f := NewFake(3)
	f.Secrets["kdb-formation"]["key"] = []byte("short")
	if err := f.NewFormer(3).Run(context.Background()); err == nil {
		t.Fatal("a short key was accepted")
	}
	if f.Calls["initCluster"] != 0 {
		t.Errorf("initCluster was called")
	}
}

func TestSecretsAreNeverLogged(t *testing.T) {
	f := NewFake(3)
	var logged []string
	fm := f.NewFormer(3)
	fm.Log = func(format string, a ...any) { logged = append(logged, fmt.Sprintf(format, a...)) }
	if err := fm.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(logged, "\n")
	for _, secret := range []string{fkey, "a-good-password-1", "operator-password-1", SetupToken(fkey, "kdb-1.kingres-hl.db.svc")} {
		if strings.Contains(all, secret) {
			t.Errorf("a secret is in the log")
		}
	}
}

func TestPinFromLog(t *testing.T) {
	good := pin1
	cases := []struct{ name, log, want string }{
		{"the first message", fmt.Sprintf("noise\n{\"msg\":\"internal API bootstrap certificate\",\"sha256\":%q}\n", good), good},
		{"upper case and colons", fmt.Sprintf("{\"msg\":\"internal API bootstrap certificate\",\"sha256\":%q}\n", strings.ToUpper(good[:2])+":"+good[2:]), good},
		{"the second message is ignored", fmt.Sprintf("{\"msg\":\"bootstrap certificate of the internal API\",\"sha256\":%q}\n", good), ""},
		{"the first one wins", fmt.Sprintf("{\"msg\":\"internal API bootstrap certificate\",\"sha256\":%q}\n{\"msg\":\"internal API bootstrap certificate\",\"sha256\":%q}\n", good, pin2), good},
		{"not 64 hex", `{"msg":"internal API bootstrap certificate","sha256":"abc"}`, ""},
		{"not json", "internal API bootstrap certificate sha256=" + good, ""},
		{"empty", "", ""},
	}
	for _, c := range cases {
		if got := PinFromLog(c.log); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// runKillable runs the formation and turns the panic of a kill into an error.
func runKillable(fm *Former) (err error) {
	defer func() {
		if r := recover(); r != nil {
			e, ok := r.(error)
			if !ok || !errors.Is(e, errKilled) {
				panic(r)
			}
			err = e
		}
	}()
	return fm.Run(context.Background())
}

// The operator's account is made with its cluster role in the call that makes it: kingresd on
// PostgreSQL 16 and later refuses to give a cluster role to a role made a moment before (found on
// a cluster; the fake refuses it too).
func TestOperatorAccountIsMadeWithItsClusterRoleInOneCall(t *testing.T) {
	f := NewFake(3)
	if err := f.NewFormer(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !f.RoleHasCluster[OperatorUser] {
		t.Errorf("the account was made without its cluster role")
	}
	if f.Calls["setRoles"] != 0 {
		t.Errorf("setRoleClusterRoles was called %d times for a new account", f.Calls["setRoles"])
	}
}

// A join that is under way (the task of an earlier pass did not end in time) is waited for: the
// server serves its new certificate meanwhile, so the pins differ, and that is no PinMismatch.
func TestAJoinUnderWayIsWaitedForAndIsNoPinMismatch(t *testing.T) {
	f := NewFake(4)
	if err := f.NewFormer(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	id1 := "kdb-3.kingres-hl.db.svc"
	f.Pins[id1] = pin2 // the REST side serves another certificate than the log says
	f.Tasks[id1] = &SetupTask{State: "running"}
	f.JoinStays = map[string]bool{id1: true}
	adds := f.Calls["addServer"]
	err := f.NewFormer(4).Run(context.Background())
	if !errors.Is(err, ErrNotReady) || errors.Is(err, ErrPinMismatch) {
		t.Fatalf("%v", err)
	}
	if f.Calls["addServer"] != adds {
		t.Errorf("addServer was called again for a server that is joining")
	}
	// A failed task is not waited for: the pins are compared again.
	f.Tasks[id1] = &SetupTask{State: "failed"}
	if err := f.NewFormer(4).Run(context.Background()); !errors.Is(err, ErrPinMismatch) {
		t.Errorf("a failed task: %v", err)
	}
}

// A pod that is being deleted (the old pod of a server that was removed, still terminating when a
// scale-up asks for the same name) is waited for: its log and its certificate are of the process
// that goes away (found on kind: a PinMismatch right after a re-added server).
func TestATerminatingPodIsWaitedForAndNothingIsReadFromIt(t *testing.T) {
	f := NewFake(4)
	if err := f.NewFormer(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.Terminating = map[string]bool{"kdb-3": true}
	adds, states := f.Calls["addServer"], f.Calls["nodeState"]
	err := f.NewFormer(4).Run(context.Background())
	if !errors.Is(err, ErrNotReady) || errors.Is(err, ErrPinMismatch) {
		t.Fatalf("%v", err)
	}
	if f.Calls["addServer"] != adds {
		t.Errorf("a join was sent to a terminating pod")
	}
	_ = states
	delete(f.Terminating, "kdb-3")
	if err := f.NewFormer(4).Run(context.Background()); err != nil {
		t.Errorf("after the pod is gone: %v", err)
	}
}

// A pod that is only seconds old and whose two pins differ is waited for (the server may still be
// resetting itself: found on kind), and an older one is a PinMismatch. Nothing is sent either way.
func TestDifferingPinsOfAYoungPodAreWaitedFor(t *testing.T) {
	f := NewFake(4)
	if err := f.NewFormer(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.Pins["kdb-3.kingres-hl.db.svc"] = pin2
	adds := f.Calls["addServer"]
	f.PodAge = map[string]time.Duration{"kdb-3": 15 * time.Second}
	err := f.NewFormer(4).Run(context.Background())
	if !errors.Is(err, ErrNotReady) || errors.Is(err, ErrPinMismatch) {
		t.Fatalf("a young pod: %v", err)
	}
	f.PodAge["kdb-3"] = PinGrace + time.Second
	if err := f.NewFormer(4).Run(context.Background()); !errors.Is(err, ErrPinMismatch) {
		t.Fatalf("an old pod: %v", err)
	}
	if f.Calls["addServer"] != adds {
		t.Errorf("a join was sent although the pins differ")
	}
}
