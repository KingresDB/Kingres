// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgernotary

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerkeys"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/verifier/notaryproof"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

var bg = context.Background()

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)} }
func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *clock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

// alerts records the alerts as the table does.
type alerts struct {
	mu   sync.Mutex
	open map[[2]string]OpenAlert
}

func newAlerts() *alerts { return &alerts{open: map[[2]string]OpenAlert{}} }

func (a *alerts) alert(_ context.Context, kind, severity, subject, _ string, raise bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	k := [2]string{kind, subject}
	if raise {
		a.open[k] = OpenAlert{Kind: kind, Subject: subject, Severity: severity}
	} else {
		delete(a.open, k)
	}
}

func (a *alerts) list(context.Context) ([]OpenAlert, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []OpenAlert
	for _, o := range a.open {
		out = append(out, o)
	}
	return out, nil
}

func (a *alerts) severity(kind string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, o := range a.open {
		if k[0] == kind {
			return o.Severity
		}
	}
	return ""
}

// publisher builds an aggregate log in a memory store and signs its checkpoints, as a round does.
type publisher struct {
	t      *testing.T
	store  *ledgerpub.MemStore
	signer *ledgerkeys.FileSigner
	log    ledgerpub.LogRow
	n      int
}

func newPublisher(t *testing.T) *publisher {
	t.Helper()
	seed := make([]byte, 32)
	seed[0] = 77
	signer, err := ledgerkeys.NewFileSigner(seed)
	if err != nil {
		t.Fatal(err)
	}
	m := ledgerpub.NewMemStore(1)
	var id [32]byte
	id[0] = 9
	origin, err := ledgerlog.AggregateOrigin("ledger.test/kingres", id)
	if err != nil {
		t.Fatal(err)
	}
	l, err := m.CreateLog(bg, 1, ledgerpub.LogRow{Kind: ledgerpub.KindAggregate, Database: "shop", Epoch: 1, Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	return &publisher{t: t, store: m, signer: signer, log: l}
}

func (p *publisher) publish(n int, at time.Time) {
	p.t.Helper()
	l, err := p.store.LogByOrigin(bg, p.log.Origin)
	if err != nil {
		p.t.Fatal(err)
	}
	var root ledgerlog.Hash
	copy(root[:], l.Root)
	lg, err := ledgerlog.Open(bg, l.Origin, p.store.Tiles(l.ID, 1), l.Frontier, uint64(l.Size), root, ledgerlog.Options{})
	if err != nil {
		p.t.Fatal(err)
	}
	var es [][]byte
	for i := 0; i < n; i++ {
		e := make([]byte, 87)
		e[0], e[1], e[2] = 0x23, 1, byte(p.n)
		p.n++
		es = append(es, e)
	}
	a, err := lg.Append(bg, es)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := p.store.SaveFrontier(bg, 1, l.ID, int64(a.Size), a.Root[:], a.Frontier, nil); err != nil {
		p.t.Fatal(err)
	}
	note, err := ledgerlog.SignCheckpoint(bg, ledgerlog.Checkpoint{Origin: l.Origin, Size: a.Size, Root: a.Root}, p.signer)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := p.store.PutCheckpoint(bg, 1, ledgerpub.Checkpoint{LogID: l.ID, Size: int64(a.Size), Root: a.Root[:], Note: note, SignedAt: at}, 0, false, ""); err != nil {
		p.t.Fatal(err)
	}
}

func (p *publisher) latest() ledgerpub.Checkpoint {
	cp, err := p.store.LatestCheckpoint(bg, p.log.ID)
	if err != nil {
		p.t.Fatal(err)
	}
	return cp
}

// fakeNotary is the local API of a notary node, with the faults a test turns on. It decides a submission as the registry does for the cases the
// tests need: the old size must be the registered one and the proof must lead from the registered root to the new one.
type fakeNotary struct {
	t   *testing.T
	srv *httptest.Server

	mu         sync.Mutex
	registered map[string]*regLog
	height     int64
	stuck      bool // the height does not move
	down       bool // every request gets 503
	catching   bool
	refuse     string // when set, a transaction is refused with this text
	txs        [][]byte
	proofCalls int
	notYet     bool
	// proofAs, when set, is what the entry of a proof says instead of the registered state (the notary answers with its newest head, which may not be the one asked for)
	proofAs *proofEntry
	// successors is the origin the members declared as the successor of a log (close.go, choice I-9)
	successors map[string]string
}

type regLog struct {
	size         uint64
	root         string
	equivocating bool
	closed       bool
	// what the closing recorded
	successor  string
	closedSize uint64
	closedRoot string
}

func newFakeNotary(t *testing.T) *fakeNotary {
	f := &fakeNotary{t: t, registered: map[string]*regLog{}, height: 10}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeNotary) client() *Client { return &Client{Base: f.srv.URL} }

func (f *fakeNotary) register(origin string) {
	f.mu.Lock()
	f.registered[origin] = &regLog{}
	f.mu.Unlock()
}

func (f *fakeNotary) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		http.Error(w, `{"error":"down"}`, http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/status":
		if !f.stuck {
			f.height++
		}
		_ = json.NewEncoder(w).Encode(NodeStatus{ChainID: "kingres-notary-test", Height: f.height, CatchingUp: f.catching, VotingPower: 10})
	case "GET /v1/logs":
		var out []RegisteredLog
		for o, l := range f.registered {
			out = append(out, RegisteredLog{Origin: o, Size: l.size, Root: l.root, Height: f.height, Closed: l.closed, Equivocating: l.equivocating,
				Successor: l.successor, ClosedSize: l.closedSize, ClosedRoot: l.closedRoot})
		}
		_ = json.NewEncoder(w).Encode(out)
	case "GET /v1/proof":
		f.proofCalls++
		o := r.URL.Query().Get("origin")
		if l := f.registered[o]; l == nil || f.notYet {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not yet"}`))
			return
		}
		l := f.registered[o]
		entry := f.entry(o, l)
		b, _ := json.Marshal(notaryproof.Proof{Format: notaryproof.Format, ChainID: "kingres-notary-test", Origin: o, Registry: notaryproof.Registry{Leaf: entry}, Header: notaryproof.Header{Height: f.height}})
		_, _ = w.Write(b)
	case "POST /v1/tx":
		buf := make([]byte, 1<<20)
		n, _ := r.Body.Read(buf)
		f.txs = append(f.txs, append([]byte(nil), buf[:n]...))
		if f.tryClose(w, buf[:n]) {
			return
		}
		f.submit(w, buf[:n])
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeNotary) submit(w http.ResponseWriter, body []byte) {
	refuse := func(code int, text string) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "log": text})
	}
	if f.refuse != "" {
		refuse(1004, f.refuse)
		return
	}
	var tx struct {
		V     int      `json:"v"`
		Kind  string   `json:"kind"`
		Old   uint64   `json:"old"`
		Proof []string `json:"proof"`
		Note  string   `json:"note"`
	}
	if err := json.Unmarshal(body, &tx); err != nil || tx.Kind != "submit" || tx.V != 1 {
		refuse(1001, "malformed")
		return
	}
	note, _ := base64.StdEncoding.DecodeString(tx.Note)
	text, err := witness.NoteText(note)
	if err != nil {
		refuse(1001, "no note")
		return
	}
	lines := strings.Split(string(text), "\n")
	var size uint64
	fmt.Sscan(lines[1], &size)
	origin := lines[0]
	l := f.registered[origin]
	if l == nil {
		refuse(1001, "unknown log")
		return
	}
	if l.size != tx.Old {
		refuse(409, fmt.Sprintf("the registered size is %d", l.size))
		return
	}
	var path []ledgerlog.Hash
	for _, p := range tx.Proof {
		b, _ := base64.StdEncoding.DecodeString(p)
		var h ledgerlog.Hash
		copy(h[:], b)
		path = append(path, h)
	}
	var newRoot, oldRoot ledgerlog.Hash
	b, _ := base64.StdEncoding.DecodeString(lines[2])
	copy(newRoot[:], b)
	if l.size > 0 {
		b, _ := base64.StdEncoding.DecodeString(l.root)
		copy(oldRoot[:], b)
		if err := ledgerlog.VerifyConsistency(l.size, size, oldRoot, newRoot, path); err != nil {
			refuse(1006, "not a consistent extension: "+err.Error())
			return
		}
	}
	l.size, l.root = size, lines[2]
	f.height++
	_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "height": f.height})
}

