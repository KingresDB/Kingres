// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package mapgroup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover/journal"
)

// world models three servers: s1 ran the primary of the map group and the leader (it is dead), s2 (this server) and s3 host the
// standbys 10 and 11 of group 0 (nodes 4 and 5).
type world struct {
	lateRefusals              int
	mu                        sync.Mutex
	pulls                     int
	pullCheckpoint, pullState string
	pullErr                   error
	refusedErr                error                                                   // telling the old leader fails
	behind                    int                                                     // the callee answers standby_behind this many times before it promotes
	onPromote                 func()                                                  // runs inside the call that promotes (a test gives the bootstrap up there)
	resumeOldErr              error                                                   // the answer of the call that asks the old leader to end its hold
	onResumeOld               func()                                                  // runs inside the call that asks the old leader to end its hold
	onHolderLease             func() (failover.LeaseAnswer, error)                    // the answer of the holder lease call (a test gives the bootstrap up there)
	onFenceLease              func()                                                  // runs inside the fence lease call, after the adoption is made (a test gives the bootstrap up there, as an abandon does)
	onRelease                 func(ctx context.Context) (failover.LeaseAnswer, error) // the answer of the call that lets go of the lease (a test makes it fail, or answer that the lease is held)
	promoteErr                error                                                   // the callee refuses a promotion that carries a proof
	promoteReqs               []failover.PromoteRequest
	freezeErr                 error // FreezeLocal fails from the second call on (the agent was lost with a restart)
	freezes                   int
	log                       []string
	self                      string
	term                      int64
	primary                   string
	standbys                  []failover.StandbyRec
	pos                       map[string]failover.Position
	posErr                    map[string]error
	live                      map[string]string
	oldAlive                  bool
	promoted                  map[string]bool
	leaseHeld                 bool
	rebalance                 int
	taskID                    int64
	recorded                  int
	alerts                    []string
	cleared                   []string // kind|subject of the alerts that were ended
	facts                     failover.GroupFacts
	nodes                     []failover.Node
	noCA                      bool
	plannedPins               []*journal.Pin
	plannedDL                 [][]byte
	fenceRefusals             int   // the fence lease is refused this many times (the old leader still holds it)
	plannedErr                error // RecordPlanned answers this
	continueErr               error // Continue answers this
}

func newWorld() *world {
	return &world{
		self: "s2", term: 5, primary: "s1",
		standbys: []failover.StandbyRec{
			{ID: 10, Group: 0, Server: "s2", InstanceID: 100, Port: 5500, State: "ready", CatalogNode: 4},
			{ID: 11, Group: 0, Server: "s3", InstanceID: 100, Port: 5501, State: "ready", CatalogNode: 5},
		},
		pos: map[string]failover.Position{
			"s2": {Server: "s2", InRecovery: true, Timeline: 1, ReceiveLsn: "0/5000000", ReplayLsn: "0/5000000", SystemIdentifier: "9"},
			"s3": {Server: "s3", InRecovery: true, Timeline: 1, ReceiveLsn: "0/4000000", ReplayLsn: "0/4000000", SystemIdentifier: "9"},
		},
		posErr:   map[string]error{},
		live:     map[string]string{"s1": "dead", "s2": "live", "s3": "live"},
		promoted: map[string]bool{},
		facts:    failover.GroupFacts{SyncStreaming: true, LastKnownAge: time.Second, PrimaryPlanned: 1},
		nodes: []failover.Node{
			{ID: 1, Group: 0, Host: "s1", Port: 5400, Role: "primary"},
			{ID: 4, Group: 0, Host: "s2", Port: 5500, Role: "standby"},
			{ID: 5, Group: 0, Host: "s3", Port: 5501, Role: "standby"},
		},
	}
}

func (w *world) rec(f string, a ...any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.log = append(w.log, fmt.Sprintf(f, a...))
}

func (w *world) index(prefix string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i, l := range w.log {
		if strings.HasPrefix(l, prefix) {
			return i
		}
	}
	return -1
}

