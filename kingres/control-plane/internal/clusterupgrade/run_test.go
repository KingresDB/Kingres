// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clusterupgrade

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/helperclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The golden file holds the step list for the three servers of servers3. It is a compatibility contract: a leader of a newer release resumes a run that an older one
// started, so a name or the order must not change under the kind cluster.upgrade. A change that is wanted is a new kind (cluster.upgrade.v2) and a new file. To write
// the file for the first time: KINGRES_UPDATE_GOLDEN=1 go test ./internal/clusterupgrade.
func TestStepListIsFrozen(t *testing.T) {
	in := Input{Version: "0.3.0", Servers: servers3(), SysdbVersion: 61}
	got := strings.Join(StepNames(in), "\n") + "\n"
	const path = "testdata/steps.golden"
	if os.Getenv("KINGRES_UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != strings.ReplaceAll(string(want), "\r\n", "\n") {
		t.Fatalf("the step list changed; it is frozen (a change is a new kind).\n got:\n%s\nwant:\n%s", got, want)
	}
}

// The steps that the engine builds from the input are the names of StepNames, in the same order, for a cluster of one server and of many.
func TestTheDefinitionBuildsTheFrozenList(t *testing.T) {
	for _, n := range []int{1, 2, 3} {
		in := Input{Version: "0.3.0", Servers: servers3()[:n], SysdbVersion: 61}
		r := newRig(t, newFake(), func(i *Input) { *i = in })
		var got []string
		for _, s := range r.task.Steps {
			got = append(got, s.Name)
		}
		if strings.Join(got, "|") != strings.Join(StepNames(in), "|") {
			t.Errorf("%d servers:\n got %v\nwant %v", n, got, StepNames(in))
		}
		if len(got) != 1+n+2+2*n+7 {
			t.Errorf("%d servers: %d steps", n, len(got))
		}
	}
}

func TestAHappyRunDoesEveryStepInOrder(t *testing.T) {
	f := newFake("10.0.0.1", "10.0.0.2", "10.0.0.3")
	r := newRig(t, f, nil)
	got := r.run()
	if got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	// The order of the calls that matter.
	order := []string{"Preflight", "RecordStart", "Verify 10.0.0.1", "Verify 10.0.0.2", "Verify 10.0.0.3", "RestorePoint", "RoutingOff", "MarkMixed 0.3.0", "Install 10.0.0.1",
		"Install 10.0.0.2", "Install 10.0.0.3", "Migrate", "UpdateExtensions", "RoutingBack", "Displaced", "FinalCheck", "ClearMixed", "CleanStore"}
	at := -1
	for _, want := range order {
		i := f.index(want)
		if i < 0 || i < at {
			t.Fatalf("%q is missing or out of order (index %d, after %d):\n%s", want, i, at, strings.Join(f.calls(), "\n"))
		}
		at = i
	}
	// MarkMixed is idempotent and is asked before every install that the run starts, so that a run that resumes at the second server still sets the state.
	if n := f.count("MarkMixed"); n != 3 {
		t.Errorf("the state was set to mixed %d times", n)
	}
	// Each install is followed by the wait of its own server before the next one is touched.
	for _, pair := range [][2]string{{"Install 10.0.0.1", "Install 10.0.0.2"}, {"Install 10.0.0.2", "Install 10.0.0.3"}} {
		mid := false
		calls := f.calls()
		for i := f.index(pair[0]); i < f.index(pair[1]); i++ {
			if calls[i] == "Observe "+strings.TrimPrefix(pair[0], "Install ") {
				mid = true
			}
		}
		if !mid {
			t.Errorf("%s was not waited for before %s", pair[0], pair[1])
		}
	}
	if f.count("Visibility") != 0 || f.count("RestorePrimaries") != 0 {
		t.Errorf("a step ran that had nothing to do: %v", f.calls())
	}
	skipped := map[string]bool{}
	for _, s := range got.Steps {
		if s.State == task.StepSkipped {
			skipped[s.Name] = true
		}
	}
	if !skipped[StepVisibility] || !skipped[StepPrimaries] || len(skipped) != 2 {
		t.Errorf("skipped steps: %v", skipped)
	}
	if f.mixed {
		t.Error("the state is still mixed")
	}
	if f.noInput != 0 {
		t.Errorf("%d steps ran with a context that does not carry the input of the run", f.noInput)
	}
	if !strings.HasPrefix(got.Mark, "committed:0.3.0") {
		t.Errorf("mark %q", got.Mark)
	}
}