type env struct {
	t      *testing.T
	clk    *clock
	pub    *publisher
	notary *fakeNotary
	store  *MemStore
	alerts *alerts
	svc    *Service
	term   scheduler.Term
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, clk: newClock(), pub: newPublisher(t), notary: newFakeNotary(t), store: NewMemStore(1), alerts: newAlerts(), term: 1}
	e.store.Now = e.clk.Now
	e.notary.register(e.pub.log.Origin)
	if err := e.store.SetEnabled(bg, 1, true); err != nil {
		t.Fatal(err)
	}
	svc, err := New(Config{Store: e.store, Pub: e.pub.store, Client: func() *Client { return e.notary.client() }, Term: func() (scheduler.Term, bool) { return e.term, true },
		Clock: e.clk.Now, Alert: e.alerts.alert, OpenAlerts: e.alerts.list})
	if err != nil {
		t.Fatal(err)
	}
	e.svc = svc
	return e
}

func (e *env) pass() {
	e.t.Helper()
	if err := e.svc.jobPass(bg, e.term); err != nil {
		e.t.Fatalf("pass: %v", err)
	}
}

func (e *env) logState() LogState {
	e.t.Helper()
	st := e.svc.Status()
	if len(st.Logs) != 1 {
		e.t.Fatalf("logs: %+v", st.Logs)
	}
	return st.Logs[0]
}