func (w *world) count(prefix string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, l := range w.log {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

type ports struct{ w *world }

func (p ports) Self() string { return p.w.self }
func (p ports) CatalogTerm(context.Context) (int64, string, error) {
	return p.w.term, p.w.primary, nil
}
func (p ports) Members(context.Context) ([]string, error) { return []string{"s1", "s2", "s3"}, nil }
func (p ports) Live(_ context.Context, s string) string   { return p.w.live[s] }
func (p ports) Standbys(context.Context) ([]failover.StandbyRec, error) {
	return append([]failover.StandbyRec(nil), p.w.standbys...), nil
}
func (p ports) Facts(context.Context) (failover.GroupFacts, error) { return p.w.facts, nil }
func (p ports) Position(_ context.Context, s string) (failover.Position, error) {
	if err := p.w.posErr[s]; err != nil {
		return failover.Position{}, err
	}
	pos := p.w.pos[s]
	if p.w.promoted[s] {
		pos.InRecovery = false
	}
	return pos, nil
}
func (p ports) State(_ context.Context, s string) (failover.State, error) {
	if s == "s1" && !p.w.oldAlive {
		return failover.State{}, failover.ErrUnreachable
	}
	f := false
	return failover.State{Server: s, Instances: []failover.StateInstance{{ID: 1, Group: 0, Running: true, InRecovery: &f, Role: "primary"}}}, nil
}
func (p ports) Demote(_ context.Context, s string, r failover.DemoteRequest) (failover.DemoteAnswer, error) {
	p.w.rec("demote %s to=%s", s, r.TransferTo)
	return failover.DemoteAnswer{Stopped: true, Transferred: true}, nil
}
func (p ports) Lease(ctx context.Context, s string, r failover.LeaseRequest) (failover.LeaseAnswer, error) {
	switch {
	case r.TransferTo != "":
		p.w.rec("lease-transfer %s to %s", s, r.TransferTo)
		return failover.LeaseAnswer{Transferred: true, Holder: r.TransferTo}, nil
	default:
		p.w.rec("lease-%s %s", r.Role, s)
		if r.Role == failover.LeaseRelease && p.w.onRelease != nil {
			return p.w.onRelease(ctx)
		}
		if r.Role == failover.LeaseRelease {
			return failover.LeaseAnswer{}, nil
		}
		if r.Role == failover.LeaseFence && p.w.fenceRefusals > 0 {
			p.w.fenceRefusals--
			return failover.LeaseAnswer{Held: false, WaitMs: 9000, RefusedBy: map[string]string{"s2": "s1", "s3": "s1"}}, nil
		}
		if r.Role == failover.LeaseFence && p.w.onFenceLease != nil {
			p.w.onFenceLease()
		}
		if r.Role == failover.LeaseHolder && p.w.onHolderLease != nil {
			return p.w.onHolderLease()
		}
		return failover.LeaseAnswer{Held: true}, nil
	}
}
func (p ports) Promote(_ context.Context, s string, r failover.PromoteRequest) (failover.PromoteAnswer, error) {
	p.w.mu.Lock()
	p.w.mu.Unlock()
	if p.w.onPromote != nil {
		p.w.onPromote()
	}
	p.w.mu.Lock()
	p.w.promoteReqs = append(p.w.promoteReqs, r)
	if p.w.promoteErr != nil && r.Checkpoint != "" {
		p.w.mu.Unlock()
		return failover.PromoteAnswer{}, p.w.promoteErr
	}
	if p.w.behind > 0 && r.Checkpoint != "" {
		p.w.behind--
		p.w.mu.Unlock()
		return failover.PromoteAnswer{}, &failover.CallError{Status: 409, Code: "standby_behind", Message: "the standby is behind"}
	}
	already := p.w.promoted[s]
	p.w.promoted[s] = true
	p.w.mu.Unlock()
	if already {
		p.w.rec("promote-already %s", s)
		return failover.PromoteAnswer{Status: "already", Timeline: 2}, nil
	}
	p.w.rec("promote %s", s)
	return failover.PromoteAnswer{Status: "promoted", Timeline: 2, Lsn: "0/5000100"}, nil
}
func (p ports) FreezeLocal(context.Context, time.Duration) error {
	p.w.rec("freeze")
	p.w.mu.Lock()
	defer p.w.mu.Unlock()
	p.w.freezes++
	if p.w.freezes > 1 {
		return p.w.freezeErr
	}
	return nil
}
func (p ports) UnfreezeLocal(context.Context) error { p.w.rec("unfreeze-local"); return nil }
func (p ports) Continue(_ context.Context, s string, j journal.Journal) error {
	p.w.rec("continue %s id=%s", s, j.ID)
	return p.w.continueErr
}
func (p ports) Catalog() failover.Catalog { return fcat{p.w} }
func (p ports) PauseRebalance(context.Context) (int, error) {
	p.w.rec("pause-rebalance")
	return p.w.rebalance, nil
}
func (p ports) RecordTask(_ context.Context, j journal.Journal) (int64, error) {
	p.w.mu.Lock()
	defer p.w.mu.Unlock()
	p.w.recorded++
	p.w.taskID = 77
	p.w.log = append(p.w.log, "record-task")
	return p.w.taskID, nil
}
func (p ports) Audit(_ context.Context, action string, group int32, _ map[string]any) {
	p.w.rec("audit %s %d", action, group)
}
func (p ports) MoveSystem(context.Context) error             { p.w.rec("move-system"); return nil }
func (p ports) CheckAuthority(context.Context) (bool, error) { return !p.w.noCA, nil }
func (p ports) Alert(_ context.Context, kind, _, subject, _ string, raise bool) {
	if !raise {
		p.w.mu.Lock()
		p.w.cleared = append(p.w.cleared, kind+"|"+subject)
		p.w.mu.Unlock()
	}
	if raise {
		p.w.mu.Lock()
		p.w.alerts = append(p.w.alerts, kind)
		p.w.mu.Unlock()
	}
}

type fcat struct{ w *world }

func (c fcat) Databases(context.Context) ([]string, error) { return []string{failover.SystemDB}, nil }
func (c fcat) Nodes(context.Context, string) ([]failover.Node, error) {
	return append([]failover.Node(nil), c.w.nodes...), nil
}
func (c fcat) Status(context.Context, string) (int64, bool, error) { return c.w.term, false, nil }
func (c fcat) PromoteNode(_ context.Context, db string, id int32) (failover.PromoteResult, error) {
	c.w.rec("promote_node %s %d", db, id)
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	if c.w.primary != c.w.self {
		c.w.primary = c.w.self
		c.w.term++
	}
	return failover.PromoteResult{Status: "already", Term: c.w.term, Final: true}, nil
}
func (c fcat) RecoverPrepared(context.Context, string) error { return nil }
func (c fcat) CheckCluster(context.Context, string) ([]failover.Incident, error) {
	return nil, nil
}

func (w *world) runner(t *testing.T) (*Runner, *journal.Store) {
	t.Helper()
	js, err := journal.Open(tempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_000_000, 0)
	return &Runner{P: ports{w}, Journal: js,
		Now:           func() time.Time { return now },
		Sleep:         func(ctx context.Context, d time.Duration) error { now = now.Add(d); return ctx.Err() },
		PromoteNodeOp: failover.PromoteOptions{Pause: time.Millisecond}}, js
}

func req() Request { return Request{OldServer: "s1", Trigger: "manual", RequestedBy: "admin"} }

func TestTheMapGroupIsPromotedInTheOrderOfTheDesign(t *testing.T) {
	w := newWorld()
	r, js := w.runner(t)
	res, err := r.Run(context.Background(), req())
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.log, "\n"))
	}
	order := []string{"freeze", "lease-fence s2", "lease-holder s2", "promote s2", "promote_node kingres_system 4", "move-system", "pause-rebalance", "record-task"}
	last := -1
	for _, o := range order {
		i := w.index(o)
		if i < 0 || i < last {
			t.Fatalf("%q out of order (at %d, after %d):\n%s", o, i, last, strings.Join(w.log, "\n"))
		}
		last = i
	}
	if res.TaskID != 77 || js.Active() || !js.Gate() {
		t.Fatalf("result %+v active=%v", res, js.Active())
	}
	for _, s := range journal.Order {
		if !js.IsDone(s) {
			t.Errorf("step %q is not done", s)
		}
	}
}

// Retest of 0.5.1: a warning failoverBlocked that the bootstrap raised while it waited does not outlive the bootstrap that finished.
func TestAFinishedBootstrapEndsItsFailoverBlockedWarning(t *testing.T) {
	w := newWorld()
	r, _ := w.runner(t)
	if _, err := r.Run(context.Background(), req()); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.log, "\n"))
	}
	found := false
	for _, c := range w.cleared {
		found = found || c == "failoverBlocked|group:0"
	}
	if !found {
		t.Fatalf("failoverBlocked of group:0 was not ended: %v", w.cleared)
	}
}

