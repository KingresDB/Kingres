// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerwitness

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

func cosigsOf(t *testing.T, e *env, w *fakeWitness) []witness.Valid {
	t.Helper()
	c, err := witness.ParseVKey(w.vkey())
	if err != nil {
		t.Fatal(err)
	}
	valid, _, err := witness.VerifyNote(e.served(), []witness.Cosigner{c})
	if err != nil {
		t.Fatal(err)
	}
	return valid
}

func TestFirstCosignatureAndExtensionWithProof(t *testing.T) {
	e := newEnv(t)
	w, row := e.add("w1", 21, true)
	e.pub.publish(3, e.clk.Now())
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	if v := cosigsOf(t, e, w); len(v) != 1 {
		t.Fatalf("the checkpoint served has %d cosignatures of the witness, expected 1", len(v))
	}
	if st := w.held(e.pub.log.Origin); st == nil || st.Size != 3 {
		t.Fatalf("the witness holds %+v", st)
	}
	// the log grows: the witness gets a consistency proof from 3 to 8 (it checks it itself)
	e.clk.Add(time.Minute)
	e.pub.publish(5, e.clk.Now())
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	if st := w.held(e.pub.log.Origin); st.Size != 8 {
		t.Fatalf("the witness holds %+v", st)
	}
	sts, _ := e.store.States(bg)
	if len(sts) != 1 || sts[0].CosignedSize != 8 || sts[0].Refused || sts[0].LastError != "" {
		t.Fatalf("%+v", sts)
	}
	list, err := e.svc.List(bg)
	if err != nil || list.Items[0].Status != "ok" || list.Items[0].LastCosignedSize != 8 || list.Items[0].ID != row.ID {
		t.Fatalf("%+v %v", list, err)
	}
	// the stored checkpoint is exactly as signed: the cosignature lines are added when it is served
	cp, _ := e.pub.store.LatestCheckpoint(bg, e.pub.log.ID)
	if strings.Count(string(cp.Note), "— ") != 1 {
		t.Fatalf("the stored note was changed: %q", cp.Note)
	}
	// a pass with nothing new asks nobody
	n := w.count()
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	if w.count() != n {
		t.Fatal("a pass asked the witness although it had cosigned the newest checkpoint")
	}
}

func TestTheWitnessHoldsMoreThanTheStoreKnows(t *testing.T) {
	// a new leader whose store has no state asks with old size 0 and learns the size from the 409
	e := newEnv(t)
	w, _ := e.add("w1", 21, true)
	e.pub.publish(4, e.clk.Now())
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	e.pub.publish(4, e.clk.Now())
	// the store forgets its state (a restored system database)
	e.store.states = map[[2]int64]State{}
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	if st := w.held(e.pub.log.Origin); st.Size != 8 {
		t.Fatalf("%+v", st)
	}
	sts, _ := e.store.States(bg)
	if len(sts) != 1 || sts[0].CosignedSize != 8 {
		t.Fatalf("%+v", sts)
	}
}

func TestWitnessDownThenUpBacksOff(t *testing.T) {
	e := newEnv(t)
	w, _ := e.add("w1", 21, true)
	e.pub.publish(3, e.clk.Now())
	w.set(func(w *fakeWitness) { w.status = 503 })
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	sts, _ := e.store.States(bg)
	if len(sts) != 1 || sts[0].LastError == "" || sts[0].Refused || sts[0].CosignedSize != 0 {
		t.Fatalf("%+v", sts)
	}
	list, _ := e.svc.List(bg)
	if list.Items[0].Status != "unreachable" {
		t.Fatalf("%s", list.Items[0].Status)
	}
	calls := w.count()
	// inside the backoff nobody is asked
	e.clk.Add(5 * time.Second)
	_ = e.pass()
	if w.count() != calls {
		t.Fatal("the witness was asked inside its backoff")
	}
	// the witness is back; the backoff ends
	w.set(func(w *fakeWitness) { w.status = 0 })
	e.clk.Add(2 * time.Minute)
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	sts, _ = e.store.States(bg)
	if sts[0].CosignedSize != 3 || sts[0].LastError != "" {
		t.Fatalf("%+v", sts)
	}
}