func TestSubmissionCarriesAConsistencyProofAndTheProofIsStored(t *testing.T) {
	e := newEnv(t)
	e.pub.publish(5, e.clk.Now())
	e.pass()
	if got := e.notary.registered[e.pub.log.Origin].size; got != 5 {
		t.Fatalf("the notary holds %d", got)
	}
	ls := e.logState()
	if ls.Phase != PhaseCurrent || ls.RegisteredSize != 5 || ls.LastSubmitAt == nil || ls.ProofSize != 5 {
		t.Fatalf("%+v", ls)
	}
	if p, err := e.store.Proof(bg, e.pub.log.ID); err != nil || p.Size != 5 || p.Height == 0 {
		t.Fatalf("the stored proof: %+v %v", p, err)
	}
	// the checkpoint grows: the notary is behind, the submission goes from the registered head, with a proof the notary verifies
	e.pub.publish(3, e.clk.Now())
	e.pass()
	if got := e.notary.registered[e.pub.log.Origin].size; got != 8 {
		t.Fatalf("the notary holds %d after the second submission", got)
	}
	if n := len(e.notary.txs); n != 2 {
		t.Fatalf("%d transactions", n)
	}
	if tx := string(e.notary.txs[1]); !strings.HasPrefix(tx, `{"v":1,"kind":"submit","old":5,"proof":["`) || strings.Contains(tx, " ") {
		t.Fatalf("the spelling of the transaction: %s", tx)
	}
	if p, _ := e.store.Proof(bg, e.pub.log.ID); p.Size != 8 {
		t.Fatalf("the proof of the newer head was not stored: %+v", p)
	}
	// nothing new: no transaction, and the proof is not fetched again before ProofRefresh
	calls := e.notary.proofCalls
	e.pass()
	if len(e.notary.txs) != 2 || e.notary.proofCalls != calls {
		t.Fatalf("a pass without news: %d transactions, %d proof calls (before %d)", len(e.notary.txs), e.notary.proofCalls, calls)
	}
	e.clk.Add(ProofRefresh + time.Second)
	e.pass()
	if e.notary.proofCalls != calls+1 {
		t.Fatalf("the old proof was not refreshed: %d calls", e.notary.proofCalls)
	}
}