// Every step is idempotent and survives the end of kingresd at any boundary: after a crash the journal is read and the work goes
// on without a second promotion and without a second task.
func TestTheBootstrapSurvivesACrashAtEveryStepBoundary(t *testing.T) {
	for _, step := range journal.Order {
		for _, where := range []string{"before", "after"} {
			point := step + ":" + where
			t.Run(point, func(t *testing.T) {
				w := newWorld()
				r, js := w.runner(t)
				crashed := false
				r.Fault = func(p string) error {
					if p == point && !crashed {
						crashed = true
						return errors.New("kingresd ended")
					}
					return nil
				}
				_, err := r.Run(context.Background(), req())
				if step == journal.StepDecide {
					// B1 has no function of its own: the journal is begun by Decide and nothing is done.
					if err != nil && !crashed {
						t.Fatal(err)
					}
				} else if err == nil {
					t.Fatalf("the crash at %s did not end the run", point)
				}
				if !js.Active() && !js.IsDone(journal.StepGateOpen) {
					t.Fatal("the journal is lost")
				}
				// a restart: the journal is read again from disk by a new store
				res, ok, err := r.Resume(context.Background())
				if crashed && !ok && !js.IsDone(journal.StepGateOpen) {
					t.Fatal("nothing to resume")
				}
				if err != nil {
					t.Fatalf("resume: %v\n%s", err, strings.Join(w.log, "\n"))
				}
				if w.count("promote ")+w.count("promote-already") < 1 {
					t.Fatalf("the standby was never promoted:\n%s", strings.Join(w.log, "\n"))
				}
				if w.count("promote s2") != 1 {
					t.Fatalf("promoted %d times:\n%s", w.count("promote s2"), strings.Join(w.log, "\n"))
				}
				if w.recorded != 1 {
					t.Fatalf("the task was recorded %d times", w.recorded)
				}
				_ = res
				if js.Active() {
					t.Fatalf("the gate is still closed:\n%s", strings.Join(w.log, "\n"))
				}
			})
		}
	}
}

func TestAnotherCandidateThatIsBetterGetsTheLeaseAndTheJournal(t *testing.T) {
	w := newWorld()
	w.pos["s3"] = failover.Position{Server: "s3", InRecovery: true, Timeline: 1, ReceiveLsn: "0/9000000", ReplayLsn: "0/9000000", SystemIdentifier: "9"}
	r, js := w.runner(t)
	res, err := r.Run(context.Background(), req())
	if err != nil {
		t.Fatal(err)
	}
	if res.HandedTo != "s3" {
		t.Fatalf("result %+v\n%s", res, strings.Join(w.log, "\n"))
	}
	if w.index("promote s2") >= 0 || w.index("lease-transfer s2 to s3") < 0 || w.index("continue s3") < 0 {
		t.Fatalf("hand-over:\n%s", strings.Join(w.log, "\n"))
	}
	if w.index("lease-transfer s2 to s3") > w.index("continue s3") {
		t.Fatal("the other candidate was told before it held the lease")
	}
	if p := func() *journal.Pin { j, _ := js.Current(); return j.Pin }(); p == nil || p.Server != "s3" {
		t.Fatalf("the pin of the journal: %+v", p)
	}
}

func TestAnInstanceThatIsOutOfRecoveryIsNotAdopted(t *testing.T) {
	w := newWorld()
	w.promoted["s3"] = true
	r, _ := w.runner(t)
	_, err := r.Run(context.Background(), req())
	var pe *failover.PauseError
	if !errors.As(err, &pe) {
		t.Fatalf("got %v", err)
	}
	if w.index("promote ") >= 0 || len(w.alerts) == 0 || w.alerts[0] != "failoverNeedsDecision" {
		t.Fatalf("log:\n%s\nalerts %v", strings.Join(w.log, "\n"), w.alerts)
	}
}

func TestAnUnreadableStandbyNeedsTheAcceptanceOfALoss(t *testing.T) {
	w := newWorld()
	w.posErr["s3"] = failover.ErrUnreachable
	r, _ := w.runner(t)
	_, err := r.Run(context.Background(), req())
	var pe *failover.PauseError
	if !errors.As(err, &pe) || w.index("promote ") >= 0 {
		t.Fatalf("got %v\n%s", err, strings.Join(w.log, "\n"))
	}
	// F4-01. The same request with the acceptance, repeated on the same runner and the same journal (the pause did not close it), goes
	// on: the decision of the operator is taken by the bootstrap in progress.
	rq := req()
	rq.AllowDataLoss = true
	if _, err := r.Run(context.Background(), rq); err != nil || w.index("promote s2") < 0 {
		t.Fatalf("with allowDataLoss: %v\n%s", err, strings.Join(w.log, "\n"))
	}
}