func TestRefusalOfAForkRaisesTheAlertAndClearsAfterAcceptance(t *testing.T) {
	e := newEnv(t)
	w, _ := e.add("w1", 21, true)
	// the witness holds another history of size 3 (a different publisher with other leaves)
	other := newPublisher(t, 2)
	other.publish(3, e.clk.Now())
	other.log.Origin = e.pub.log.Origin
	cp, _ := other.store.LatestCheckpoint(bg, other.log.ID)
	cpn, _ := witness.NoteText(cp.Note)
	_ = cpn
	forkState := &witness.State{Origin: e.pub.log.Origin, Size: 3, Root: base64.StdEncoding.EncodeToString(cp.Root), CosignedAt: e.clk.Now().Unix(), Epoch: 1}
	w.setState(e.pub.log.Origin, forkState)
	e.pub.publish(3, e.clk.Now())
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	if !e.al.has(AlertRefused) {
		t.Fatal("no alert for the refusal")
	}
	for k, o := range e.al.open {
		if k[0] == AlertRefused && (o.Severity != "critical" || !strings.Contains(k[1], "database:shop") || !strings.Contains(k[1], "witness:w1")) {
			t.Fatalf("%+v %v", o, k)
		}
	}
	sts, _ := e.store.States(bg)
	if len(sts) != 1 || !sts[0].Refused || sts[0].Evidence != "fork" || sts[0].CosignedSize != 0 {
		t.Fatalf("%+v", sts)
	}
	list, _ := e.svc.List(bg)
	if list.Items[0].Status != "refused" || list.Items[0].Refusal == nil {
		t.Fatalf("%+v", list.Items[0])
	}
	if len(cosigsOf(t, e, w)) != 0 {
		t.Fatal("a cosignature was stored for a refused checkpoint")
	}
	// the witness is replaced by a fresh one that holds nothing: it accepts, and the alert is cleared
	w.setState(e.pub.log.Origin, nil)
	e.clk.Add(2 * time.Minute)
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	if e.al.has(AlertRefused) {
		t.Fatal("the alert stayed after the witness accepted")
	}
	sts, _ = e.store.States(bg)
	if sts[0].Refused || sts[0].CosignedSize != 3 {
		t.Fatalf("%+v", sts)
	}
}

func TestRollbackAWitnessHoldsALargerTree(t *testing.T) {
	e := newEnv(t)
	w, _ := e.add("w1", 21, true)
	e.pub.publish(3, e.clk.Now())
	e.pub.publish(5, e.clk.Now())
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	// the system database is restored to the size 3 checkpoint: simulate with a second publisher that has the first 3 leaves only
	small := newPublisher(t, 1)
	small.publish(3, e.clk.Now())
	e2 := &env{t: t, clk: e.clk, pub: small, store: NewMemStore(), al: e.al}
	e2.store.Now = e.clk.Now
	e2.svc = e2.service(1)
	// list the same witness in the second environment
	if _, err := e2.svc.Add(bg, "admin", api.LedgerWitnessCreate{Name: "w1", SubmissionURL: w.srv.URL, VKey: w.vkey(), Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := e2.pass(); err != nil {
		t.Fatal(err)
	}
	sts, _ := e2.store.States(bg)
	if len(sts) != 1 || !sts[0].Refused || sts[0].Evidence != "rollback" || !strings.Contains(sts[0].Refusal, "larger") {
		t.Fatalf("%+v", sts)
	}
	if !e2.al.has(AlertRefused) {
		t.Fatal("no alert for the rollback")
	}
}

func TestAnAnswerThatDoesNotVerifyIsNotStored(t *testing.T) {
	for name, set := range map[string]func(*fakeWitness){
		"another key":          func(w *fakeWitness) { w.wrongKey = true },
		"another checkpoint":   func(w *fakeWitness) { w.wrongTxt = true },
		"a redirect elsewhere": nil,
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			w, _ := e.add("w1", 21, true)
			e.pub.publish(3, e.clk.Now())
			if set != nil {
				w.set(set)
			} else {
				var hit atomic.Int32
				other := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { hit.Add(1); rw.WriteHeader(200) }))
				defer other.Close()
				w.set(func(w *fakeWitness) { w.redirect = other.URL + "/add-checkpoint" })
				defer func() {
					if hit.Load() != 0 {
						t.Error("the redirect was followed")
					}
				}()
			}
			if err := e.pass(); err != nil {
				t.Fatal(err)
			}
			cs, _ := e.store.Cosignatures(bg, e.pub.log.ID, 3)
			if len(cs) != 0 {
				t.Fatalf("a cosignature that does not verify was stored: %+v", cs)
			}
			sts, _ := e.store.States(bg)
			if len(sts) != 1 || sts[0].LastError == "" || sts[0].CosignedSize != 0 || sts[0].Refused {
				t.Fatalf("%+v", sts)
			}
		})
	}
}