func TestNothingIsSentWhileTheSwitchIsOffOrNoNotaryIsConfigured(t *testing.T) {
	e := newEnv(t)
	e.pub.publish(5, e.clk.Now())
	if err := e.store.SetEnabled(bg, 1, false); err != nil {
		t.Fatal(err)
	}
	e.pass()
	if len(e.notary.txs) != 0 || e.notary.proofCalls != 0 {
		t.Fatal("a pass with the switch off reached the notary")
	}
	if st := e.svc.Status(); st.Enabled || len(st.Logs) != 0 {
		t.Fatalf("%+v", st)
	}
	if err := e.store.SetEnabled(bg, 1, true); err != nil {
		t.Fatal(err)
	}
	e.svc.cfg.Client = func() *Client { return nil }
	e.pass()
	if st := e.svc.Status(); !st.Enabled || st.Configured || len(e.notary.txs) != 0 {
		t.Fatalf("%+v", st)
	}
	if e.alerts.severity(AlertStalled) != "warning" {
		t.Fatal("the switch is on and the leader has no node: nothing is sent, and that must be said (review M3)")
	}
	if err := e.store.SetEnabled(bg, 1, false); err != nil {
		t.Fatal(err)
	}
	e.pass()
	if e.alerts.severity(AlertStalled) != "" {
		t.Fatal("the alert stayed after the switch was turned off")
	}
}

func TestALogThatIsNotRegisteredIsNotSubmittedAndRaisesTheAlertAfterTheGrace(t *testing.T) {
	e := newEnv(t)
	e.notary.mu.Lock()
	delete(e.notary.registered, e.pub.log.Origin)
	e.notary.mu.Unlock()
	e.pub.publish(5, e.clk.Now())
	e.pass()
	if ls := e.logState(); ls.Phase != PhaseNotRegistered || len(e.notary.txs) != 0 {
		t.Fatalf("%+v", ls)
	}
	if e.alerts.severity(AlertRefused) != "" {
		t.Fatal("the alert came at once")
	}
	e.clk.Add(RefusedAfter + time.Second)
	e.pass()
	if e.alerts.severity(AlertRefused) != "warning" {
		t.Fatal("no alert after the grace")
	}
	e.notary.register(e.pub.log.Origin)
	e.pass()
	if e.logState().Phase != PhaseCurrent || e.alerts.severity(AlertRefused) != "" {
		t.Fatalf("not cleared: %+v", e.logState())
	}
}

func TestADisagreementWithTheNotaryIsCriticalAndNothingIsSubmitted(t *testing.T) {
	for name, set := range map[string]func(l *regLog, cp ledgerpub.Checkpoint){
		"equivocating": func(l *regLog, cp ledgerpub.Checkpoint) {
			l.size, l.root, l.equivocating = uint64(cp.Size), base64.StdEncoding.EncodeToString(cp.Root), true
		},
		"another root": func(l *regLog, cp ledgerpub.Checkpoint) {
			l.size, l.root = uint64(cp.Size), base64.StdEncoding.EncodeToString(make([]byte, 32))
		},
		"a larger tree": func(l *regLog, cp ledgerpub.Checkpoint) {
			l.size, l.root = uint64(cp.Size)+4, base64.StdEncoding.EncodeToString(make([]byte, 32))
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.pub.publish(5, e.clk.Now())
			set(e.notary.registered[e.pub.log.Origin], e.pub.latest())
			e.pass()
			if len(e.notary.txs) != 0 {
				t.Fatal("a log that disagrees with the notary was submitted")
			}
			if e.alerts.severity(AlertEquivocation) != "critical" {
				t.Fatalf("no critical alert: %+v", e.logState())
			}
		})
	}
}

