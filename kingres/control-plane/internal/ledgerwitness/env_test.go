// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerwitness

import (
	"context"
	"crypto/ed25519"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerkeys"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

var bg = context.Background()

// clock is a clock the test moves.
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
	mu     sync.Mutex
	open   map[[2]string]OpenAlert
	raised []string
}

func newAlerts() *alerts { return &alerts{open: map[[2]string]OpenAlert{}} }

func (a *alerts) alert(_ context.Context, kind, severity, subject, _ string, raise bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	k := [2]string{kind, subject}
	if raise {
		a.open[k] = OpenAlert{Kind: kind, Subject: subject, Severity: severity}
		a.raised = append(a.raised, kind)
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

func (a *alerts) has(kind string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k := range a.open {
		if k[0] == kind {
			return true
		}
	}
	return false
}

// publisher builds an aggregate log in a memory store and signs its checkpoints, as a round does.
type publisher struct {
	t      *testing.T
	store  *ledgerpub.MemStore
	signer *ledgerkeys.FileSigner
	log    ledgerpub.LogRow
	n      int
	leaf   byte
}

func newPublisher(t *testing.T, leaf byte) *publisher {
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
	l, err := m.CreateLog(bg, 1, ledgerpub.LogRow{Kind: ledgerpub.KindAggregate, Database: "shop", Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	return &publisher{t: t, store: m, signer: signer, log: l, leaf: leaf}
}

// publish appends n leaves and stores the signed checkpoint.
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
		e[0], e[1], e[2] = 0x23, p.leaf, byte(p.n)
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

func (p *publisher) size() int64 {
	cp, err := p.store.LatestCheckpoint(bg, p.log.ID)
	if err != nil {
		return 0
	}
	return cp.Size
}

// fakeWitness is a witness over HTTP built on the library's decision function, with the faults a test turns on.
type fakeWitness struct {
	t    *testing.T
	name string
	priv ed25519.PrivateKey
	clk  *clock
	srv  *httptest.Server

	mu     sync.Mutex
	logs   map[string]*witness.Log
	states map[string]*witness.State
	// faults
	status   int  // when not 0, every request gets this status
	wrongKey bool // sign with another key
	wrongTxt bool // sign another text
	redirect string
	declared []string // successors declared in its configuration
	calls    int
	events   []string
}

func newFakeWitness(t *testing.T, name string, seed byte, clk *clock, pub ed25519.PublicKey, origin string) *fakeWitness {
	t.Helper()
	s := make([]byte, 32)
	for i := range s {
		s[i] = seed
	}
	w := &fakeWitness{t: t, name: name, priv: ed25519.NewKeyFromSeed(s), clk: clk, logs: map[string]*witness.Log{origin: {Origin: origin, Keys: []ed25519.PublicKey{pub}, Epochs: true}}, states: map[string]*witness.State{}}
	w.srv = httptest.NewServer(http.HandlerFunc(w.serve))
	t.Cleanup(w.srv.Close)
	return w
}

func (w *fakeWitness) vkey() string {
	c, err := witness.NewCosigner(w.name, w.priv.Public().(ed25519.PublicKey))
	if err != nil {
		w.t.Fatal(err)
	}
	return c.VKey()
}

func (w *fakeWitness) serve(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	if w.redirect != "" {
		http.Redirect(rw, r, w.redirect, http.StatusTemporaryRedirect)
		return
	}
	if w.status != 0 {
		rw.WriteHeader(w.status)
		rw.Write([]byte("SECRET-INTERNAL-SERVICE-BANNER"))
		return
	}
	if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/checkpoint") {
		for o, st := range w.states {
			if r.URL.Path == "/"+witness.OriginHash(o)+"/checkpoint" && st.Note != "" {
				_, _ = rw.Write([]byte(st.Note))
				return
			}
		}
		rw.WriteHeader(404)
		return
	}
	if r.URL.Path == witness.PathCloseLog || r.URL.Path == witness.PathCloseLogCheck {
		w.closeLog(rw, r, r.URL.Path == witness.PathCloseLogCheck)
		return
	}
	if r.URL.Path != witness.PathAddCheckpoint {
		rw.WriteHeader(404)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, witness.MaxRequestSize+1))
	req, err := witness.ParseAddRequest(body)
	if err != nil {
		rw.WriteHeader(400)
		return
	}
	d := witness.AddCheckpoint(w.logFor(req.Origin()), w.states[req.Origin()], req, w.clk.Now())
	if d.Evidence != "" {
		w.events = append(w.events, d.Evidence)
	}
	if d.Reuse {
		st := w.states[req.Origin()]
		if line, ok := witness.CosignatureLine([]byte(st.Note), w.name, witness.KeyID(w.name, w.priv.Public().(ed25519.PublicKey))); ok {
			_, _ = rw.Write([]byte(line))
			return
		}
	}
	if !d.Cosign {
		if d.ContentType != "" {
			rw.Header().Set("Content-Type", d.ContentType)
		}
		rw.WriteHeader(d.Status)
		_, _ = rw.Write(d.Body)
		return
	}
	priv, text := w.priv, d.Text
	if w.wrongKey {
		priv = ed25519.NewKeyFromSeed(make([]byte, 32))
	}
	if w.wrongTxt {
		text = append([]byte(nil), text...)
		text[len(text)-2] ^= 1
	}
	c, err := witness.Sign(priv, w.name, text, d.Next.CosignedAt)
	if err != nil {
		rw.WriteHeader(500)
		return
	}
	full, _ := witness.Attach(req.Raw, []witness.Cosignature{c})
	d.Next.Note = string(full)
	w.states[d.Next.Origin] = d.Next
	_, _ = rw.Write([]byte(c.Line()))
}

// setState replaces what the witness holds for an origin.
func (w *fakeWitness) setState(origin string, st *witness.State) {
	w.mu.Lock()
	w.states[origin] = st
	w.mu.Unlock()
}

func (w *fakeWitness) held(origin string) *witness.State {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.states[origin]
}

func (w *fakeWitness) set(f func(w *fakeWitness)) { w.mu.Lock(); f(w); w.mu.Unlock() }
func (w *fakeWitness) count() int                 { w.mu.Lock(); defer w.mu.Unlock(); return w.calls }

// env is a service over a memory store, a publisher and fake witnesses.
type env struct {
	t     *testing.T
	clk   *clock
	pub   *publisher
	store *MemStore
	al    *alerts
	svc   *Service
	hook  func(string) error
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, clk: newClock(), pub: newPublisher(t, 1), store: NewMemStore(), al: newAlerts()}
	e.store.Now = e.clk.Now
	e.pub.store.Clock = e.clk.Now
	e.svc = e.service(1)
	return e
}

func (e *env) service(term scheduler.Term) *Service {
	e.store.SetTerm(term)
	svc, err := New(Config{Store: e.store, Pub: e.pub.store, Term: func() (scheduler.Term, bool) { return term, true }, Clock: e.clk.Now, AllowPrivate: true,
		Alert: e.al.alert, OpenAlerts: e.al.list, Hook: func(p string) error {
			if e.hook != nil {
				return e.hook(p)
			}
			return nil
		}})
	if err != nil {
		e.t.Fatal(err)
	}
	return svc
}

// add makes a fake witness for the log and lists it (enabled).
func (e *env) add(name string, seed byte, enabled bool) (*fakeWitness, api.LedgerWitness) {
	e.t.Helper()
	w := newFakeWitness(e.t, name, seed, e.clk, e.pub.signer.Public(), e.pub.log.Origin)
	r, err := e.svc.Add(bg, "admin", api.LedgerWitnessCreate{Name: name, SubmissionURL: w.srv.URL, VKey: w.vkey(), Enabled: enabled})
	if err != nil {
		e.t.Fatal(err)
	}
	return w, r
}

func (e *env) pass() error { return e.svc.jobPass(bg, 1) }

// served is the checkpoint file as the publication serves it, with the cosignatures.
func (e *env) served() []byte {
	e.t.Helper()
	cs := SourceOf(e.store)
	e.pub.store.Cosignatures = ledgerpub.CosignatureSource(cs)
	o, err := e.pub.store.Object(bg, e.pub.log.Origin, "checkpoint")
	if err != nil {
		e.t.Fatal(err)
	}
	return o.Data
}

// logFor is the log as the witness follows it: the configured one with the successors the operator declared, or one that a closing statement made.
func (w *fakeWitness) logFor(origin string) *witness.Log {
	if l := w.logs[origin]; l != nil {
		c := *l
		c.Successors = w.declared
		return &c
	}
	if st := w.states[origin]; st != nil {
		if l, err := witness.LogOf(st); err == nil {
			return l
		}
	}
	return nil
}

func (w *fakeWitness) closeLog(rw http.ResponseWriter, r *http.Request, dry bool) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, witness.MaxAnswerSize+1))
	text, err := witness.NoteText(body)
	if err != nil {
		rw.WriteHeader(400)
		return
	}
	c, err := witness.ParseClosing(text)
	if err != nil {
		rw.WriteHeader(400)
		return
	}
	d := witness.CloseLog(w.logFor(c.Old), w.states[c.Old], w.states[c.New], body, w.clk.Now())
	if dry {
		if d.Status == 200 && d.Next != nil {
			_, _ = rw.Write([]byte(witness.CheckWouldRecord + "\n"))
		} else if d.Status == 200 {
			_, _ = rw.Write([]byte(witness.CheckAlreadyRecorded + "\n"))
		} else {
			rw.WriteHeader(d.Status)
		}
		return
	}
	if d.Next != nil {
		w.states[d.Next.Origin] = d.Next
	}
	if d.Also != nil {
		w.states[d.Also.Origin] = d.Also
	}
	rw.WriteHeader(d.Status)
	_, _ = rw.Write([]byte(d.Reason + "\n"))
}