// F4-01 (the other direction). An automatic request that finds a journal begun by an operator does not change it, and an operator can take
// the acceptance back before anything is pinned.
func TestARepeatedRequestChangesTheAcceptanceOnlyWhenItIsManual(t *testing.T) {
	st, err := journal.Open(tempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	j, err := st.Begin("a", "s1", 4, "manual", "op", true)
	if err != nil || !j.AllowDataLoss {
		t.Fatalf("%+v %v", j, err)
	}
	if j, _ = st.Begin("b", "s1", 4, "automatic", "system", false); !j.AllowDataLoss || j.Trigger != "manual" || j.RequestedBy != "op" {
		t.Fatalf("an automatic request changed the journal of an operator: %+v", j)
	}
	if j, _ = st.Begin("c", "s1", 4, "manual", "op2", false); j.AllowDataLoss || j.RequestedBy != "op2" {
		t.Fatalf("the operator could not take the acceptance back: %+v", j)
	}
	if j, _ = st.Begin("d", "s1", 4, "manual", "op2", true); !j.AllowDataLoss || len(j.Events) != 2 {
		t.Fatalf("%+v", j)
	}
	if _, err := st.SetPin(journal.Pin{StandbyID: 1, Node: 1, Server: "s2"}); err != nil {
		t.Fatal(err)
	}
	if j, _ = st.Begin("e", "s1", 4, "manual", "op2", false); !j.AllowDataLoss {
		t.Fatalf("a pinned journal took a new acceptance: %+v", j)
	}
}

func TestDecideRefusals(t *testing.T) {
	cases := []struct {
		name string
		mod  func(w *world)
		req  Request
		code string
	}{
		{"the catalog names another primary", func(w *world) { w.primary = "s3" }, req(), "unprocessable"},
		{"this server is the old one", func(w *world) {}, Request{OldServer: "s2"}, "unprocessable"},
		{"no ready standby here", func(w *world) { w.standbys[0].State = "creating" }, req(), "no_replica_available"},
		{"no majority", func(w *world) { w.live["s3"] = "dead" }, req(), "quorum_unavailable"},
	}
	for _, c := range cases {
		w := newWorld()
		c.mod(w)
		if c.name == "this server is the old one" {
			w.primary = "s2"
		}
		r, js := w.runner(t)
		_, err := r.Run(context.Background(), c.req)
		var ref *Refusal
		if !errors.As(err, &ref) || ref.Code != c.code {
			t.Errorf("%s: %v", c.name, err)
		}
		if js.Active() {
			t.Errorf("%s: a refused request began a journal", c.name)
		}
	}
}

func TestAnOldServerThatAnswersIsNotAskedToDemoteAndTheRequestIsRefused(t *testing.T) {
	w := newWorld()
	w.oldAlive = true
	w.live["s1"] = "live"
	r, js := w.runner(t)
	_, err := r.Run(context.Background(), req())
	var ref *Refusal
	if !errors.As(err, &ref) || ref.Code != "unsupported_operation" || ref.Status != 422 {
		t.Fatalf("a manual request for a live old server: %v", err)
	}
	if js.Active() {
		t.Fatal("a refused request began a journal")
	}
	if w.count("demote") != 0 || w.count("lease-") != 0 {
		t.Fatalf("a call was made to the live old server or a lease was taken:\n%s", strings.Join(w.log, "\n"))
	}
}

// Without the key of the certificate authority on the new leader the product says so (the escrow is an open point of the design).
func TestANewLeaderWithoutTheKeyOfTheCertificateAuthorityRaisesAnAlert(t *testing.T) {
	w := newWorld()
	w.noCA = true
	r, _ := w.runner(t)
	if _, err := r.Run(context.Background(), req()); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range w.alerts {
		if a == AlertAuthority {
			found = true
		}
	}
	if !found {
		t.Fatalf("alerts %v", w.alerts)
	}
	w2 := newWorld()
	r2, _ := w2.runner(t)
	if _, err := r2.Run(context.Background(), req()); err != nil {
		t.Fatal(err)
	}
	for _, a := range w2.alerts {
		if a == AlertAuthority {
			t.Fatalf("an alert although the key is there: %v", w2.alerts)
		}
	}
}

// A step that finished is not run again after a crash, and a task that was recorded is not recorded twice.
func TestAFinishedStepIsNotRepeatedAfterACrash(t *testing.T) {
	for _, c := range []struct {
		point, marker string
		want          int
	}{
		// B2 asks once; each of the three steps after it up to the promotion asks again (the freeze is renewed, and redone after a restart); after the promotion it is lifted (issue 122)
		{journal.StepFreeze + ":after", "freeze", 4},
		{journal.StepCatalog + ":after", "promote_node", 1},
	} {
		w := newWorld()
		r, _ := w.runner(t)
		crashed := false
		r.Fault = func(p string) error {
			if p == c.point && !crashed {
				crashed = true
				return errors.New("kingresd ended")
			}
			return nil
		}
		if _, err := r.Run(context.Background(), req()); err == nil {
			t.Fatalf("%s: no crash", c.point)
		}
		if _, _, err := r.Resume(context.Background()); err != nil {
			t.Fatal(err)
		}
		if n := w.count(c.marker); n != c.want {
			t.Errorf("after a crash at %s the step with %q ran %d times, want %d", c.point, c.marker, n, c.want)
		}
	}
}

func TestARecordedTaskIsNotRecordedAgainAfterACrash(t *testing.T) {
	w := newWorld()
	r, _ := w.runner(t)
	crashed := false
	r.Fault = func(p string) error {
		if p == "B7 recorded" && !crashed {
			crashed = true
			return errors.New("kingresd ended")
		}
		return nil
	}
	if _, err := r.Run(context.Background(), req()); err == nil {
		t.Fatal("no crash")
	}
	if _, _, err := r.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.recorded != 1 {
		t.Fatalf("recorded %d times", w.recorded)
	}
}

// tempDir is a directory that is removed again until the machine lets go of it (an indexer on Windows holds a file for a moment); one that cannot be removed within a minute fails the test.
func tempDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "kg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Tried again until the machine lets go of the directory: a single try left an empty directory behind on Windows.
		var last error
		for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if last = os.RemoveAll(d); last == nil {
				return
			}
		}
		t.Errorf("the temporary directory cannot be removed: %v", last)
	})
	return d
}

// F4-05. An automatic start for an old server that this server hears is refused (conflict), and so is an operator's (unsupported_operation) until the live old leader is built.
func TestAnAutomaticStartForALiveOldServerIsRefused(t *testing.T) {
	w := newWorld()
	w.live["s1"] = "live"
	r, _ := w.runner(t)
	rq := req()
	rq.Trigger = "automatic"
	_, err := r.Decide(context.Background(), rq)
	var ref *Refusal
	if !errors.As(err, &ref) || ref.Code != "conflict" {
		t.Fatalf("an automatic start for a live server: %v", err)
	}
	_, err = r.Decide(context.Background(), req())
	if !errors.As(err, &ref) || ref.Code != "unsupported_operation" {
		t.Fatalf("a manual request for a live server is refused until it is built: %v", err)
	}
}

// The freeze is asked for again before every step after B2: when it cannot be had (the agent is gone), the bootstrap does not go on to
// the promotion without it.
func TestTheBootstrapDoesNotPromoteWithoutItsFreeze(t *testing.T) {
	w := newWorld()
	w.freezeErr = errors.New("the standby agent is not running")
	r, _ := w.runner(t)
	if _, err := r.Run(context.Background(), req()); err == nil {
		t.Fatal("the bootstrap went on without a freeze")
	}
	if w.count("promote ") != 0 {
		t.Fatalf("promoted without the freeze: %v", w.log)
	}
}

// The planned switchover of the map group, bootstrap side: the old leader is alive (its own task asked), the lease is won once it stops, the standby
// it chose is pinned, the promotion waits for the proof it delivers and carries it, and the bootstrap records no task (the task is the leader's).
func TestAPlannedSwitchoverOfTheMapGroupWaitsForTheProofAndRecordsNoTask(t *testing.T) {
	w := newWorld()
	w.live["s1"] = "live"
	r, js := w.runner(t)
	sleeps := 0
	base := r.Sleep
	r.Sleep = func(ctx context.Context, d time.Duration) error {
		sleeps++
		if sleeps == 3 { // the old leader finished its clean stop and sends the proof
			if err := js.SetProof("0/6000028", "shut down"); err != nil {
				t.Errorf("the proof: %v", err)
			}
		}
		return base(ctx, d)
	}
	rq := req()
	rq.Planned = &journal.Planned{TaskID: 77, StandbyID: 10}
	if _, err := r.Run(context.Background(), rq); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.log, "\n"))
	}
	if len(w.promoteReqs) != 1 || w.promoteReqs[0].Checkpoint != "0/6000028" || w.promoteReqs[0].ClusterState != "shut down" || w.promoteReqs[0].StandbyID != 10 {
		t.Fatalf("the promotion did not carry the proof: %+v", w.promoteReqs)
	}
	if w.count("record-planned 77") != 1 {
		t.Fatalf("the group 0 row of the leader's task was not marked promoted:\n%s", strings.Join(w.log, "\n"))
	}
	if w.count("record-task") != 0 {
		t.Fatalf("a task was recorded for a planned switchover:\n%s", strings.Join(w.log, "\n"))
	}
	if cur, _ := js.Current(); !cur.Recorded || cur.TaskID != 77 {
		t.Fatalf("the journal does not name the task of the old leader: %+v", cur)
	}
}