func TestARefusedSubmissionIsShownAndRetriedWithBackoff(t *testing.T) {
	e := newEnv(t)
	e.pub.publish(5, e.clk.Now())
	e.notary.refuse = "the vote is not valid"
	e.pass()
	ls := e.logState()
	if ls.Phase != PhaseBehind || !strings.Contains(ls.LastError, "the vote is not valid") || len(e.notary.txs) != 1 {
		t.Fatalf("%+v", ls)
	}
	e.pass() // inside the backoff: nothing is sent
	if len(e.notary.txs) != 1 {
		t.Fatalf("%d transactions inside the backoff", len(e.notary.txs))
	}
	e.notary.refuse = ""
	e.clk.Add(2 * Every)
	e.pass()
	if ls := e.logState(); ls.Phase != PhaseCurrent || ls.LastError != "" || len(e.notary.txs) != 2 {
		t.Fatalf("%+v", ls)
	}
}

func TestAStalledNotaryRaisesTheAlertAndRecovers(t *testing.T) {
	e := newEnv(t)
	e.pub.publish(5, e.clk.Now())
	e.pass()
	e.notary.mu.Lock()
	e.notary.down = true
	e.notary.mu.Unlock()
	e.pass()
	if st := e.svc.Status(); st.NodeError == "" || st.Node != nil {
		t.Fatalf("%+v", st)
	}
	if e.alerts.severity(AlertStalled) != "" {
		t.Fatal("an alert after one failed pass")
	}
	e.clk.Add(StallAfter + time.Second)
	e.pass()
	if e.alerts.severity(AlertStalled) != "warning" {
		t.Fatal("no alert after the grace")
	}
	e.notary.mu.Lock()
	e.notary.down = false
	e.notary.mu.Unlock()
	e.pass()
	if e.alerts.severity(AlertStalled) != "" {
		t.Fatal("the alert stayed after the notary came back")
	}
	// a node that answers with the same height as before is a halt
	e.notary.mu.Lock()
	e.notary.stuck = true
	e.notary.mu.Unlock()
	e.pass()
	e.clk.Add(StallAfter + time.Second)
	e.pass()
	if e.alerts.severity(AlertStalled) != "warning" || e.svc.Status().NodeError != "no new block since the last check" {
		t.Fatalf("a halted chain: %+v", e.svc.Status())
	}
}

func TestAFrozenLogIsNotSubmitted(t *testing.T) {
	e := newEnv(t)
	e.pub.publish(5, e.clk.Now())
	cp := e.pub.latest()
	if err := e.pub.store.SetState(bg, 1, e.pub.log.ID, ledgerpub.StateActive, fmt.Sprintf("epoch-closing 5:%x", cp.Root)); err != nil {
		t.Fatal(err)
	}
	e.pass()
	if len(e.notary.txs) != 0 {
		t.Fatal("a frozen log was submitted: the notary would be taken past the head the witnesses hold")
	}
}

func TestAPassOfADeposedLeaderStoresNothing(t *testing.T) {
	e := newEnv(t)
	e.pub.publish(5, e.clk.Now())
	err := e.svc.jobPass(bg, 2) // the store accepts only term 1
	if err == nil || err != scheduler.ErrDeposed {
		t.Fatalf("%v", err)
	}
	if _, perr := e.store.Proof(bg, e.pub.log.ID); perr != ErrNotFound {
		t.Fatalf("a proof was stored under a term that is not the leader's: %v", perr)
	}
}

func TestAProofThatIsForAnotherLogIsNotStored(t *testing.T) {
	e := newEnv(t)
	e.pub.publish(5, e.clk.Now())
	e.notary.notYet = true
	e.pass()
	if _, err := e.store.Proof(bg, e.pub.log.ID); err != ErrNotFound {
		t.Fatalf("a proof that does not exist yet was stored: %v", err)
	}
	if e.logState().Phase != PhaseCurrent {
		t.Fatal("a missing proof is not a problem of the log: the next pass has it")
	}
	e.notary.notYet = false
	e.pass()
	if _, err := e.store.Proof(bg, e.pub.log.ID); err != nil {
		t.Fatalf("the proof of the next pass: %v", err)
	}
}