func TestRemovalDeletesTheCosignatures(t *testing.T) {
	e := newEnv(t)
	w, row := e.add("w1", 21, true)
	e.pub.publish(3, e.clk.Now())
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	if len(cosigsOf(t, e, w)) != 1 {
		t.Fatal("no cosignature")
	}
	if err := e.svc.Remove(bg, row.ID); err != nil {
		t.Fatal(err)
	}
	if len(cosigsOf(t, e, w)) != 0 {
		t.Fatal("the cosignature stayed after the witness was removed")
	}
	if sts, _ := e.store.States(bg); len(sts) != 0 {
		t.Fatalf("%+v", sts)
	}
	if err := e.svc.Remove(bg, row.ID); !isProblem(err, "not_found") {
		t.Fatalf("%v", err)
	}
}

func TestLeaderChangeInTheMiddleOfAPass(t *testing.T) {
	e := newEnv(t)
	w, _ := e.add("w1", 21, true)
	e.pub.publish(3, e.clk.Now())
	// the first leader dies after the witness cosigned and before the cosignature was stored
	e.hook = func(p string) error {
		if p == "before-store" {
			return errors.New("crash")
		}
		return nil
	}
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	if cs, _ := e.store.Cosignatures(bg, e.pub.log.ID, 3); len(cs) != 0 {
		t.Fatal("stored in spite of the crash")
	}
	if st := w.held(e.pub.log.Origin); st == nil || st.Size != 3 {
		t.Fatal("the witness did not cosign")
	}
	// the next leader (term 2) has no memory of it, asks again and gets the same checkpoint cosigned again: one line, not two
	e.hook = nil
	e.svc = e.service(2)
	if err := e.svc.jobPass(bg, 2); err != nil {
		t.Fatal(err)
	}
	cs, _ := e.store.Cosignatures(bg, e.pub.log.ID, 3)
	if len(cs) != 1 {
		t.Fatalf("%d cosignatures stored", len(cs))
	}
	if v := cosigsOf(t, e, w); len(v) != 1 {
		t.Fatal("not served")
	}
	// a leader that was deposed writes nothing
	e.pub.publish(2, e.clk.Now())
	e.store.SetTerm(3)
	err := e.svc.jobPass(bg, 2)
	if !errors.Is(err, scheduler.ErrDeposed) {
		t.Fatalf("a deposed leader's pass: %v", err)
	}
	if cs, _ := e.store.Cosignatures(bg, e.pub.log.ID, 5); len(cs) != 0 {
		t.Fatal("a deposed leader stored a cosignature")
	}
}