// No proof, no promotion: the bootstrap pauses and nothing is promoted.
func TestAPlannedSwitchoverWithoutTheProofPausesBeforeThePromotion(t *testing.T) {
	w := newWorld()
	w.live["s1"] = "live"
	r, _ := w.runner(t)
	rq := req()
	rq.Planned = &journal.Planned{TaskID: 77, StandbyID: 10}
	_, err := r.Run(context.Background(), rq)
	var pe *failover.PauseError
	if !errors.As(err, &pe) {
		t.Fatalf("want a pause: %v", err)
	}
	if w.count("promote ") != 0 {
		t.Fatalf("promoted without the proof:\n%s", strings.Join(w.log, "\n"))
	}
}

// The standby that the old leader chose must be this server's: another is not a choice.
func TestAPlannedSwitchoverPinsOnlyTheStandbyOfTheOldLeadersChoice(t *testing.T) {
	w := newWorld()
	w.live["s1"] = "live"
	r, js := w.runner(t)
	rq := req()
	rq.Planned = &journal.Planned{TaskID: 77, StandbyID: 11} // the standby on s3, not on this server
	_, err := r.Run(context.Background(), rq)
	var fe *failover.Error
	if !errors.As(err, &fe) || fe.Code != failover.CodeNoCandidate {
		t.Fatalf("want no_candidate: %v", err)
	}
	if cur, _ := js.Current(); cur.Pin != nil {
		t.Fatalf("a standby was pinned: %+v", cur.Pin)
	}
}

// A planned request for a server that this server does not hear is a conflict, and an ordinary one for a live server stays refused.
func TestAPlannedRequestNeedsALiveOldServer(t *testing.T) {
	w := newWorld() // s1 is dead
	r, js := w.runner(t)
	rq := req()
	rq.Planned = &journal.Planned{TaskID: 77, StandbyID: 10}
	_, err := r.Decide(context.Background(), rq)
	var ref *Refusal
	if !errors.As(err, &ref) || ref.Code != "conflict" || js.Active() {
		t.Fatalf("a planned request for a dead server: %v", err)
	}
}

func (p ports) RecordPlanned(_ context.Context, taskID, termAfter, timeline int64, pin *journal.Pin, dl []byte) error {
	p.w.rec("record-planned %d term=%d timeline=%d", taskID, termAfter, timeline)
	p.w.mu.Lock()
	p.w.plannedPins = append(p.w.plannedPins, pin)
	p.w.plannedDL = append(p.w.plannedDL, dl)
	p.w.mu.Unlock()
	if p.w.plannedErr != nil {
		return p.w.plannedErr
	}
	return nil
}

func (p ports) PlannedRefused(_ context.Context, oldServer string, taskID int64, reason string) error {
	p.w.rec("planned-refused %s task=%d", oldServer, taskID)
	return p.w.refusedErr
}

func (p ports) ResumeOldLeader(_ context.Context, oldServer string) error {
	p.w.rec("resume-old-leader %s", oldServer)
	if p.w.onResumeOld != nil {
		p.w.onResumeOld()
	}
	return p.w.resumeOldErr
}

// The standby refuses the proof after the old leader stopped: the candidate lets go of the lease and tells the old leader (planned-refused), gives the
// bootstrap up and promotes nothing; the old leader's task rolls back and starts its primary again.
func TestARefusedProofGivesTheBootstrapUpAndTellsTheOldLeader(t *testing.T) {
	w := newWorld()
	w.live["s1"] = "live"
	w.promoteErr = &failover.CallError{Status: 409, Code: "unprovable", Message: "the standby is behind"}
	r, js := w.runner(t)
	rq := req()
	rq.Planned = &journal.Planned{TaskID: 77, StandbyID: 10}
	if _, err := r.Decide(context.Background(), rq); err != nil {
		t.Fatal(err)
	}
	if err := js.SetProof("0/6000028", "shut down"); err != nil {
		t.Fatal(err)
	}
	_, err := r.Run(context.Background(), rq)
	var fe *failover.Error
	if !errors.As(err, &fe) || fe.Code != failover.CodeSwitchoverUnproven {
		t.Fatalf("want switchover_unproven: %v\n%s", err, strings.Join(w.log, "\n"))
	}
	if w.count("planned-refused s1 task=77") != 1 || w.count("promote s2") != 0 {
		t.Fatalf("the refusal:\n%s", strings.Join(w.log, "\n"))
	}
	if js.Active() {
		t.Fatal("the bootstrap is still in progress after the refusal")
	}
}

func (p ports) PullProof(_ context.Context, oldServer string) (string, string, error) {
	p.w.mu.Lock()
	defer p.w.mu.Unlock()
	p.w.pulls++
	if p.w.pullErr != nil {
		return "", "", p.w.pullErr
	}
	return p.w.pullCheckpoint, p.w.pullState, nil
}

// The old leader's kingresd ended after the clean stop and did not send the proof: the candidate reads it from the old leader's server once the wait
// has lasted ProofPullAfter, and promotes on it. A state other than "shut down" is not a proof, and is not taken.
func TestTheCandidateReadsTheProofItselfWhenTheOldLeaderCannotSendIt(t *testing.T) {
	w := newWorld()
	w.live["s1"] = "live"
	w.pullCheckpoint, w.pullState = "0/6000028", "shut down"
	r, js := w.runner(t)
	rq := req()
	rq.Planned = &journal.Planned{TaskID: 77, StandbyID: 10}
	if _, err := r.Run(context.Background(), rq); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.log, "\n"))
	}
	if len(w.promoteReqs) != 1 || w.promoteReqs[0].Checkpoint != "0/6000028" || w.pulls < 1 {
		t.Fatalf("the promotion did not carry the proof that was read: %+v (pulls %d)", w.promoteReqs, w.pulls)
	}
	if cur, _ := js.Current(); cur.Planned == nil || cur.Planned.Checkpoint != "0/6000028" {
		t.Fatalf("%+v", cur.Planned)
	}
}