func TestSourceOfServesOnlyTheProofOfTheServedSize(t *testing.T) {
	st := NewMemStore(1)
	if err := st.PutProof(bg, 1, Proof{LogID: 3, Size: 8, Height: 4, Data: []byte(`{"a":1}`)}); err != nil {
		t.Fatal(err)
	}
	src := SourceOf(st)
	if d, ok, err := src(bg, 3, 8); err != nil || !ok || string(d) != `{"a":1}` {
		t.Fatalf("%q %v %v", d, ok, err)
	}
	if _, ok, _ := src(bg, 3, 9); ok {
		t.Fatal("the proof of size 8 was served with the checkpoint of size 9")
	}
	if _, ok, _ := src(bg, 4, 8); ok {
		t.Fatal("the proof of another log")
	}
	// a smaller size never replaces a larger one
	if err := st.PutProof(bg, 1, Proof{LogID: 3, Size: 5, Data: []byte(`{"b":1}`)}); err != nil {
		t.Fatal(err)
	}
	if p, _ := st.Proof(bg, 3); p.Size != 8 {
		t.Fatalf("a rollback of the stored proof: %+v", p)
	}
}

func TestSubmitTxBytes(t *testing.T) {
	var h1, h2 [32]byte
	h1[0], h2[31] = 1, 2
	got := string(SubmitTx(5, [][32]byte{h1, h2}, []byte("note")))
	want := `{"v":1,"kind":"submit","old":5,"proof":["` + base64.StdEncoding.EncodeToString(h1[:]) + `","` + base64.StdEncoding.EncodeToString(h2[:]) + `"],"note":"bm90ZQ=="}`
	if got != want {
		t.Fatalf("%s\n%s", got, want)
	}
	// the first submission of a log has no old size and no proof: the members are left out, as the notary's own encoder does
	if got := string(SubmitTx(0, nil, []byte("note"))); got != `{"v":1,"kind":"submit","note":"bm90ZQ=="}` {
		t.Fatal(got)
	}
}

func TestCheckBase(t *testing.T) {
	for _, ok := range []string{"http://127.0.0.1:26658", "http://localhost:1", "http://[::1]:1", "https://notary.example:443/"} {
		if _, err := CheckBase(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "127.0.0.1:26658", "ftp://x:1", "http://x", "http://u@x:1", "http://x:1/path", "http://x:1?q=1", "http://x:1#f", "http://notary.example:1", "http://10.0.0.5:26658"} {
		if _, err := CheckBase(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestClientRefusesWhatItCannotUse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/status":
			_, _ = w.Write([]byte(`not json`))
		case "/v1/proof":
			_, _ = w.Write([]byte(`not json`))
		case "/v1/logs":
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		}
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL}
	if _, err := c.Status(bg); err == nil {
		t.Error("a status that is not JSON")
	}
	if _, err := c.Proof(bg, "o", 1, 0); err == nil {
		t.Error("a proof that is not JSON")
	}
	if _, err := c.Logs(bg); err == nil {
		t.Error("a redirect was followed")
	}
}

// proofEntry is the state a proof's entry claims.
type proofEntry struct {
	Size         uint64
	Root         string
	Epoch        int
	Closed       bool
	Equivocating bool
}

// entry is the leaf of a registration proof for the log: "L", the origin and the JSON of the entry, as the registry writes it.
func (f *fakeNotary) entry(origin string, l *regLog) []byte {
	e := proofEntry{Size: l.size, Root: l.root, Epoch: 1}
	if f.proofAs != nil {
		e = *f.proofAs
	}
	st := map[string]any{"origin": origin, "size": e.Size, "root": e.Root, "epoch": e.Epoch}
	if e.Closed {
		st["closed"] = map[string]any{"successor": "x"}
	}
	v := map[string]any{"origin": origin, "state": st, "height": 3}
	if e.Equivocating {
		v["equivocation"] = map[string]any{"a": 1}
	}
	b, _ := json.Marshal(v)
	return append([]byte("L\x00"+origin+"\x00"), b...)
}

// Review M1: the notary answers a proof request with its newest head. A proof whose entry is not exactly this checkpoint is never stored.
func TestAProofThatIsNotForThisCheckpointIsNotStored(t *testing.T) {
	good := func(e *env) proofEntry {
		cp := e.pub.latest()
		return proofEntry{Size: uint64(cp.Size), Root: base64.StdEncoding.EncodeToString(cp.Root), Epoch: 1}
	}
	for name, mod := range map[string]func(p *proofEntry){
		"a larger head":     func(p *proofEntry) { p.Size += 3 },
		"another root":      func(p *proofEntry) { p.Root = base64.StdEncoding.EncodeToString(make([]byte, 32)) },
		"another epoch":     func(p *proofEntry) { p.Epoch = 2 },
		"a closed log":      func(p *proofEntry) { p.Closed = true },
		"recorded evidence": func(p *proofEntry) { p.Equivocating = true },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.pub.publish(5, e.clk.Now())
			bad := good(e)
			mod(&bad)
			e.notary.proofAs = &bad
			_ = e.svc.jobPass(bg, e.term)
			if _, err := e.store.Proof(bg, e.pub.log.ID); err != ErrNotFound {
				t.Fatalf("a proof for another head was stored: %v", err)
			}
			g := good(e)
			e.notary.proofAs = &g
			e.clk.Add(2 * Every)
			e.pass()
			if p, err := e.store.Proof(bg, e.pub.log.ID); err != nil || p.Size != 5 {
				t.Fatalf("the proof of this checkpoint: %+v %v", p, err)
			}
		})
	}
}

