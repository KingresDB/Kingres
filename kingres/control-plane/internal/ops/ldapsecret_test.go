// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// ---- the fakes: servers with real sealed stores, one leader, a memory record, a memory alert sink

type secRecords struct {
	mu sync.Mutex
	m  map[string]secretRecord
}

func (r *secRecords) get(_ context.Context, id string) (secretRecord, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.m[id]
	return v, ok, nil
}
func (r *secRecords) put(_ context.Context, v secretRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.m[v.ID] = v
	return nil
}
func (r *secRecords) list(context.Context) ([]secretRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []secretRecord
	for _, v := range r.m {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

type secAlerts struct {
	mu   sync.Mutex
	open map[partsched.OpenAlert]string
}

func (a *secAlerts) Open(_ context.Context, kinds []string) ([]partsched.OpenAlert, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []partsched.OpenAlert
	for k := range a.open {
		for _, kk := range kinds {
			if k.Kind == kk {
				out = append(out, k)
			}
		}
	}
	return out, nil
}
func (a *secAlerts) Raise(_ context.Context, kind, _, subject, msg string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.open[partsched.OpenAlert{Kind: kind, Subject: subject}] = msg
	return nil
}
func (a *secAlerts) Clear(_ context.Context, kind, subject string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.open, partsched.OpenAlert{Kind: kind, Subject: subject})
	return nil
}

type secFanout struct {
	mu      sync.Mutex
	applied []string
}

func (f *secFanout) Others(context.Context) ([]OtherServer, error) { return nil, nil }
func (f *secFanout) Apply(_ context.Context, server, kind string, _ any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied = append(f.applied, server+" "+kind)
	return nil
}
func (f *secFanout) Register(context.Context, string, OtherServer) error { return nil }

type secWorld struct {
	t       *testing.T
	leader  *Ops
	ops     map[string]*Ops
	members []string
	down    map[string]bool
	recs    *secRecords
	alerts  *secAlerts
	fan     *secFanout
	eng     *task.Engine
	rules   []api.NetworkAccessRule
	block   chan struct{} // when set, an install on any server waits for it
	logbuf  *strings.Builder
}

type secFakeNode struct {
	w      *secWorld
	server string
}

func (n secFakeNode) check() error {
	if n.w.down[n.server] {
		return fmt.Errorf("server %s: %w", n.server, errUnreachableHost)
	}
	return nil
}
func (n secFakeNode) State(_ context.Context, id string) (SecretLocalState, error) {
	if err := n.check(); err != nil {
		return SecretLocalState{}, err
	}
	return n.w.ops[n.server].SecretStateLocal(id)
}
func (n secFakeNode) Install(_ context.Context, w SecretWire) error {
	if err := n.check(); err != nil {
		return err
	}
	if n.w.block != nil {
		<-n.w.block
	}
	return n.w.ops[n.server].SecretInstallLocal(w)
}
func (n secFakeNode) Promote(_ context.Context, id string, gen int64) error {
	if err := n.check(); err != nil {
		return err
	}
	return n.w.ops[n.server].SecretPromoteLocal(id, gen)
}
func (n secFakeNode) Delete(_ context.Context, id string, gen int64) error {
	if err := n.check(); err != nil {
		return err
	}
	return n.w.ops[n.server].SecretDeleteLocal(id, gen)
}
func (n secFakeNode) Fetch(_ context.Context, id, kind string) (SecretWire, error) {
	if err := n.check(); err != nil {
		return SecretWire{}, err
	}
	return n.w.ops[n.server].SecretFetchLocal(id, kind)
}

func newSecWorld(t *testing.T, servers ...string) *secWorld {
	t.Helper()
	w := &secWorld{t: t, ops: map[string]*Ops{}, members: servers, down: map[string]bool{}, recs: &secRecords{m: map[string]secretRecord{}},
		alerts: &secAlerts{open: map[partsched.OpenAlert]string{}}, fan: &secFanout{}, logbuf: &strings.Builder{}}
	log := slog.New(slog.NewTextHandler(w.logbuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	for _, s := range servers {
		st, err := secretstore.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		w.ops[s] = &Ops{ServerHost: s, SecretStore: st, Log: log}
	}
	l := w.ops[servers[0]]
	l.Fanout, l.Alerts = w.fan, w.alerts
	for _, o := range w.ops {
		o.secretRecordsOverride = w.recs
		o.secretNodeOverride = func(server string) secretNode { return secFakeNode{w, server} }
		o.secretMembersOverride = func(context.Context) []string {
			// this server first, the others in order
			out := []string{o.ServerHost}
			for _, m := range w.members {
				if m != o.ServerHost {
					out = append(out, m)
				}
			}
			return out
		}
		o.hostFactsOverride = func(_ context.Context, s string) (api.ServerPackageState, error) {
			if w.down[s] {
				return api.ServerPackageState{}, errUnreachableHost
			}
			return api.ServerPackageState{ServerID: s, LdapTLS: api.LdapTLSState{Verified: true, Request: "demand"}}, nil
		}
		o.rulesOverride = func(context.Context) ([]api.NetworkAccessRule, error) { return w.rules, nil }
	}
	eng, err := task.NewEngine(task.NewMemStore(), l.secretDefinitions(), task.Options{Holder: "h", Poll: time.Millisecond, Lease: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	l.SetEngine(eng)
	w.eng = eng
	l.ldapGuardOverride = &secGuard{}
	return w
}

func (w *secWorld) wait(tk task.Task, err error) task.Task {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
	// a deadline, not a count of polls: every step writes and syncs files, which takes seconds on a loaded Windows disk
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); {
		got, _ := w.eng.Get(context.Background(), tk.ID)
		if got.State == task.Done || got.State == task.Failed {
			return got
		}
		time.Sleep(2 * time.Millisecond)
	}
	w.t.Fatal("the task did not end")
	return tk
}

func (w *secWorld) must(tk task.Task, err error) {
	w.t.Helper()
	got := w.wait(tk, err)
	if got.State != task.Done {
		w.t.Fatalf("task %s ended %s: %v", got.Kind, got.State, got.Error)
	}
}

func secReq(pw string) api.LdapBindSecretWriteRequest {
	return api.LdapBindSecretWriteRequest{Password: secretstore.NewPassword(pw), Servers: []string{"ldap.example.org"}, BindDN: "cn=svc,dc=example,dc=org", BaseDN: "ou=people,dc=example,dc=org", AcknowledgeClearPassword: true}
}

func (w *secWorld) stage(id, pw string) {
	w.t.Helper()
	w.must(w.leaderOps().StageLdapBindSecret(context.Background(), "alice", id, secReq(pw)))
}
func (w *secWorld) activate(id string, gen int64) {
	w.t.Helper()
	w.must(w.leaderOps().ActivateLdapBindSecret(context.Background(), "alice", id, gen))
}
func (w *secWorld) leaderOps() *Ops { return w.ops[w.members[0]] }

func (w *secWorld) activePW(server, id string) (int64, string) {
	_, _, pw, err := w.ops[server].SecretStore.Active(id)
	if err != nil {
		return 0, "-"
	}
	st, _ := w.ops[server].SecretStore.Status(id)
	return st.ActiveGen, pw.Reveal()
}

func secProblemCode(err error) problem.Code {
	var p *problem.Problem
	if errors.As(err, &p) {
		return p.Code
	}
	return ""
}

// ---- tests

func TestRotationKeepsTheOldPasswordUntilActivation(t *testing.T) {
	w := newSecWorld(t, "a", "b", "c")
	w.stage("dir", "pw-one")
	// staged only: nothing is rendered yet on any server
	for _, s := range w.members {
		if g, _ := w.activePW(s, "dir"); g != 0 {
			t.Fatalf("%s rendered a staged password", s)
		}
	}
	rec, _, _ := w.recs.get(context.Background(), "dir")
	w.activate("dir", rec.StagedGen)
	for _, s := range w.members {
		if g, pw := w.activePW(s, "dir"); g != 1 || pw != "pw-one" {
			t.Fatalf("%s: %d %s", s, g, pw)
		}
	}
	// the rotation: the old password is still the active one on every server, and the render hook was not called for the stage
	w.fan.applied = nil
	w.stage("dir", "pw-two")
	for _, s := range w.members {
		if g, pw := w.activePW(s, "dir"); g != 1 || pw != "pw-one" {
			t.Fatalf("after the stage %s: %d %s", s, g, pw)
		}
	}
	if len(w.fan.applied) != 0 {
		t.Fatalf("the stage rendered: %v", w.fan.applied)
	}
	rec, _, _ = w.recs.get(context.Background(), "dir")
	if rec.ActiveGen != 1 || rec.StagedGen != 2 {
		t.Fatalf("%+v", rec)
	}
	w.activate("dir", 2)
	for _, s := range w.members {
		if g, pw := w.activePW(s, "dir"); g != 2 || pw != "pw-two" {
			t.Fatalf("after the activation %s: %d %s", s, g, pw)
		}
	}
	if len(w.fan.applied) != 2 {
		t.Fatalf("the activation renders on the others: %v", w.fan.applied)
	}
	if rec, _, _ = w.recs.get(context.Background(), "dir"); rec.ActiveGen != 2 || rec.StagedGen != 0 {
		t.Fatalf("%+v", rec)
	}
}

func TestActivationRefusals(t *testing.T) {
	w := newSecWorld(t, "a", "b", "c")
	w.stage("dir", "pw-one") // generation 1
	ctx := context.Background()
	// a server that is down: refused, and the answer names it
	w.down["c"] = true
	_, err := w.leaderOps().ActivateLdapBindSecret(ctx, "alice", "dir", 1)
	if secProblemCode(err) != problem.SecretServersUnavailable || !strings.Contains(err.Error(), "c") {
		t.Fatalf("%v", err)
	}
	w.down["c"] = false
	// stage 2, then activate 1: the staged generation is 2 everywhere (stage 7, stage 8, activate 7 is refused)
	w.stage("dir", "pw-two")
	_, err = w.leaderOps().ActivateLdapBindSecret(ctx, "alice", "dir", 1)
	if secProblemCode(err) != problem.SecretGenerationMismatch {
		t.Fatalf("%v", err)
	}
	// a server that lacks the staged generation is named
	if err := w.ops["b"].SecretStore.Delete("dir", 0); err != nil {
		t.Fatal(err)
	}
	_, err = w.leaderOps().ActivateLdapBindSecret(ctx, "alice", "dir", 2)
	if secProblemCode(err) != problem.SecretServersUnavailable || !strings.Contains(err.Error(), "b") {
		t.Fatalf("%v", err)
	}
	// no such reference
	if _, err = w.leaderOps().ActivateLdapBindSecret(ctx, "alice", "nope", 1); secProblemCode(err) != problem.NotFound {
		t.Fatalf("%v", err)
	}
}

func TestMembershipChangedAtActivationIsRefused(t *testing.T) {
	w := newSecWorld(t, "a", "b")
	w.stage("dir", "pw")
	l := w.leaderOps()
	l.secretMembersOverride = func(context.Context) []string { return []string{"a", "b", "d"} } // d is added after the call began
	p := ldapSecretParams{ID: "dir", Generation: 1, Members: []string{"a", "b"}, Others: []string{"b"}}
	in, _ := json.Marshal(p)
	tk := w.wait(l.startActivateForTest(t, p, in))
	if tk.State != task.Failed || !strings.Contains(fmt.Sprint(tk.Error), "d") {
		t.Fatalf("%s %v", tk.State, tk.Error)
	}
	if g, _ := w.activePW("a", "dir"); g != 0 {
		t.Fatal("a promotion was made after the membership changed")
	}
}

func (o *Ops) startActivateForTest(t *testing.T, p ldapSecretParams, _ []byte) (task.Task, error) {
	return o.startSecretTask(context.Background(), KindLdapSecretActivate, p.ID, p, "alice", nil)
}

func TestRotationResumes(t *testing.T) {
	w := newSecWorld(t, "a", "b", "c")
	w.stage("dir", "pw-one")
	w.activate("dir", 1)
	// a leader killed between the staging on two servers: a and b hold 2, c does not, and no record says so
	tup, _ := secretstore.ParseCanonical(secMustCanon(t, "dir"))
	for _, s := range []string{"a", "b"} {
		if err := w.ops[s].SecretStore.Stage(tup, 2, secretstore.NewPassword("half")); err != nil {
			t.Fatal(err)
		}
	}
	// the next call takes a generation above the half-distributed one and every server converges on it
	w.stage("dir", "pw-three")
	for _, s := range w.members {
		st, _ := w.ops[s].SecretStore.Status("dir")
		if st.StagedGen != 3 || st.ActiveGen != 1 {
			t.Fatalf("%s %+v", s, st)
		}
	}
	w.activate("dir", 3)
	for _, s := range w.members {
		if g, pw := w.activePW(s, "dir"); g != 3 || pw != "pw-three" {
			t.Fatalf("%s %d %s", s, g, pw)
		}
	}
	// a leader killed between the activation of the record and the last render: the repeated call completes it
	w.stage("dir", "pw-four")
	_ = w.ops["a"].SecretStore.Promote("dir", 4) // only the local server was promoted
	w.activate("dir", 4)
	for _, s := range w.members {
		if g, _ := w.activePW(s, "dir"); g != 4 {
			t.Fatalf("%s %d", s, g)
		}
	}
}

func secMustCanon(t *testing.T, id string) string {
	t.Helper()
	tp, err := tupleOf(id, secReq("x"))
	if err != nil {
		t.Fatal(err)
	}
	c, _ := tp.Canonical()
	return c
}

func TestNoTupleChangeOnAReference(t *testing.T) {
	w := newSecWorld(t, "a", "b")
	w.stage("dir", "pw")
	for _, withPassword := range []bool{true, false} {
		r := secReq("pw2")
		r.Servers = []string{"evil.example.org"}
		if !withPassword {
			r.Password = secretstore.NewPassword("pw")
		}
		_, err := w.leaderOps().StageLdapBindSecret(context.Background(), "alice", "dir", r)
		var p *problem.Problem
		if !errors.As(err, &p) || p.Status != 422 || !strings.Contains(secJSON(p), "new reference name") {
			t.Fatalf("%v %v", err, p)
		}
	}
	// the canonical forms compare equal: an upper-case host and the explicit default port are the same tuple
	r := secReq("pw2")
	r.Servers, r.Port = []string{"LDAP.Example.org"}, 636
	w.must(w.leaderOps().StageLdapBindSecret(context.Background(), "alice", "dir", r))
}

func TestConcurrentSetCallsMakeOneGeneration(t *testing.T) {
	w := newSecWorld(t, "a", "b")
	w.block = make(chan struct{})
	ctx := context.Background()
	first, err := w.leaderOps().StageLdapBindSecret(ctx, "alice", "dir", secReq("one"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.leaderOps().StageLdapBindSecret(ctx, "alice", "dir", secReq("two"))
	if !errors.Is(err, task.ErrSubjectBusy) {
		t.Fatalf("the second call must be refused by the subject exclusion: %v", err)
	}
	close(w.block)
	w.must(first, nil)
	for _, s := range w.members {
		if st, _ := w.ops[s].SecretStore.Status("dir"); st.StagedGen != 1 {
			t.Fatalf("%s %+v", s, st)
		}
	}
}

func TestCatchUpPromotionAndFetchOfBothSlots(t *testing.T) {
	w := newSecWorld(t, "a", "b", "c")
	w.stage("dir", "pw-one")
	w.activate("dir", 1)
	w.stage("dir", "pw-two") // staged 2 on all, active 1
	// c was down at the activation of 2: the others and the record are at 2
	w.down["c"] = true
	for _, s := range []string{"a", "b"} {
		_ = w.ops[s].SecretStore.Promote("dir", 2)
	}
	rec, _, _ := w.recs.get(context.Background(), "dir")
	rec.ActiveGen, rec.StagedGen = 2, 0
	_ = w.recs.put(context.Background(), rec)
	w.down["c"] = false
	// c holds staged 2 and active 1: the reconcile promotes without a new call
	// (no holder answers: only the promotion of the staged slot can bring c up to date)
	w.down["a"], w.down["b"] = true, true
	if ch, err := w.ops["c"].ReconcileSecrets(context.Background()); err != nil || !ch {
		t.Fatalf("%v %v", ch, err)
	}
	if g, pw := w.activePW("c", "dir"); g != 2 || pw != "pw-two" {
		t.Fatalf("%d %s", g, pw)
	}
	w.down["a"], w.down["b"] = false, false
	// a server that joins between stage and activation fetches both slots
	w.stage("dir", "pw-three")
	st, err := secretstore.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := &Ops{ServerHost: "d", SecretStore: st, Log: w.leaderOps().Log, secretRecordsOverride: w.recs, rulesOverride: w.leaderOps().rulesOverride}
	w.ops["d"], w.members = d, append(w.members, "d")
	d.secretNodeOverride = func(s string) secretNode { return secFakeNode{w, s} }
	d.secretMembersOverride = func(context.Context) []string { return []string{"d", "a", "b", "c"} }
	if _, err := d.ReconcileSecrets(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s, _ := st.Status("dir"); s.ActiveGen != 2 || s.StagedGen != 3 {
		t.Fatalf("a joined server must hold both slots: %+v", s)
	}
	if g, pw := w.activePW("d", "dir"); g != 2 || pw != "pw-two" {
		t.Fatalf("%d %s", g, pw)
	}
}

func TestDeleteLeavesATombstoneAndTheReminder(t *testing.T) {
	w := newSecWorld(t, "a", "b", "c")
	ctx := context.Background()
	w.stage("dir", "pw-one")
	w.activate("dir", 1)
	// refused while a rule references the secret
	w.rules = []api.NetworkAccessRule{{Type: "hostssl", Method: "ldap", Options: &api.NetworkRuleOptions{BindPasswordRef: "dir"}}}
	if _, err := w.leaderOps().DeleteLdapBindSecret(ctx, "alice", "dir"); secProblemCode(err) != problem.SecretInUse {
		t.Fatalf("%v", err)
	}
	w.rules = nil
	w.down["c"] = true // c is down during the delete
	w.must(w.leaderOps().DeleteLdapBindSecret(ctx, "alice", "dir"))
	for _, s := range []string{"a", "b"} {
		if st, _ := w.ops[s].SecretStore.Status("dir"); st.ActiveGen != 0 || st.TombstoneGen < 2 {
			t.Fatalf("%s %+v", s, st)
		}
	}
	// c did not bring the old file back: its own reconcile removes it by the tombstone generation
	w.down["c"] = false
	if _, err := w.ops["c"].ReconcileSecrets(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := w.ops["c"].SecretStore.Status("dir"); st.ActiveGen != 0 || st.TombstoneGen < 2 {
		t.Fatalf("%+v", st)
	}
	// a secret made again continues above the tombstone, also on the server that was down
	w.stage("dir", "pw-new")
	for _, s := range w.members {
		if st, _ := w.ops[s].SecretStore.Status("dir"); st.StagedGen <= 2 {
			t.Fatalf("%s %+v", s, st)
		}
	}
	// the reminder stays until the confirmation; one server, then the rest
	var due []string
	for k := range w.alerts.open {
		if k.Kind == AlertLdapBindPasswordChangeDue {
			due = append(due, k.Subject)
		}
	}
	sort.Strings(due)
	if len(due) != 3 || due[0] != "secret:dir|server:a" {
		t.Fatalf("%v", due)
	}
	if res, err := w.leaderOps().ConfirmLdapBindPasswordChanged(ctx, "dir", "b"); err != nil || len(res.Cleared) != 1 || res.Cleared[0] != "b" {
		t.Fatalf("%v %v", res, err)
	}
	if res, _ := w.leaderOps().ConfirmLdapBindPasswordChanged(ctx, "dir", ""); len(res.Cleared) != 2 {
		t.Fatalf("%v", res)
	}
	// a removed server leaves the reminder of a reference that exists
	w.leaderOps().NoteServerGone(ctx, "z")
	if _, ok := w.alerts.open[partsched.OpenAlert{Kind: AlertLdapBindPasswordChangeDue, Subject: "secret:dir|server:z"}]; !ok {
		t.Fatal("no reminder for the removed server")
	}
}

// TestNoEchoOfASecret and TestSecretNeverInATaskRow: the problem bodies, the task rows, the steps and the logs hold no part of the value.
func TestNoEchoOfASecret(t *testing.T) {
	w := newSecWorld(t, "a", "b")
	ctx := context.Background()
	long := strings.Repeat("x", 300) + "TOPSECRET"
	for _, bad := range []string{"has\"quote-TOPSECRET", `back\slash-TOPSECRET`, "line\nbreak-TOPSECRET", "nul\x00-TOPSECRET", "tab\t-TOPSECRET", long} {
		_, err := w.leaderOps().StageLdapBindSecret(ctx, "alice", "dir", secReq(bad))
		if err == nil {
			t.Fatalf("%q was accepted", bad)
		}
		var p *problem.Problem
		if !errors.As(err, &p) {
			t.Fatalf("%v", err)
		}
		j, _ := json.Marshal(p)
		if strings.Contains(string(j), "TOPSECRET") || strings.Contains(err.Error(), "TOPSECRET") {
			t.Fatalf("the problem repeats the value: %s", j)
		}
	}
	if strings.Contains(w.logbuf.String(), "TOPSECRET") {
		t.Fatal("a log line holds the value")
	}
	p := secretstore.NewPassword("TOPSECRET")
	if strings.Contains(fmt.Sprintf("%v %+v %#v %q", secReq("TOPSECRET"), secReq("TOPSECRET"), secReq("TOPSECRET"), p), "TOPSECRET") {
		t.Fatal("a verb printed the value")
	}
	sw := SecretWire{ID: "x", Kind: "staged", Gen: 1, Password: "TOPSECRET"}
	if strings.Contains(fmt.Sprintf("%v %+v %#v %s", sw, sw, sw, sw), "TOPSECRET") {
		t.Fatal("the wire slot printed the value")
	}
}

func TestSecretNeverInATaskRow(t *testing.T) {
	w := newSecWorld(t, "a", "b", "c")
	ctx := context.Background()
	tk := w.wait(w.leaderOps().StageLdapBindSecret(ctx, "alice", "dir", secReq("TOPSECRET-pw")))
	if tk.State != task.Done {
		t.Fatalf("%s %v", tk.State, tk.Error)
	}
	w.activate("dir", 1)
	all, _ := w.eng.List(ctx, 50)
	for _, x := range all {
		j, _ := json.Marshal(x)
		if strings.Contains(string(j), "TOPSECRET") {
			t.Fatalf("a task row holds the password: %s", j)
		}
	}
	if strings.Contains(w.logbuf.String(), "TOPSECRET") {
		t.Fatal("a log holds the password")
	}
	// a failed call: a server refuses with an error that carries the value; it never reaches the task
	w.leaderOps().secretNodeOverride = func(s string) secretNode {
		if s == "b" {
			return badNode{secFakeNode{w, s}}
		}
		return secFakeNode{w, s}
	}
	tk = w.wait(w.leaderOps().StageLdapBindSecret(ctx, "alice", "dir2", secReq("TOPSECRET-pw")))
	j, _ := json.Marshal(tk)
	if strings.Contains(string(j), "TOPSECRET") {
		t.Fatalf("%s", j)
	}
	if got := scrubSecret(errors.New("rejected TOPSECRET-pw by the store"), "TOPSECRET-pw"); strings.Contains(got.Error(), "TOPSECRET") {
		t.Fatalf("%v", got)
	}
}

func TestBindDnAndTlsRefusals(t *testing.T) {
	w := newSecWorld(t, "a", "b")
	ctx := context.Background()
	r := secReq("pw")
	r.AcknowledgeClearPassword = false
	if _, err := w.leaderOps().StageLdapBindSecret(ctx, "alice", "dir", r); secProblemCode(err) != problem.Unprocessable {
		t.Fatalf("an unacknowledged exposure: %v", err)
	}
	r = secReq("pw")
	r.Scheme = "ldap" // plain ldap without startTls
	if _, err := w.leaderOps().StageLdapBindSecret(ctx, "alice", "dir", r); err == nil {
		t.Fatal("plain ldap accepted")
	}
	r.Scheme, r.StartTLS = "ldaps", true
	if _, err := w.leaderOps().StageLdapBindSecret(ctx, "alice", "dir", r); err == nil {
		t.Fatal("ldaps with startTls accepted")
	}
	// a server whose LDAP client does not verify the certificate: refused, named
	w.leaderOps().hostFactsOverride = func(_ context.Context, s string) (api.ServerPackageState, error) {
		return api.ServerPackageState{LdapTLS: api.LdapTLSState{Verified: s != "b", Request: "never"}}, nil
	}
	_, err := w.leaderOps().StageLdapBindSecret(ctx, "alice", "dir", secReq("pw"))
	var p *problem.Problem
	if !errors.As(err, &p) || p.Status != 422 || !strings.Contains(p.Detail, "b") {
		t.Fatalf("%v", err)
	}
	if _, err := w.leaderOps().StageLdapBindSecret(ctx, "alice", "bad/id", secReq("pw")); err == nil {
		t.Fatal("an unsafe name was accepted")
	}
}

func TestStaleServerAlert(t *testing.T) {
	w := newSecWorld(t, "a", "b", "c")
	ctx := context.Background()
	w.stage("dir", "pw-one")
	w.activate("dir", 1)
	// c loses its file: it is stale, the alert is critical and names it; it clears when c is current again
	_ = w.ops["c"].SecretStore.Delete("dir", 0)
	if err := w.leaderOps().CheckSecretAlerts(ctx, w.alerts); err != nil {
		t.Fatal(err)
	}
	key := partsched.OpenAlert{Kind: AlertLdapBindSecretStale, Subject: "server:c|secret:dir"}
	if _, ok := w.alerts.open[key]; !ok || len(w.alerts.open) != 1 {
		t.Fatalf("%v", w.alerts.open)
	}
	// a server that cannot be read leaves the alert as it is
	w.down["c"] = true
	_ = w.leaderOps().CheckSecretAlerts(ctx, w.alerts)
	if _, ok := w.alerts.open[key]; !ok {
		t.Fatal("cleared for a server that was not read")
	}
	w.down["c"] = false
	// the tombstone of c would need a new generation: bring it back by a fresh reference instead
	_ = w.ops["c"].SecretStore.Delete("dir", 0)
	rec, _, _ := w.recs.get(ctx, "dir")
	rec.ActiveGen = 0
	_ = w.recs.put(ctx, rec)
	_ = w.leaderOps().CheckSecretAlerts(ctx, w.alerts)
	if _, ok := w.alerts.open[key]; ok {
		t.Fatal("an unactivated secret is not stale")
	}
}

func TestListAndStatusAreMetadataOnly(t *testing.T) {
	w := newSecWorld(t, "a", "b")
	w.stage("dir", "TOPSECRET-pw")
	w.activate("dir", 1)
	ctx := context.Background()
	st, err := w.leaderOps().GetLdapBindSecretStatus(ctx, "dir")
	if err != nil || st.ActiveGeneration != 1 || len(st.Servers) != 2 || st.Servers[0].State != api.SecretCurrent {
		t.Fatalf("%+v %v", st, err)
	}
	lst, _ := w.leaderOps().ListLdapBindSecrets(ctx)
	for _, v := range []any{st, lst} {
		j, _ := json.Marshal(v)
		if strings.Contains(string(j), "TOPSECRET") || strings.Contains(strings.ToLower(string(j)), "password\"") {
			t.Fatalf("%s", j)
		}
	}
	if _, err := w.leaderOps().GetLdapBindSecretStatus(ctx, "none"); secProblemCode(err) != problem.NotFound {
		t.Fatalf("%v", err)
	}
}

type secGuard struct {
	rejected, restored, applied int
	hasReject                   bool
}

func (g *secGuard) RejectLdapRules(context.Context) (int, error) {
	g.rejected++
	g.hasReject = true
	return 1, nil
}
func (g *secGuard) HasLdapReject() bool { return g.hasReject }
func (g *secGuard) ApplyRules(context.Context, []api.NetworkAccessRule, bool) error {
	g.applied++
	g.hasReject = false
	return nil
}

// TestLdapTlsRecheck: a value turns the rules at once; one failed read does not and two in a row do; verified again restores; a check that cannot read the
// record leaves the file reject.
func TestLdapTlsRecheck(t *testing.T) {
	o := &Ops{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	g := &secGuard{}
	o.ldapGuardOverride = g
	o.rulesOverride = func(context.Context) ([]api.NetworkAccessRule, error) { return nil, nil }
	tls := api.LdapTLSState{Verified: true, Request: "demand"}
	o.HostFacts = func() api.ServerPackageState { return api.ServerPackageState{LdapTLS: tls} }
	ctx := context.Background()
	if ch, _ := o.RecheckLdapTLS(ctx); ch || !o.LdapVerified() {
		t.Fatal("verified must change nothing")
	}
	tls = api.LdapTLSState{Request: "unreadable"}
	if ch, _ := o.RecheckLdapTLS(ctx); ch || !o.LdapVerified() || g.rejected != 0 {
		t.Fatal("one failed read must not reject")
	}
	if ch, _ := o.RecheckLdapTLS(ctx); !ch || o.LdapVerified() || g.rejected != 1 {
		t.Fatal("two failed reads in a row must reject")
	}
	tls = api.LdapTLSState{Verified: true, Request: "demand"}
	// while a restore holds the server the stored rules are not written back; the file stays reject
	o.RestoreUnderWay = func() (bool, error) { return true, nil }
	if ch, err := o.RecheckLdapTLS(ctx); ch || err != nil || g.applied != 0 || !g.hasReject {
		t.Fatalf("a restore was not waited for: %v %v %+v", ch, err, g)
	}
	o.RestoreUnderWay = nil
	if _, _ = o.RecheckLdapTLS(ctx); !o.LdapVerified() || g.applied != 1 {
		t.Fatalf("restore: %+v", g)
	}
	// a value rejects at once, and the failed-read counter starts again
	tls = api.LdapTLSState{Request: "never"}
	if ch, _ := o.RecheckLdapTLS(ctx); !ch || o.LdapVerified() {
		t.Fatal("never must reject at once")
	}
	// the record cannot be read: the restore does not happen
	o.rulesOverride = func(context.Context) ([]api.NetworkAccessRule, error) { return nil, errors.New("database down") }
	tls = api.LdapTLSState{Verified: true, Request: "demand"}
	if _, err := o.RecheckLdapTLS(ctx); err == nil || !g.hasReject {
		t.Fatal("with the database down the file must stay reject")
	}
}

func secJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

// badNode refuses an install with an error that carries the password (what a remote layer might echo).
type badNode struct{ secFakeNode }

func (badNode) Install(_ context.Context, w SecretWire) error {
	return &peerclient.APIError{Status: 422, Code: "secret_refused", Message: "the store said no to " + string(w.Password)}
}

// TestLdapTlsFailsClosedWithoutAState: a server whose TLS state cannot be established (no facts reader, a missing state) is unverified and its ldap rules are
// rejected; only a verified read restores them. An older peer without the facts call is refused at the request like a server that does not verify.
func TestLdapTlsFailsClosedWithoutAState(t *testing.T) {
	ctx := context.Background()
	o := &Ops{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	g := &secGuard{}
	o.ldapGuardOverride = g
	o.rulesOverride = func(context.Context) ([]api.NetworkAccessRule, error) { return nil, nil }
	// no facts reader at all
	if o.LdapVerified() {
		t.Fatal("a server with no facts reader must not count as verified")
	}
	if ch, _ := o.RecheckLdapTLS(ctx); !ch || g.rejected != 1 {
		t.Fatal("the ldap rules were not rejected")
	}
	// a state that is missing (zero value) is unverified too
	o2 := &Ops{Log: o.Log, ldapGuardOverride: &secGuard{}, HostFacts: func() api.ServerPackageState { return api.ServerPackageState{} }}
	if o2.LdapVerified() {
		t.Fatal("a missing state must not count as verified")
	}
	// only a verified read restores
	o.HostFacts = func() api.ServerPackageState {
		return api.ServerPackageState{LdapTLS: api.LdapTLSState{Verified: true, Request: "demand"}}
	}
	if _, _ = o.RecheckLdapTLS(ctx); !o.LdapVerified() || g.applied != 1 {
		t.Fatalf("not restored: %+v", g)
	}
	// an older peer: the facts call fails, the rule set is refused
	w := ruleWorld(t)
	l := w.leaderOps()
	l.hostFactsOverride = func(_ context.Context, s string) (api.ServerPackageState, error) {
		if s == "b" {
			return api.ServerPackageState{}, errUnreachableHost
		}
		return api.ServerPackageState{BuildOptions: api.ServerBuildOptions{LDAP: true}, LdapTLS: api.LdapTLSState{Verified: true, Request: "demand"}}, nil
	}
	wantUnprocessable(t, l.checkLdapRules(ctx, []api.NetworkAccessRule{searchRule("dir", nil)}, nil), "could not be read")
}

// TestPasswordRulesAreThoseOfTheAccessFile (review of 2026-12-03): a password that the access file cannot carry (invalid UTF-8, a C1 control, U+2028 or U+2029)
// is refused at the write, so that it can never turn the rules that use it into reject rules on every server.
func TestPasswordRulesAreThoseOfTheAccessFile(t *testing.T) {
	for _, bad := range []string{"bad\xffutf8-pw", "c1\u0085control", "line\u2028separator", "para\u2029separator"} {
		if f := validatePassword(bad); f == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if f := validatePassword("a fine pass-phrase \u00e9\u4e2d"); f != nil {
		t.Errorf("a plain UTF-8 password was refused: %v", f)
	}
}