func TestAStateThatIsNotShutDownIsNotAProof(t *testing.T) {
	w := newWorld()
	w.live["s1"] = "live"
	w.pullCheckpoint, w.pullState = "0/6000028", "in production"
	r, _ := w.runner(t)
	r.ProofWait = 3 * time.Minute
	rq := req()
	rq.Planned = &journal.Planned{TaskID: 77, StandbyID: 10}
	_, err := r.Run(context.Background(), rq)
	var pe *failover.PauseError
	if !errors.As(err, &pe) || len(w.promoteReqs) != 0 {
		t.Fatalf("want a pause and no promotion: %v %+v", err, w.promoteReqs)
	}
}

// F5-03. An abandon that arrives while the call that promotes is in flight is refused: the intent was written before the call.
func TestAnAbandonWhilePromoteIsInFlightIsRefused(t *testing.T) {
	w := newWorld()
	r, js := w.runner(t)
	var abandonErr error
	w.onPromote = func() { abandonErr = js.Abandon("an operator") }
	if _, err := r.Run(context.Background(), req()); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.log, "\n"))
	}
	if !errors.Is(abandonErr, journal.ErrPromoted) {
		t.Fatalf("the abandon during the promotion: %v", abandonErr)
	}
}

// F5-04. The standby has not replayed the shutdown checkpoint yet: the bootstrap asks again for VerifyWait, as the ordinary groups do, and promotes when it has;
// the standby that stays behind is refused at the end of the wait, and a proof that can never be made at once.
func TestAStandbyThatIsBehindForAWhileIsWaitedFor(t *testing.T) {
	w := newWorld()
	w.live["s1"] = "live"
	w.behind = 3
	r, js := w.runner(t)
	rq := req()
	rq.Planned = &journal.Planned{TaskID: 77, StandbyID: 10}
	_, _ = r.Decide(context.Background(), rq)
	_ = js.SetProof("0/6000028", "shut down")
	if _, err := r.Run(context.Background(), rq); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.log, "\n"))
	}
	if w.count("planned-refused") != 0 || w.count("promote s2") != 1 {
		t.Fatalf("the standby that caught up was refused:\n%s", strings.Join(w.log, "\n"))
	}
}

func TestAStandbyThatStaysBehindIsRefusedAtTheEndOfTheWait(t *testing.T) {
	w := newWorld()
	w.live["s1"] = "live"
	w.behind = 1000
	r, js := w.runner(t)
	r.VerifyWait = 10 * time.Second
	rq := req()
	rq.Planned = &journal.Planned{TaskID: 77, StandbyID: 10}
	_, _ = r.Decide(context.Background(), rq)
	_ = js.SetProof("0/6000028", "shut down")
	_, err := r.Run(context.Background(), rq)
	var fe *failover.Error
	if !errors.As(err, &fe) || fe.Code != failover.CodeSwitchoverUnproven || w.count("planned-refused s1 task=77") != 1 {
		t.Fatalf("%v\n%s", err, strings.Join(w.log, "\n"))
	}
}

// F5-09. The journal is given up although the old leader could not be told: the lease is let go of already, and an active journal would keep the gate shut.
func TestAGivenUpJournalDoesNotDependOnTellingTheOldLeader(t *testing.T) {
	w := newWorld()
	w.live["s1"] = "live"
	w.promoteErr = &failover.CallError{Status: 409, Code: "unprovable", Message: "no"}
	w.refusedErr = errors.New("the old leader does not answer")
	r, js := w.runner(t)
	rq := req()
	rq.Planned = &journal.Planned{TaskID: 77, StandbyID: 10}
	_, _ = r.Decide(context.Background(), rq)
	_ = js.SetProof("0/6000028", "shut down")
	_, err := r.Run(context.Background(), rq)
	var fe *failover.Error
	if !errors.As(err, &fe) || js.Active() {
		t.Fatalf("a journal that could not tell the old leader stays active: %v active=%v", err, js.Active())
	}
}

// F6-02. The bootstrap that is given up while the promoting call is repeated (the standby answers standby_behind) does not call again: another call would promote
// a standby whose lease was let go of, behind the back of the journal.
func TestAGivenUpBootstrapDoesNotRepeatThePromotingCall(t *testing.T) {
	w := newWorld()
	w.live["s1"] = "live"
	w.behind = 1000
	r, js := w.runner(t)
	r.VerifyWait = time.Hour
	rq := req()
	rq.Planned = &journal.Planned{TaskID: 77, StandbyID: 10}
	_, _ = r.Decide(context.Background(), rq)
	_ = js.SetProof("0/6000028", "shut down")
	calls := 0
	w.onPromote = func() {
		calls++
		if calls == 2 {
			if err := js.AbandonUnpromoted("an operator"); err != nil {
				t.Errorf("the abandon between two calls: %v", err)
			}
		}
	}
	_, err := r.Run(context.Background(), rq)
	if err == nil {
		t.Fatalf("the bootstrap that was given up went on:\n%s", strings.Join(w.log, "\n"))
	}
	if calls != 2 {
		t.Fatalf("the promoting call was made %d times; it must stop after the abandon (2)", calls)
	}
}

// F6-01. A refused proof gives the bootstrap up and then asks the old leader's server to end the hold of its primary: the old leader waits for as long as a
// bootstrap that names it is active, so the call comes after the journal is given up, and a failure of the call does not undo the refusal.
func TestARefusedProofAsksTheOldLeaderToEndItsHoldAfterTheJournalIsGivenUp(t *testing.T) {
	w := newWorld()
	w.live["s1"] = "live"
	w.promoteErr = &failover.CallError{Status: 409, Code: "unprovable", Message: "the standby is behind"}
	w.resumeOldErr = errors.New("the old leader cannot be reached")
	r, js := w.runner(t)
	activeAtTheCall := true
	w.onResumeOld = func() { activeAtTheCall = js.Active() }
	rq := req()
	rq.Planned = &journal.Planned{TaskID: 77, StandbyID: 10}
	_, _ = r.Decide(context.Background(), rq)
	_ = js.SetProof("0/6000028", "shut down")
	_, err := r.Run(context.Background(), rq)
	var fe *failover.Error
	if !errors.As(err, &fe) || fe.Code != failover.CodeSwitchoverUnproven {
		t.Fatalf("want switchover_unproven: %v", err)
	}
	if w.count("resume-old-leader s1") != 1 {
		t.Fatalf("the old leader was not asked to end its hold:\n%s", strings.Join(w.log, "\n"))
	}
	if activeAtTheCall {
		t.Fatal("the old leader was asked while the bootstrap that names it was still active")
	}
}