// Review M2: what an earlier leader raised is not closed by a pass that saw nothing.
func TestACriticalAlertSurvivesALeaderChangeAndAnUnreachableNotary(t *testing.T) {
	e := newEnv(t)
	e.pub.publish(5, e.clk.Now())
	cp := e.pub.latest()
	e.notary.registered[e.pub.log.Origin].size = uint64(cp.Size)
	e.notary.registered[e.pub.log.Origin].root = base64.StdEncoding.EncodeToString(make([]byte, 32))
	e.pass()
	if e.alerts.severity(AlertEquivocation) != "critical" {
		t.Fatal("no critical alert")
	}
	// a new leader: a service with no memory, and the notary cannot be reached
	e.notary.mu.Lock()
	e.notary.down = true
	e.notary.mu.Unlock()
	svc2, err := New(Config{Store: e.store, Pub: e.pub.store, Client: func() *Client { return e.notary.client() }, Term: func() (scheduler.Term, bool) { return 1, true },
		Clock: e.clk.Now, Alert: e.alerts.alert, OpenAlerts: e.alerts.list})
	if err != nil {
		t.Fatal(err)
	}
	e.svc = svc2
	e.pass()
	if e.alerts.severity(AlertEquivocation) != "critical" {
		t.Fatal("the alert was closed by a pass that read nothing")
	}
	// the notary answers again and the histories agree: now it closes
	e.notary.mu.Lock()
	e.notary.down = false
	e.notary.registered[e.pub.log.Origin].root = base64.StdEncoding.EncodeToString(cp.Root)
	e.notary.mu.Unlock()
	e.pass()
	if e.alerts.severity(AlertEquivocation) != "" {
		t.Fatal("the alert stayed after a pass that judged the log and found it current")
	}
}

func TestARefusedAlertIsNotClosedByTheGraceOfANewLeader(t *testing.T) {
	e := newEnv(t)
	e.notary.mu.Lock()
	delete(e.notary.registered, e.pub.log.Origin)
	e.notary.mu.Unlock()
	e.pub.publish(5, e.clk.Now())
	e.pass()
	e.clk.Add(RefusedAfter + time.Second)
	e.pass()
	if e.alerts.severity(AlertRefused) != "warning" {
		t.Fatal("no alert")
	}
	svc2, _ := New(Config{Store: e.store, Pub: e.pub.store, Client: func() *Client { return e.notary.client() }, Term: func() (scheduler.Term, bool) { return 1, true },
		Clock: e.clk.Now, Alert: e.alerts.alert, OpenAlerts: e.alerts.list})
	e.svc = svc2
	e.pass() // its own grace has just begun: the open alert stays
	if e.alerts.severity(AlertRefused) != "warning" {
		t.Fatal("a new leader closed an alert that is still true")
	}
}