func TestTheVisibilityAndPrimariesStepsRunWhenTheyHaveWork(t *testing.T) {
	f := newFake("10.0.0.1", "10.0.0.2", "10.0.0.3")
	f.display = true
	r := newRig(t, f, func(in *Input) { in.AcceptVisibilityGap = true })
	if got := r.run(); got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if f.count("Visibility") != 1 || f.count("RestorePrimaries") != 1 || f.count("RoutingOff gap=true") != 1 {
		t.Errorf("%v", f.calls())
	}
}

func TestABlockedPreflightEndsTheRunBeforeAnythingIsDone(t *testing.T) {
	f := newFake()
	f.checks = []Check{{ID: "P1", Status: CheckOK}, {ID: "P6", Status: CheckBlocked, Reason: "check_cluster() reports a problem in sales"}, {ID: "P9", Status: CheckBlocked, Reason: "group 2 has no synchronous standby"}}
	r := newRig(t, f, nil)
	got := r.run()
	if got.State != task.Failed || got.Error == nil || got.Error.Code != CodeBlocked {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	for _, want := range []string{"P6: check_cluster()", "P9: group 2"} {
		if !strings.Contains(got.Error.Message, want) {
			t.Errorf("the message does not say %q: %s", want, got.Error.Message)
		}
	}
	if c := f.calls(); len(c) != 1 {
		t.Errorf("something ran after the blocked preflight: %v", c)
	}
}

func TestAPreflightThatCannotRunFailsTheStepNotTheCluster(t *testing.T) {
	f := newFake()
	f.preErr = errors.New("the store is unreachable")
	r := newRig(t, f, nil)
	if got := r.run(); got.State != task.Failed || f.count("MarkMixed") != 0 {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
}

// A damaged file stops the run before the first install, with a code of its own, and is not retried.
func TestADamagedFileStopsBeforeAnythingIsInstalled(t *testing.T) {
	f := newFake()
	f.verifyErrs["10.0.0.2"] = []error{&HelperError{Server: "10.0.0.2", Code: CodeHash, Msg: "kingres-pg18 does not match the sums"}}
	r := newRig(t, f, nil)
	got := r.run()
	if got.State != task.Failed || got.Error.Code != CodeHashMismatch || got.Error.Step != StepReceive+"10.0.0.2" {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if f.count("Verify 10.0.0.2") != 1 || f.count("Install") != 0 || f.count("MarkMixed") != 0 || f.count("RestorePoint") != 0 {
		t.Errorf("%v", f.calls())
	}
}

// E_BUSY and E_TIMEOUT are waited out with a doubling delay, three tries, and then the run pauses; a resume asks again.
func TestABusyHelperIsWaitedForThenThePauseResumes(t *testing.T) {
	f := newFake()
	busy := &HelperError{Server: "10.0.0.1", Code: CodeBusy, Msg: "another request copies"}
	f.verifyErrs["10.0.0.1"] = []error{busy, busy}
	r := newRig(t, f, nil)
	if got := r.run(); got.State != task.Done {
		t.Fatalf("two busy answers then ok: %s %+v", got.State, got.Error)
	}
	if got := r.clk.sleeps[:2]; got[0] != 10*time.Second || got[1] != 20*time.Second {
		t.Errorf("the delays are %v", got)
	}

	f = newFake()
	slow := &HelperError{Server: "10.0.0.1", Code: CodeTimeout, Msg: "a copy took longer than its deadline"}
	f.verifyErrs["10.0.0.1"] = []error{slow, slow, slow}
	r = newRig(t, f, nil)
	got := r.run()
	if got.State != task.Paused || !strings.Contains(got.Detail, "too slow to copy") || !strings.Contains(got.Detail, "after 3 tries") {
		t.Fatalf("%s %q", got.State, got.Detail)
	}
	if f.count("Verify 10.0.0.1") != 3 || f.count("Verify 10.0.0.2") != 0 {
		t.Errorf("%v", f.calls())
	}
	r.resume()
	if got := r.run(); got.State != task.Done {
		t.Fatalf("after the resume: %s %+v", got.State, got.Error)
	}
	if f.count("Preflight") != 1 {
		t.Errorf("the preflight ran again after the resume: %d", f.count("Preflight"))
	}
}

func TestARefusalThatTheOperatorFixesPausesTheRun(t *testing.T) {
	f := newFake()
	f.verifyErrs["10.0.0.3"] = []error{&HelperError{Server: "10.0.0.3", Code: CodeSpace, Msg: "not enough space in /opt"}}
	r := newRig(t, f, nil)
	got := r.run()
	if got.State != task.Paused || !strings.Contains(got.Detail, "E_SPACE") || !strings.Contains(got.Detail, "then resume") {
		t.Fatalf("%s %q", got.State, got.Detail)
	}
	r.resume()
	if got := r.run(); got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
}

func TestAnyOtherRefusalEndsTheRun(t *testing.T) {
	f := newFake()
	f.installErr["10.0.0.1"] = []error{&HelperError{Server: "10.0.0.1", Code: "E_PLATFORM", Msg: "the files are for another platform"}}
	r := newRig(t, f, nil)
	got := r.run()
	if got.State != task.Failed || got.Error.Code != CodeInstallFailed || !strings.Contains(got.Error.Message, "E_PLATFORM") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
}

// The leader's own install restarts the kingresd that asks: the call breaks, the helper goes on, and the step reads the state of its key.
func TestAnInstallThatBreaksTheCallIsFollowedThroughItsStatus(t *testing.T) {
	f := newFake()
	f.breaksOnInstall["10.0.0.3"] = true
	r := newRig(t, f, nil)
	if got := r.run(); got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if f.count("Install 10.0.0.3") != 1 {
		t.Errorf("the install ran %d times", f.count("Install 10.0.0.3"))
	}
}

// An install that the helper still runs is waited for, and an install that it already did is not asked for again: the case of a new leader.
func TestANewLeaderAsksTheHelperBeforeItInstalls(t *testing.T) {
	f := newFake()
	r := newRig(t, f, nil)
	// Server 1 was installed by the leader before; server 2 is still being installed.
	f.state[RequestKey(r.task.ID, 0, "10.0.0.1")] = InstallDone
	f.state[RequestKey(r.task.ID, 1, "10.0.0.2")] = InstallRunning
	f.flipAfter = map[string]int{RequestKey(r.task.ID, 1, "10.0.0.2"): 3}
	got := r.run()
	if got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if f.count("Install 10.0.0.1") != 0 || f.count("Install 10.0.0.2") != 0 || f.count("Install 10.0.0.3") != 1 {
		t.Errorf("installs: %v", f.calls())
	}
	if f.index("MarkMixed") > f.index("Install 10.0.0.3") || f.index("MarkMixed") < 0 {
		t.Errorf("the state must be mixed before the first install that this run does: %v", f.calls())
	}
}

func TestAnInterruptedInstallPausesWithTheInstruction(t *testing.T) {
	f := newFake()
	r := newRig(t, f, nil)
	f.state[RequestKey(r.task.ID, 1, "10.0.0.2")] = InstallInterrupted
	got := r.run()
	if got.State != task.Paused || !strings.Contains(got.Detail, "kingres-upgrade-helper recover") || !strings.Contains(got.Detail, "10.0.0.2") {
		t.Fatalf("%s %q", got.State, got.Detail)
	}
	if f.count("Install 10.0.0.2") != 0 || f.count("Install 10.0.0.3") != 0 {
		t.Errorf("%v", f.calls())
	}
	f.state[RequestKey(r.task.ID, 1, "10.0.0.2")] = InstallDone
	r.resume()
	if got := r.run(); got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if f.count("Install 10.0.0.1") != 1 {
		t.Errorf("a step that was done ran again: %v", f.calls())
	}
}

func TestAFailedInstallEndsTheRun(t *testing.T) {
	f := newFake()
	f.installEnd["10.0.0.2"] = InstallFailed
	r := newRig(t, f, nil)
	got := r.run()
	if got.State != task.Failed || got.Error.Code != CodeInstallFailed || got.Error.Step != StepInstall+"10.0.0.2" {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if f.count("Migrate") != 0 || f.count("UpdateExtensions") != 0 {
		t.Errorf("%v", f.calls())
	}
}

// A server that was stopped on purpose (the service-stop mark of release 0.2.0) is not started and not upgraded: the run pauses before the install and after it.
func TestAServerStoppedOnPurposeIsNeverStartedOrUpgraded(t *testing.T) {
	f := newFake()
	f.health["10.0.0.2"] = []Health{{StoppedOnPurpose: true, Detail: "stopped by an operator"}, ready()}
	r := newRig(t, f, nil)
	got := r.run()
	if got.State != task.Paused || !strings.Contains(got.Detail, "stopped on purpose") || !strings.Contains(got.Detail, "10.0.0.2") {
		t.Fatalf("%s %q", got.State, got.Detail)
	}
	if f.count("Install 10.0.0.2") != 0 {
		t.Errorf("a server that is stopped on purpose was installed: %v", f.calls())
	}
	r.resume()
	if got := r.run(); got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}

	// The same after the install: the wait never starts an instance, it pauses.
	f = newFake()
	f.health["10.0.0.1"] = []Health{ready(), {StoppedOnPurpose: true}, ready()}
	r = newRig(t, f, nil)
	got = r.run()
	if got.State != task.Paused || got.Error != nil || !strings.Contains(got.Detail, "stopped on purpose") {
		t.Fatalf("%s %q", got.State, got.Detail)
	}
	if f.count("Install 10.0.0.2") != 0 {
		t.Errorf("the next server was touched: %v", f.calls())
	}
}

// The next server is not touched until the first is back as the design requires; a server that does not come back pauses the run.
func TestAServerThatDoesNotComeBackPausesTheRun(t *testing.T) {
	f := newFake()
	notYet := Health{Reachable: true, InstancesRunning: true, VersionIsTarget: true, StandbysInSync: false, LeasesHeld: true, Detail: "the standby of group 2 is streaming but not in synchronous_standby_names"}
	f.health["10.0.0.1"] = []Health{ready(), notYet} // ready for the check before the install, then not
	r := newRig(t, f, nil)
	got := r.run()
	if got.State != task.Paused || !strings.Contains(got.Detail, "did not come back") || !strings.Contains(got.Detail, "synchronous_standby_names") {
		t.Fatalf("%s %q", got.State, got.Detail)
	}
	if f.count("Install 10.0.0.2") != 0 {
		t.Errorf("the next server was touched: %v", f.calls())
	}
	var waited time.Duration
	for _, d := range r.clk.sleeps {
		waited += d
	}
	if waited < 15*time.Minute {
		t.Errorf("the run waited only %v", waited)
	}
	f.health["10.0.0.1"] = []Health{ready()}
	r.resume()
	if got := r.run(); got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if f.count("Install 10.0.0.1") != 1 {
		t.Errorf("the install of the first server ran again: %v", f.calls())
	}
}

func TestTheMigrationMustReachTheSchemaTheReleaseNeeds(t *testing.T) {
	f := newFake()
	f.sysdb = 60
	r := newRig(t, f, nil)
	got := r.run()
	if got.State != task.Failed || got.Error.Code != CodeSchemaMismatch || !strings.Contains(got.Error.Message, "60") || !strings.Contains(got.Error.Message, "61") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if f.count("UpdateExtensions") != 0 || got.Mark != "" {
		t.Errorf("the point of no return was passed: %q %v", got.Mark, f.calls())
	}
}

// After the first ALTER EXTENSION the task is committed: a failure pauses it (never fails it), the mark stays, and a resume goes on from the step.
func TestAFailureAfterThePointOfNoReturnPausesAndNeverFails(t *testing.T) {
	f := newFake()
	f.extErrs = []error{errors.New("ALTER EXTENSION kingres_shard UPDATE failed on server 10.0.0.2: lock timeout")}
	r := newRig(t, f, nil)
	got := r.run()
	if got.State != task.Paused || got.Error != nil || !strings.HasPrefix(got.Mark, "committed:") {
		t.Fatalf("%s %+v mark %q", got.State, got.Error, got.Mark)
	}
	for _, want := range []string{"point of no return", "lock timeout"} {
		if !strings.Contains(got.Detail, want) {
			t.Errorf("the detail does not say %q: %q", want, got.Detail)
		}
	}
	if f.count("RoutingBack") != 0 {
		t.Errorf("the routing settings were restored before the extensions were updated: %v", f.calls())
	}
	r.resume()
	got = r.run()
	if got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if f.count("UpdateExtensions") != 2 || f.count("Install") != 3 || f.count("Migrate") != 1 {
		t.Errorf("a finished step ran again: %v", f.calls())
	}
}

// A final check that fails does not clear the state, and, past the point of no return, pauses the task.
func TestAFailedFinalCheckKeepsTheStateMixed(t *testing.T) {
	f := newFake()
	f.finalErr = errors.New("server 10.0.0.2 reports kingres_ledger 0.2.0")
	r := newRig(t, f, nil)
	got := r.run()
	if got.State != task.Paused || !strings.Contains(got.Detail, "kingres_ledger 0.2.0") {
		t.Fatalf("%s %q", got.State, got.Detail)
	}
	if f.count("ClearMixed") != 0 || f.count("CleanStore") != 0 || !f.mixed {
		t.Errorf("%v", f.calls())
	}
	f.finalErr = nil
	r.resume()
	if got := r.run(); got.State != task.Done || f.mixed {
		t.Fatalf("%s %+v mixed %v", got.State, got.Error, f.mixed)
	}
}

func TestCommittedReadsTheMark(t *testing.T) {
	for _, c := range []struct {
		mark string
		want bool
	}{{"", false}, {"committed:0.3.0", true}, {task.MarkUnreadable, true}, {"something else", false}} {
		if _, ok := committed(task.Task{Mark: c.mark}); ok != c.want {
			t.Errorf("mark %q: %v", c.mark, ok)
		}
	}
}

// A cancel before the point of no return ends the run and undoes nothing that the run did not own; after it the engine pauses the task instead.
func TestACancelBeforeThePointOfNoReturnEndsTheRun(t *testing.T) {
	f := newFake()
	r := newRig(t, f, func(in *Input) { in.Servers = servers3()[:2] })
	f.verifyErrs["10.0.0.1"] = []error{&HelperError{Server: "10.0.0.1", Code: CodeSpace, Msg: "no space"}}
	if got := r.run(); got.State != task.Paused {
		t.Fatalf("%s", got.State)
	}
	if err := r.eng.Cancel(r.ctx, r.task.ID); err != nil {
		t.Fatal(err)
	}
	if got := r.get(); got.State != task.Failed || got.Error == nil || got.Error.Code != task.CodeCanceled {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if f.count("MarkMixed") != 0 || f.count("Install") != 0 {
		t.Errorf("%v", f.calls())
	}
}

func TestACancelAfterThePointOfNoReturnPausesWithTheNote(t *testing.T) {
	f := newFake()
	f.extErrs = []error{errors.New("boom")}
	r := newRig(t, f, nil)
	if got := r.run(); got.State != task.Paused {
		t.Fatalf("%s", got.State)
	}
	if err := r.eng.Cancel(r.ctx, r.task.ID); err != nil {
		t.Fatal(err)
	}
	got := r.get()
	if got.State != task.Failed || got.Error == nil || !strings.Contains(got.Error.Message, "Nothing was undone") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if f.count("RoutingBack") != 0 || f.count("ClearMixed") != 0 {
		t.Errorf("an abandoned run changed the cluster: %v", f.calls())
	}
}

var requestKeyRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._+-]{7,95}$`)

// The key is what the helper accepts for every kind of server id, is the same for the same input and differs by position.
func TestRequestKeysFitTheHelper(t *testing.T) {
	ids := []string{"10.0.0.11", "fe80::1%eth0", "DB-1.Example.COM", "a", strings.Repeat("x", 200), "::1", "é.example"}
	seen := map[string]string{}
	for pos, id := range ids {
		k := RequestKey(41, pos, id)
		if !requestKeyRE.MatchString(k) {
			t.Errorf("%q gives %q, which the helper refuses", id, k)
		}
		if k != RequestKey(41, pos, id) {
			t.Errorf("%q is not stable", id)
		}
		if other, dup := seen[k]; dup {
			t.Errorf("%q and %q give the same key %q", id, other, k)
		}
		seen[k] = id
	}
	if RequestKey(41, 0, "10.0.0.1") == RequestKey(42, 0, "10.0.0.1") || RequestKey(41, 0, "::1") == RequestKey(41, 1, "::1") {
		t.Error("the key does not depend on the task and the position")
	}
}

func TestOrderServers(t *testing.T) {
	s := []Server{{ID: "10.0.0.9"}, {ID: "10.0.0.2"}, {ID: "10.0.0.5"}, {ID: "10.0.0.1"}}
	ids := func(l []Server) string {
		var out []string
		for _, x := range l {
			out = append(out, x.ID)
		}
		return strings.Join(out, " ")
	}
	if got := ids(OrderServers(s, "10.0.0.2")); got != "10.0.0.1 10.0.0.5 10.0.0.9 10.0.0.2" {
		t.Errorf("the leader's server is last: %s", got)
	}
	if got := ids(OrderServers(s, "10.0.0.99")); got != "10.0.0.1 10.0.0.2 10.0.0.5 10.0.0.9" {
		t.Errorf("an unknown leader: %s", got)
	}
	if ids(s) != "10.0.0.9 10.0.0.2 10.0.0.5 10.0.0.1" {
		t.Error("the input was changed")
	}
}

func TestTheInputIsValidated(t *testing.T) {
	good := func() Input { return Input{Version: "0.3.0", Servers: servers3(), SysdbVersion: 61} }
	if err := good().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*Input){
		"version is text":      func(i *Input) { i.Version = "latest" },
		"version has a suffix": func(i *Input) { i.Version = "0.3.0-rc1" },
		"leading zero":         func(i *Input) { i.Version = "0.03.0" },
		"no servers":           func(i *Input) { i.Servers = nil },
		"too many servers":     func(i *Input) { i.Servers = make([]Server, MaxServers+1) },
		"empty id":             func(i *Input) { i.Servers[0].ID = "" },
		"id with a newline":    func(i *Input) { i.Servers[0].ID = "a\nb" },
		"id twice":             func(i *Input) { i.Servers[1].ID = i.Servers[0].ID },
		"no files":             func(i *Input) { i.Servers[0].Files = nil },
		"nine files":           func(i *Input) { i.Servers[0].Files = make([]string, 9) },
		"no platform":          func(i *Input) { i.Servers[2].Platform = "" },
		"negative schema":      func(i *Input) { i.SysdbVersion = -1 },
	} {
		in := good()
		mod(&in)
		if err := in.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A task whose input cannot be built is not a task.
	r := newRig(t, newFake(), nil)
	if _, err := r.eng.Submit(r.ctx, Kind, task.Subject{Type: SubjectType, ID: SubjectID}, Input{Version: "x"}, "u"); err == nil {
		t.Error("an invalid input was submitted")
	}
}

// A failover that moved the leader onto a server that is installed before the others pauses the run once, with the reason, and goes on after a resume.
func TestTheLeaderOnAnEarlyServerPausesOnce(t *testing.T) {
	f := newFake("10.0.0.1", "10.0.0.2", "10.0.0.3")
	f.leader = "10.0.0.2"
	r := newRig(t, f, nil)
	got := r.run()
	if got.State != task.Paused || !strings.Contains(got.Detail, "manager leader") || !strings.Contains(got.Detail, "10.0.0.2") {
		t.Fatalf("%s %q", got.State, got.Detail)
	}
	if f.count("Install 10.0.0.1") != 1 || f.count("Install 10.0.0.2") != 0 {
		t.Errorf("%v", f.calls())
	}
	r.resume()
	if got := r.run(); got.State != task.Done {
		t.Fatalf("%s %+v %q", got.State, got.Error, got.Detail)
	}
	if f.count("Install 10.0.0.2") != 1 {
		t.Errorf("%v", f.calls())
	}
}

// The leader on the last server (the normal case) and a leader that is on no server of the run never pause.
func TestTheLeaderOnTheLastServerDoesNotPause(t *testing.T) {
	for _, leader := range []string{"10.0.0.3", "10.9.9.9", ""} {
		f := newFake("10.0.0.1", "10.0.0.2", "10.0.0.3")
		f.leader = leader
		if got := newRig(t, f, nil).run(); got.State != task.Done {
			t.Errorf("leader %q: %s %+v", leader, got.State, got.Error)
		}
	}
}

// A request to pause is honoured at the next step boundary, once: the run pauses before the next step, the request is forgotten, a resume goes on, and the steps that were
// done do not run again.
func TestAPauseRequestStopsTheRunAtAStepBoundary(t *testing.T) {
	f := newFake("10.0.0.1", "10.0.0.2", "10.0.0.3")
	f.pause = true
	r := newRig(t, f, nil)
	got := r.run()
	if got.State != task.Paused || !strings.Contains(got.Detail, "request of an administrator") || !strings.Contains(got.Detail, StepPreflight) {
		t.Fatalf("%s %q", got.State, got.Detail)
	}
	if f.count("Preflight") != 0 || f.pause {
		t.Errorf("the request was not consumed before the step: %v", f.calls())
	}
	r.resume()
	if got := r.run(); got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if f.count("Preflight") != 1 || f.count("Install 10.0.0.1") != 1 {
		t.Errorf("%v", f.calls())
	}
}

// M2 of the review: a mark that cannot be read is not "not stopped". A server whose kingresd does not answer (the state of a server whose service the operator stopped) is
// not installed: the run pauses with the reason and nothing is changed.
func TestAServerThatCannotBeReadIsNotInstalled(t *testing.T) {
	for name, set := range map[string]func(f *fake){
		"an error":      func(f *fake) { f.observeErr = map[string]error{"10.0.0.2": errors.New("connection refused")} },
		"not reachable": func(f *fake) { f.health["10.0.0.2"] = []Health{{Reachable: false}} },
	} {
		f := newFake("10.0.0.1", "10.0.0.2", "10.0.0.3")
		set(f)
		r := newRig(t, f, nil)
		got := r.run()
		if got.State != task.Paused || !strings.Contains(got.Detail, "10.0.0.2") || !strings.Contains(got.Detail, "Nothing was installed") {
			t.Fatalf("%s: %s %q", name, got.State, got.Detail)
		}
		if f.count("Install 10.0.0.2") != 0 || f.count("Install 10.0.0.3") != 0 {
			t.Errorf("%s: a server that cannot be read was installed: %v", name, f.calls())
		}
	}
}

// L8 of the review: the pause for a leader that moved is decided by the mark of the task: a later pause or a message that replaces the detail does not bring it back, and
// a resume that goes on to the next server is not stopped for the one before.
func TestTheLeaderPauseIsOnceEvenWhenTheDetailChanges(t *testing.T) {
	f := newFake("10.0.0.1", "10.0.0.2", "10.0.0.3")
	f.leader = "10.0.0.2"
	// the server before it does not come back at the first look: a pause with another detail comes first
	r := newRig(t, f, nil)
	if got := r.run(); got.State != task.Paused || !strings.Contains(got.Detail, "manager leader") {
		t.Fatalf("%s %q", got.State, got.Detail)
	}
	if got := r.get(); got.Mark != "leader-ok:1" {
		t.Errorf("mark %q", got.Mark)
	}
	f.health["10.0.0.2"] = []Health{{Reachable: true, InstancesRunning: true, VersionIsTarget: false, StandbysInSync: true, LeasesHeld: true, Detail: "still the old version"}, ready()}
	r.resume()
	got := r.run()
	// the wait for the leader's server pauses (a timeout) with another detail; a resume must not pause for the leader again
	if got.State == task.Paused && strings.Contains(got.Detail, "manager leader") {
		t.Fatalf("paused for the leader twice: %q", got.Detail)
	}
	for got.State == task.Paused {
		f.health["10.0.0.2"] = []Health{ready()}
		r.resume()
		got = r.run()
		if strings.Contains(got.Detail, "manager leader") {
			t.Fatalf("paused for the leader again: %q", got.Detail)
		}
	}
	if got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
}

// L7 of the review: a refusal in the type of the client of the helper is a refusal: an E_HASH ends the run with its own code, an E_BUSY is waited for.
func TestARefusalOfTheHelperClientIsARefusal(t *testing.T) {
	f := newFake()
	f.verifyErrs["10.0.0.1"] = []error{fmt.Errorf("asking the helper: %w", &helperclient.Error{Server: "10.0.0.1", Code: CodeHash, Message: "x"})}
	got := newRig(t, f, nil).run()
	if got.State != task.Failed || got.Error.Code != CodeHashMismatch {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	f = newFake()
	f.verifyErrs["10.0.0.1"] = []error{&helperclient.Error{Server: "10.0.0.1", Code: CodeBusy, Message: "copying"}}
	if got := newRig(t, f, nil).run(); got.State != task.Done {
		t.Fatalf("a busy helper of the client type: %s %+v", got.State, got.Error)
	}
}

// L9 of the review: a system database that cannot be migrated now is a wait, not the end of a cluster that is installed and mixed.
func TestAMigrationThatCannotRunPausesTheRun(t *testing.T) {
	f := newFake()
	f.migErr = errors.New("no primary for group 0")
	r := newRig(t, f, nil)
	got := r.run()
	if got.State != task.Paused || !strings.Contains(got.Detail, "no primary for group 0") || got.Mark != "" {
		t.Fatalf("%s %q mark %q", got.State, got.Detail, got.Mark)
	}
	f.migErr = nil
	r.resume()
	if got := r.run(); got.State != task.Done || f.count("Install 10.0.0.1") != 1 {
		t.Fatalf("%s %+v %v", got.State, got.Error, f.calls())
	}
}

// The hook that a test installs is called before every step, with the name of the step, in the order of the steps; without a hook nothing is called.
func TestTheStepHookIsCalledBeforeEveryStep(t *testing.T) {
	var seen []string
	StepHook = func(_ context.Context, step string) { seen = append(seen, step) }
	t.Cleanup(func() { StepHook = nil })
	r := newRig(t, newFake("10.0.0.1", "10.0.0.2", "10.0.0.3"), nil)
	if got := r.run(); got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	var want []string
	for _, s := range r.task.Steps {
		want = append(want, s.Name)
	}
	if strings.Join(seen, "|") != strings.Join(want, "|") {
		t.Errorf("hook calls:\n got %v\nwant %v", seen, want)
	}
}

// A cancel that arrives while the step of the first install is still asking the helper for the state of its key (before anything is installed) ends the run there: the step does
// not go on to mark the cluster mixed or to install, and the early steps are put back.
func TestACancelDuringTheStatusReadOfTheFirstInstallEndsTheRunBeforeTheInstall(t *testing.T) {
	f := newFake()
	r := newRig(t, f, func(in *Input) { in.Servers = servers3()[:2] })
	f.onStatus = func(Server) {
		if err := r.eng.Cancel(r.ctx, r.task.ID); err != nil {
			t.Error(err)
		}
	}
	got := r.run()
	if got.State != task.Failed || got.Error == nil || got.Error.Code != task.CodeCanceled {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if f.count("MarkMixed") != 0 || f.count("Install") != 0 {
		t.Errorf("the run installed after the cancel: %v", f.calls())
	}
}

// The standbys of a server that was failed over are rebuilt by the leader in minutes: a final check whose only finding is that waits, with the detail that says so, and the run
// ends done when they are ready; the state is cleared only then.
func TestTheFinalCheckWaitsForStandbysThatTheLeaderIsRebuilding(t *testing.T) {
	f := newFake()
	rebuilding := &StandbysRebuilding{Servers: []string{"10.0.0.2"}, Detail: "the final check found: 10.0.0.2 is not ready: the standbys of group(s) 1 are not ready"}
	f.finalErrs = []error{rebuilding, rebuilding, rebuilding}
	r := newRig(t, f, nil)
	got := r.run()
	if got.State != task.Done {
		t.Fatalf("%s %q %+v", got.State, got.Detail, got.Error)
	}
	if f.count("FinalCheck") != 4 || f.count("ClearMixed") != 1 {
		t.Errorf("the final check was made %d times: %v", f.count("FinalCheck"), f.calls())
	}
}

// Past the wait timeout the run pauses and names the action; a resume goes on.
func TestTheFinalCheckPausesWithTheActionWhenTheRebuildTakesTooLong(t *testing.T) {
	f := newFake()
	f.finalErr = &StandbysRebuilding{Servers: []string{"10.0.0.2"}, Detail: "the final check found: 10.0.0.2 is not ready: the standbys of group(s) 1 are not ready"}
	r := newRig(t, f, nil)
	got := r.run()
	for _, want := range []string{"10.0.0.2", "GET /replication/topology", "POST /standby/rebuild", "resume"} {
		if got.State != task.Paused || !strings.Contains(got.Detail, want) {
			t.Fatalf("%s %q: missing %q", got.State, got.Detail, want)
		}
	}
	var waited time.Duration
	for _, d := range r.clk.sleeps {
		waited += d
	}
	if waited < 15*time.Minute || f.count("ClearMixed") != 0 {
		t.Errorf("waited %v, calls %v", waited, f.calls())
	}
	f.finalErr = nil
	r.resume()
	if got := r.run(); got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
}

// Any other finding is not waited for: a mixed finding (a version below the target next to a standby that is being rebuilt) is an ordinary error and pauses at once.
func TestTheFinalCheckDoesNotWaitWhenSomethingElseIsWrong(t *testing.T) {
	f := newFake()
	f.finalErr = errors.New("the final check found: 10.0.0.1 is not ready: its kingresd runs 0.2.0; 10.0.0.2 is not ready: the standbys of group(s) 1 are not ready")
	r := newRig(t, f, nil)
	got := r.run()
	if got.State != task.Paused || !strings.Contains(got.Detail, "runs 0.2.0") {
		t.Fatalf("%s %q", got.State, got.Detail)
	}
	if f.count("FinalCheck") != 1 {
		t.Errorf("the final check was repeated %d times for a finding that does not go away by itself", f.count("FinalCheck"))
	}
}