func TestAlertsBelowThresholdAndStale(t *testing.T) {
	e := newEnv(t)
	w1, _ := e.add("w1", 21, true)
	w2, _ := e.add("w2", 22, true)
	if _, err := e.svc.UpdateSettings(bg, api.LedgerWitnessSettingsUpdate{Threshold: ptr(2), MaxCosignatureAgeSeconds: ptr(3600)}); err != nil {
		t.Fatal(err)
	}
	e.pub.publish(3, e.clk.Now())
	w2.set(func(w *fakeWitness) { w.status = 503 })
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	// one of two: below the threshold, but the checkpoint is young, so no alert yet
	if e.al.has(AlertBelowThreshold) {
		t.Fatal("an alert for a checkpoint that is not old")
	}
	e.clk.Add(11 * time.Minute)
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	if !e.al.has(AlertBelowThreshold) {
		t.Fatal("no alert below the threshold")
	}
	// the witness comes back: the alert goes
	w2.set(func(w *fakeWitness) { w.status = 0 })
	e.clk.Add(15 * time.Minute)
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	if e.al.has(AlertBelowThreshold) {
		t.Fatalf("the alert stayed: %v", e.al.open)
	}
	// both go away for 50 minutes: the cosignatures are at 80 percent of an hour
	w1.set(func(w *fakeWitness) { w.status = 503 })
	w2.set(func(w *fakeWitness) { w.status = 503 })
	e.clk.Add(50 * time.Minute)
	_ = e.pass()
	if !e.al.has(AlertStale) {
		t.Fatalf("no alert for a stale cosignature: %v", e.al.open)
	}
	// and the info of the aggregate says what counts
	_, sum, err := e.svc.ForAggregate(bg, e.pub.log.ID, 3, latestNote(t, e))
	if err != nil || sum == nil || sum.Cosigned != 2 || sum.Counted != 2 || sum.Threshold != 2 {
		t.Fatalf("%+v %v", sum, err)
	}
}

func TestAWitnessIsAskedAgainBeforeItsCosignatureIsStale(t *testing.T) {
	e := newEnv(t)
	w, _ := e.add("w1", 21, true)
	if _, err := e.svc.UpdateSettings(bg, api.LedgerWitnessSettingsUpdate{MaxCosignatureAgeSeconds: ptr(3600)}); err != nil {
		t.Fatal(err)
	}
	e.pub.publish(3, e.clk.Now())
	_ = e.pass()
	n := w.count()
	e.clk.Add(10 * time.Minute) // under a quarter of the age
	_ = e.pass()
	if w.count() != n {
		t.Fatal("asked again too early")
	}
	e.clk.Add(10 * time.Minute) // over a quarter: the same checkpoint gets a cosignature of a later time
	_ = e.pass()
	if w.count() == n {
		t.Fatal("not asked again")
	}
	v := cosigsOf(t, e, w)
	if len(v) != 1 || v[0].Time != e.clk.Now().Unix() {
		t.Fatalf("%+v", v)
	}
}