// F6-02. A bootstrap that is given up while a step runs does not go on to the next step (the abandon released the lease and let the old leader start again): the
// runner reads the journal before every step, in the wait for the lease, and before the intent to promote, which the journal refuses for a given-up bootstrap.
func TestABootstrapGivenUpBetweenTwoStepsGoesNoFurther(t *testing.T) {
	w := newWorld()
	r, js := w.runner(t)
	r.Fault = func(point string) error {
		if point == journal.StepLease+":after" {
			_ = js.Abandon("an operator")
		}
		return nil
	}
	if _, err := r.Run(context.Background(), req()); err == nil {
		t.Fatalf("the bootstrap that was given up went on:\n%s", strings.Join(w.log, "\n"))
	}
	if w.count("promote s2") != 0 || js.PromotionStarted() {
		t.Fatalf("a promotion was begun after the abandon:\n%s", strings.Join(w.log, "\n"))
	}
	if js.IsDone(journal.StepPin) {
		t.Fatalf("the step after the abandon ran:\n%s", strings.Join(w.log, "\n"))
	}
}

func TestABootstrapGivenUpWhileItWaitsForTheLeaseDoesNotPromote(t *testing.T) {
	for _, held := range []bool{false, true} {
		w := newWorld()
		r, js := w.runner(t)
		calls := 0
		w.onHolderLease = func() (failover.LeaseAnswer, error) {
			calls++
			if calls == 1 {
				_ = js.Abandon("an operator")
				return failover.LeaseAnswer{Held: held}, nil
			}
			return failover.LeaseAnswer{Held: true}, nil
		}
		_, err := r.Run(context.Background(), req())
		var fe *failover.Error
		if !errors.As(err, &fe) || fe.Code != failover.CodeSwitchoverUnproven {
			t.Fatalf("held %v: the bootstrap that was given up ended with %v, want switchover_unproven:\n%s", held, err, strings.Join(w.log, "\n"))
		}
		if !held && calls != 1 {
			t.Fatalf("the lease was asked for again (%d calls) after the bootstrap was given up", calls)
		}
		if w.count("promote s2") != 0 || js.PromotionStarted() {
			t.Fatalf("held %v: a promotion was begun after the abandon:\n%s", held, strings.Join(w.log, "\n"))
		}
	}
}

// The fault of the cluster test of a drain whose switchover of the map group is given up: the abandon marked the journal and let go of the lease while a call of the
// bootstrap that asks for the fence lease was on its way; the call then adopted the lease after the release, nothing released it again, and the old leader's primary,
// started again by the abandon, never won the lease. The runner lets go of what it adopted for a bootstrap that was given up.
func TestAFenceLeaseAdoptedAfterTheAbandonIsLetGoOf(t *testing.T) {
	w := newWorld()
	r, js := w.runner(t)
	w.onFenceLease = func() { _ = js.Abandon("an operator") }
	_, err := r.Run(context.Background(), req())
	var fe *failover.Error
	if !errors.As(err, &fe) || fe.Code != failover.CodeSwitchoverUnproven {
		t.Fatalf("the bootstrap that was given up ended with %v, want switchover_unproven:\n%s", err, strings.Join(w.log, "\n"))
	}
	if w.count("lease-release s2") != 1 || w.index("lease-release s2") < w.index("lease-fence s2") {
		t.Fatalf("the lease that the call adopted after the abandon was not let go of:\n%s", strings.Join(w.log, "\n"))
	}
	if w.count("lease-fence s2") != 1 || js.IsDone(journal.StepLease) || w.count("promote s2") != 0 {
		t.Fatalf("the bootstrap went on after the abandon:\n%s", strings.Join(w.log, "\n"))
	}
}

func TestAHolderLeaseAdoptedAfterTheAbandonIsLetGoOf(t *testing.T) {
	w := newWorld()
	r, js := w.runner(t)
	w.onHolderLease = func() (failover.LeaseAnswer, error) {
		_ = js.Abandon("an operator")
		return failover.LeaseAnswer{Held: true}, nil
	}
	_, err := r.Run(context.Background(), req())
	var fe *failover.Error
	if !errors.As(err, &fe) || fe.Code != failover.CodeSwitchoverUnproven {
		t.Fatalf("the bootstrap that was given up ended with %v, want switchover_unproven:\n%s", err, strings.Join(w.log, "\n"))
	}
	if w.count("lease-release s2") != 1 || w.count("promote s2") != 0 || js.PromotionStarted() {
		t.Fatalf("the holder lease was not let go of, or a promotion was begun:\n%s", strings.Join(w.log, "\n"))
	}
}

// A release that answers "held" (the adoption of a promoted primary is not let go of) is not a release: the lease is asked to be let go of again, and the bootstrap ends
// with the text that says it could not be.
func TestAReleaseThatAnswersHeldIsNotARelease(t *testing.T) {
	w := newWorld()
	r, js := w.runner(t)
	w.onFenceLease = func() { _ = js.Abandon("an operator") }
	w.onRelease = func(context.Context) (failover.LeaseAnswer, error) { return failover.LeaseAnswer{Held: true}, nil }
	_, err := r.Run(context.Background(), req())
	var fe *failover.Error
	if !errors.As(err, &fe) || fe.Code != failover.CodeSwitchoverUnproven || !strings.Contains(fe.Error(), "could not be let go of") {
		t.Fatalf("a lease that is still held was taken for let go of: %v\n%s", err, strings.Join(w.log, "\n"))
	}
	if n := w.count("lease-release s2"); n != 5 {
		t.Fatalf("the release was asked %d times, want 5:\n%s", n, strings.Join(w.log, "\n"))
	}
}

// The release of a lease for a bootstrap that was given up has a time of its own and does not end with the call that was cancelled.
func TestTheReleaseOfAGivenUpBootstrapHasATimeOfItsOwn(t *testing.T) {
	w := newWorld()
	r, js := w.runner(t)
	ctx, cancel := context.WithCancel(context.Background())
	w.onFenceLease = func() { _ = js.Abandon("an operator"); cancel() }
	var hasDeadline bool
	var ctxErr error
	w.onRelease = func(c context.Context) (failover.LeaseAnswer, error) {
		_, hasDeadline = c.Deadline()
		ctxErr = c.Err()
		return failover.LeaseAnswer{}, nil
	}
	_, _ = r.Run(ctx, req())
	if w.count("lease-release s2") != 1 || !hasDeadline || ctxErr != nil {
		t.Fatalf("release called %d times, deadline %v, context error %v:\n%s", w.count("lease-release s2"), hasDeadline, ctxErr, strings.Join(w.log, "\n"))
	}
}