func TestEgressRefusesANameThatResolvesToLoopback(t *testing.T) {
	e := newEnv(t)
	w := newFakeWitness(t, "w1", 21, e.clk, e.pub.signer.Public(), e.pub.log.Origin)
	if _, err := e.svc.Add(bg, "admin", api.LedgerWitnessCreate{Name: "w1", SubmissionURL: "https://witness.example.test:8443", VKey: w.vkey(), Enabled: true}); err != nil {
		t.Fatal(err)
	}
	e.svc.cfg.Resolve = func(_ context.Context, host string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	dialed := false
	e.svc.cfg.Dial = func(_ context.Context, network, addr string) (net.Conn, error) {
		dialed = true
		return nil, errors.New("must not dial")
	}
	e.pub.publish(3, e.clk.Now())
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	if dialed {
		t.Fatal("the dialer was used for a name that resolves to loopback")
	}
	sts, _ := e.store.States(bg)
	if len(sts) != 1 || sts[0].LastError == "" {
		t.Fatalf("%+v", sts)
	}
}

func ptr(n int) *int { return &n }

func latestNote(t *testing.T, e *env) []byte {
	t.Helper()
	cp, err := e.pub.store.LatestCheckpoint(bg, e.pub.log.ID)
	if err != nil {
		t.Fatal(err)
	}
	return cp.Note
}

func isProblem(err error, code string) bool {
	var p *problem.Problem
	return errors.As(err, &p) && string(p.Code) == code
}

func TestACosignatureOlderThanTheMaximumAgeDoesNotCount(t *testing.T) {
	e := newEnv(t)
	e.add("w1", 21, true)
	if _, err := e.svc.UpdateSettings(bg, api.LedgerWitnessSettingsUpdate{Threshold: ptr(1), MaxCosignatureAgeSeconds: ptr(3600)}); err != nil {
		t.Fatal(err)
	}
	e.pub.publish(3, e.clk.Now())
	_ = e.pass()
	e.clk.Add(61 * time.Minute)
	list, sum, err := e.svc.ForAggregate(bg, e.pub.log.ID, 3, latestNote(t, e))
	if err != nil || len(list) != 1 || sum.Cosigned != 1 || sum.Counted != 0 {
		t.Fatalf("%+v %+v %v", list, sum, err)
	}
}

// L4: without the daemon's permission a witness URL cannot point at the inside of the network, and the answer of whatever is there is not shown.
func TestPrivateAddressesAreRefusedUnlessTheDaemonAllowsThem(t *testing.T) {
	e := newEnv(t)
	w := newFakeWitness(t, "w1", 21, e.clk, e.pub.signer.Public(), e.pub.log.Origin)
	strict, err := New(Config{Store: e.store, Pub: e.pub.store, Term: func() (scheduler.Term, bool) { return 1, true }})
	if err != nil {
		t.Fatal(err)
	}
	e.store.SetTerm(1)
	for _, u := range []string{"https://127.0.0.1:8443", "https://10.1.2.3", "https://192.168.0.7", "https://172.16.0.1", "https://100.64.1.1", "https://169.254.169.254", "https://[fd00:ec2::254]", "https://[::1]", "https://0.0.0.0", "http://127.0.0.1:9999"} {
		_, err := strict.Add(bg, "admin", api.LedgerWitnessCreate{Name: "p", SubmissionURL: u, VKey: w.vkey()})
		if err == nil {
			t.Errorf("%s accepted", u)
		}
	}
	if _, err := strict.Add(bg, "admin", api.LedgerWitnessCreate{Name: "p", SubmissionURL: "https://8.8.8.8:443", VKey: w.vkey()}); err != nil {
		t.Errorf("a public address: %v", err)
	}
	// a name that resolves to a private address is refused at the dial
	r2 := Row{SubmissionURL: "https://witness.example.test:8443"}
	strict.cfg.Resolve = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.0.0.5")}, nil
	}
	strict.cfg.Dial = func(context.Context, string, string) (net.Conn, error) {
		t.Error("dialed a private address")
		return nil, errors.New("no")
	}
	doer, err := strict.doerFor(r2)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, r2.SubmissionURL+"/x", nil)
	if _, err := doer.Do(req); err == nil {
		t.Error("a name that resolves to a private address was reached")
	}
}

// L4 and L3: the text of an answer of a witness is not shown to the users of the console.
func TestTheTextOfAWitnessAnswerIsNotShown(t *testing.T) {
	e := newEnv(t)
	w, _ := e.add("w1", 21, true)
	w.status = 500
	e.pub.publish(3, e.clk.Now())
	_ = e.pass()
	sts, _ := e.store.States(bg)
	if len(sts) != 1 || strings.Contains(sts[0].LastError, "SECRET") || sts[0].LastError == "" {
		t.Fatalf("%+v", sts)
	}
}

// L8: the number of witnesses is bounded while the threshold is 0.
func TestTheNumberOfWitnessesIsBounded(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < witness.MaxWitnesses; i++ {
		e.add(fmt.Sprintf("w%d", i), byte(60+i), false)
	}
	w := newFakeWitness(t, "extra", 200, e.clk, e.pub.signer.Public(), e.pub.log.Origin)
	if _, err := e.svc.Add(bg, "admin", api.LedgerWitnessCreate{Name: "extra", SubmissionURL: w.srv.URL, VKey: w.vkey()}); !isProblem(err, "validation_failed") {
		t.Fatalf("%v", err)
	}
}

// L2: a witness that forgot what it cosigned (its state was lost or restored) is shown as such, though it cosigns again.
func TestAWitnessThatForgotItsPositionIsShown(t *testing.T) {
	e := newEnv(t)
	w, _ := e.add("w1", 21, true)
	e.pub.publish(3, e.clk.Now())
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.states = map[string]*witness.State{} // the witness lost its state
	w.mu.Unlock()
	e.pub.publish(5, e.clk.Now())
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	sts, _ := e.store.States(bg)
	if len(sts) != 1 || sts[0].CosignedSize != 8 || !strings.Contains(sts[0].LastError, "smaller tree than it cosigned before") {
		t.Fatalf("%+v", sts)
	}
}