// The wait for the fence lease says what is true when the journal is not in progress because it ended, not only when it was given up.
func TestTheWaitForTheFenceLeaseSaysWhyItStopped(t *testing.T) {
	w := newWorld()
	r, js := w.runner(t)
	j, err := js.Begin("b1", "s1", 3, "manual", "admin", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := js.Done(journal.StepGateOpen); err != nil {
		t.Fatal(err)
	}
	_, err = r.takeFence(context.Background(), j)
	if err == nil || !strings.Contains(err.Error(), "not in progress") || w.count("lease-fence s2") != 0 {
		t.Fatalf("a journal that ended: %v\n%s", err, strings.Join(w.log, "\n"))
	}
}

// After the call was cancelled the release is still tried again and again (five times), on the context of its own: a first try that fails does not end the tries.
func TestTheReleaseOfAGivenUpBootstrapIsRetriedAfterTheCallWasCancelled(t *testing.T) {
	w := newWorld()
	r, js := w.runner(t)
	ctx, cancel := context.WithCancel(context.Background())
	w.onFenceLease = func() { _ = js.Abandon("an operator"); cancel() }
	tries := 0
	w.onRelease = func(context.Context) (failover.LeaseAnswer, error) {
		tries++
		if tries < 3 {
			return failover.LeaseAnswer{}, errors.New("no majority of grantors")
		}
		return failover.LeaseAnswer{}, nil
	}
	_, err := r.Run(ctx, req())
	var fe *failover.Error
	if !errors.As(err, &fe) || !strings.Contains(fe.Error(), "was let go of") || tries != 3 {
		t.Fatalf("tries %d, error %v\n%s", tries, err, strings.Join(w.log, "\n"))
	}
}

// A catalog that can update the sharding extension of the promoted instance has it updated before kingres.promote_node of every database; a failure of the update does not
// stop the promotion (promote_node answers for itself) and is told in the journal.
type fcatExt struct {
	fcat
	fail  bool
	block bool // the update waits until its context ends (a lock that is never given)
}

func (c fcatExt) EnsureExtensionCurrent(ctx context.Context, db string) (string, string, error) {
	c.w.rec("ensure-extension %s", db)
	if c.block {
		<-ctx.Done()
		return "", "", ctx.Err()
	}
	if c.fail {
		return "", "", errors.New("the update failed")
	}
	return "0.12", "0.13", nil
}

type portsExt struct {
	ports
	fail  bool
	block bool
}

func (p portsExt) Catalog() failover.Catalog { return fcatExt{fcat{p.w}, p.fail, p.block} }

func TestTheExtensionOfThePromotedInstanceIsUpdatedBeforePromoteNode(t *testing.T) {
	for _, fail := range []bool{false, true} {
		w := newWorld()
		r, js := w.runner(t)
		r.P = portsExt{ports{w}, fail, false}
		if _, err := r.Run(context.Background(), req()); err != nil {
			t.Fatalf("fail=%v: %v\n%s", fail, err, strings.Join(w.log, "\n"))
		}
		a, b := w.index("ensure-extension kingres_system"), w.index("promote_node kingres_system")
		if a < 0 || b < 0 || a > b {
			t.Fatalf("fail=%v: the update must come before promote_node (%d, %d):\n%s", fail, a, b, strings.Join(w.log, "\n"))
		}
		if !js.Gate() {
			t.Errorf("fail=%v: the promotion did not finish", fail)
		}
	}
}

// Review of 0.5.2 (M4): an update of the extension that is stuck (a lock that nothing gives) ends after the bound, is told in the journal, and kingres.promote_node goes on.
func TestAStuckExtensionUpdateIsBoundedAndPromoteNodeGoesOn(t *testing.T) {
	w := newWorld()
	r, js := w.runner(t)
	r.P = portsExt{ports{w}, false, true}
	r.ExtensionWait = 20 * time.Millisecond
	done := make(chan error, 1)
	go func() { _, err := r.Run(context.Background(), req()); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%v\n%s", err, strings.Join(w.log, "\n"))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the stuck update held the failover")
	}
	if w.index("promote_node kingres_system") < 0 || !js.Gate() {
		t.Fatalf("promote_node did not run:\n%s", strings.Join(w.log, "\n"))
	}
	j, _ := js.Current()
	told := false
	for _, e := range j.Events {
		if e.Kind == "extensionUpdateFailed" {
			told = true
		}
	}
	if !told {
		t.Error("the failed update is not in the journal")
	}
}

// Issue 122: the freeze of the bootstrap is lifted once the standby is promoted, and it is not made again afterwards; a freeze that nothing lifts kept the
// synchronous list of the new primary of the map group empty for its ten minutes.
func TestTheFreezeIsLiftedOnceTheStandbyIsPromoted(t *testing.T) {
	w := newWorld()
	r, _ := w.runner(t)
	if _, err := r.Run(context.Background(), req()); err != nil {
		t.Fatal(err)
	}
	promote, unfreeze := w.index("promote s2"), w.index("unfreeze-local")
	if promote < 0 || unfreeze < promote {
		t.Fatalf("the freeze must be lifted after the promotion: %v", w.log)
	}
	for _, l := range w.log[unfreeze:] {
		if l == "freeze" {
			t.Fatalf("the group was frozen again after the freeze was lifted: %v", w.log)
		}
	}
}

// lateExt is a promoted instance whose first update of the extension fails; promote_node refuses it while it is not updated.
type lateExt struct {
	fcat
	tries *int
}

func (c lateExt) EnsureExtensionCurrent(context.Context, string) (string, string, error) {
	*c.tries++
	if *c.tries == 1 {
		return "", "", errors.New("the instance does not accept a connection yet")
	}
	return "0.14", "0.15", nil
}

func (c lateExt) PromoteNode(ctx context.Context, db string, id int32) (failover.PromoteResult, error) {
	if *c.tries < 2 {
		c.w.mu.Lock()
		c.w.lateRefusals++
		n := c.w.lateRefusals
		c.w.mu.Unlock()
		if n > 20 { // without the repeated update this never ends: fail the run and not the test binary
			return failover.PromoteResult{}, &failover.SQLError{Code: failover.StateNoSuchNode, Text: "refused for good"}
		}
		return failover.PromoteResult{}, &failover.SQLError{Code: "55000", Text: "node runs another version of kingres_shard"}
	}
	return c.fcat.PromoteNode(ctx, db, id)
}

type portsLate struct {
	ports
	tries *int
}

func (p portsLate) Catalog() failover.Catalog { return lateExt{fcat{p.w}, p.tries} }

// An update that failed is made again before the next call of promote_node.
func TestTheExtensionUpdateIsMadeAgainBeforeALaterCallOfPromoteNode(t *testing.T) {
	w := newWorld()
	r, js := w.runner(t)
	r.P = portsLate{ports{w}, new(int)}
	r.CatalogPause, r.CatalogWait = time.Millisecond, 2*time.Second
	if _, err := r.Run(context.Background(), req()); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.log, "\n"))
	}
	if !js.Gate() {
		t.Error("the promotion did not finish")
	}
}
