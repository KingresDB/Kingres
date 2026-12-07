// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scram"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

type fakeUse struct {
	err   error
	calls int
	peeks int
}

func (f *fakeUse) Peek(ctx context.Context, id int64) (transferconn.Connection, transferconn.Secrets, error) {
	f.peeks++
	c, s, _ := f.Use(ctx, id)
	f.calls--
	return c, s, f.err
}

func (f *fakeUse) Use(context.Context, int64) (transferconn.Connection, transferconn.Secrets, error) {
	f.calls++
	return transferconn.Connection{ID: 4, Host: "203.0.113.5", Port: 5432, Database: "app", User: "push", SSLMode: transferconn.SSLVerifyFull}, transferconn.Secrets{transferconn.SecretPassword: []byte("login-pass")}, f.err
}

type fakeVault struct {
	err    error
	calls  int
	opens  int
	params livetransfer.RoleParams
}

func (f *fakeVault) Ensure(_ context.Context, p livetransfer.RoleParams) (string, error) {
	f.calls++
	f.params = p
	return "role-password-0123456789abcdef", f.err
}
func (f *fakeVault) Open(_ context.Context, p livetransfer.RoleParams) (string, error) {
	f.opens++
	f.params = p
	return "role-password-0123456789abcdef", f.err
}

type fakeWorld struct{ err error }

func (w fakeWorld) Plan(context.Context, liveRecord) (livePlan, error) {
	if w.err != nil {
		return livePlan{}, w.err
	}
	return livePlan{Tables: []livetransfer.Table{{Schema: "public", Name: "orders", Kind: livetransfer.KindHash}}, Groups: []livetransfer.GroupPlan{{Group: 0, Major: 18, Endpoints: []livetransfer.Endpoint{{Host: "10.0.0.1", Port: 5432}}}},
		RoleHosts: []string{"10.0.0.1"}, ClusterRoot: strings.Repeat("ab", 32), RootCert: "system"}, nil
}

type fakeTarget struct {
	answers map[string]string
	err     error
	closed  int
}

func (t *fakeTarget) Exec(context.Context, livetransfer.Stmt) error { return nil }
func (t *fakeTarget) ExecSecret(context.Context, []livetransfer.Stmt, livetransfer.Stmt) error {
	return nil
}
func (t *fakeTarget) QueryOID(context.Context, livetransfer.Stmt) (uint32, error) { return 0, nil }
func (t *fakeTarget) QueryText(_ context.Context, st livetransfer.Stmt) (string, error) {
	if t.err != nil {
		return "", t.err
	}
	for k, v := range t.answers {
		if strings.Contains(st.SQL, k) {
			return v, nil
		}
	}
	return "", nil
}
func (t *fakeTarget) Exists(context.Context, string, string) (bool, string, error) {
	return false, "", nil
}
func (t *fakeTarget) TableStates(context.Context, livetransfer.Identity) ([]livetransfer.TableState, error) {
	return nil, nil
}
func (t *fakeTarget) Sequences(context.Context, []string) ([]livetransfer.SequenceState, error) {
	return nil, nil
}
func (t *fakeTarget) TableSequences(context.Context, []string) ([]string, error) { return nil, nil }
func (t *fakeTarget) Count(context.Context, livetransfer.Table) (int64, error)   { return 0, nil }
func (t *fakeTarget) Close(context.Context)                                      { t.closed++ }

func newFactory(use *fakeUse, vault *fakeVault, world liveWorld, tgt *fakeTarget) liveFactory {
	return liveFactory{
		read: func(_ context.Context, id int64) (liveRecord, error) {
			return liveRecord{ID: id, Direction: "out", Mode: "push", Database: "app", ConnectionID: 4, NameHex: "0123abcd", ClusterID: "c1", ExpiresAt: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), Adopt: map[string]bool{"public.x": true}}, nil
		},
		conns: use, vault: vault, world: world,
		settings: func(context.Context) (api.LiveTransferSettings, error) {
			return api.LiveTransferSettings{ConnectTimeoutSeconds: 5, MaxRetainedWalBytes: 1 << 30}, nil
		},
		target: func(transferconn.Connection, transferconn.Secrets, time.Duration) liveTargetCloser { return tgt },
	}
}

func goodTarget() *fakeTarget {
	return &fakeTarget{answers: map[string]string{"server_version_num": "180003", "rolsuper": "false", "max_sync_workers": "3"}}
}

// A run is built from the record, the secrets of the store and the facts of the target: the stored password, its verifier, the target adapter and what the world said.
func TestTheFactoryBuildsTheRunFromTheRecordAndTheSecrets(t *testing.T) {
	use, vault, tgt := &fakeUse{}, &fakeVault{}, goodTarget()
	run, err := newFactory(use, vault, fakeWorld{}, tgt).Open(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if use.calls != 1 || vault.calls != 1 {
		t.Errorf("the secrets were read %d and %d times", use.calls, vault.calls)
	}
	if vault.params.TransferID != 7 || vault.params.Role != "kingres_xfer_7" || vault.params.SSLMode != "verify-full" || len(vault.params.Hosts) != 1 {
		t.Errorf("the binding of the role: %+v", vault.params)
	}
	if run.Password != "role-password-0123456789abcdef" || !strings.HasPrefix(run.Verifier, "SCRAM-SHA-256$") {
		t.Errorf("the password and its verifier: %q %q", run.Password, run.Verifier)
	}
	if _, err := scram.Parse(run.Verifier); err != nil {
		t.Errorf("the verifier does not parse: %v", err)
	}
	if run.Target != livetransfer.Target(tgt) || run.TargetMajor != 18 || run.TargetSuper || run.SyncWorkers != 3 || run.MaxRetained != 1<<30 {
		t.Errorf("the facts of the target: %d %v %d", run.TargetMajor, run.TargetSuper, run.SyncWorkers)
	}
	if run.Identity.ID != 7 || run.Identity.NameHex != "0123abcd" || run.Database != "app" || len(run.Tables) != 1 || !run.Adopt["public.x"] || run.ValidUntil.IsZero() || run.Journal == nil {
		t.Errorf("the record: %+v", run.Identity)
	}
	if strings.Contains(fmt.Sprintf("%+v %v", run, run), "role-password") {
		t.Error("the run prints the password")
	}
}

// A secret that cannot be used ends the build with the reason in the error, so that the driver can pause the transfer; nothing is connected before the secrets are read.
func TestTheFactoryKeepsTheReasonOfASecretThatCannotBeUsed(t *testing.T) {
	missing := fmt.Errorf("%w: %w", livetransfer.ErrCredentialMissing, problem.New(problem.ServiceUnavailable, "cannot be read"))
	binding := livetransfer.ClassifyCredential(fmt.Errorf("x: %w", errBindingForTest))
	for name, tc := range map[string]struct {
		use    error
		vault  error
		detail string
	}{"the login": {use: missing, detail: "credential_missing"}, "the role": {vault: binding, detail: "binding_mismatch"}} {
		tgt := goodTarget()
		f := newFactory(&fakeUse{err: tc.use}, &fakeVault{err: tc.vault}, fakeWorld{}, tgt)
		built := 0
		f.target = func(transferconn.Connection, transferconn.Secrets, time.Duration) liveTargetCloser {
			built++
			return tgt
		}
		_, err := f.Open(context.Background(), 7)
		if livetransfer.CredentialDetail(err) != tc.detail {
			t.Errorf("%s: %q (%v)", name, livetransfer.CredentialDetail(err), err)
		}
		if built != 0 {
			t.Errorf("%s: the target was connected without the secrets", name)
		}
	}
}

var errBindingForTest = livetransfer.ErrCredentialBinding

// Without the placement of the tables nothing is read: no secret is opened for a transfer that cannot run, and the answer is the one of the contract. A transfer that is
// not an outgoing push is refused first.
func TestTheFactoryReadsNoSecretWithoutAPlan(t *testing.T) {
	use, vault := &fakeUse{}, &fakeVault{}
	_, err := newFactory(use, vault, noLiveWorld{}, goodTarget()).Open(context.Background(), 7)
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.UnsupportedOp || use.calls+vault.calls != 0 {
		t.Errorf("%v (%d %d)", err, use.calls, vault.calls)
	}
	f := newFactory(use, vault, fakeWorld{}, goodTarget())
	f.read = func(_ context.Context, id int64) (liveRecord, error) { return liveRecord{ID: id, Direction: "in"}, nil }
	if _, err := f.Open(context.Background(), 7); !errors.As(err, &p) || p.Code != problem.UnsupportedOp {
		t.Errorf("an incoming transfer: %v", err)
	}
}

// The session of the target is closed when its facts cannot be read.
func TestTheFactoryClosesTheTargetWhenItsFactsCannotBeRead(t *testing.T) {
	tgt := goodTarget()
	tgt.err = &livetransfer.TargetError{Code: "unreachable"}
	if _, err := newFactory(&fakeUse{}, &fakeVault{}, fakeWorld{}, tgt).Open(context.Background(), 7); err == nil || tgt.closed != 1 {
		t.Errorf("%v, closed %d", err, tgt.closed)
	}
}

// The look that takes back a paused transfer only opens: no new password, no time of use, no connection to the target.
func TestTheLookThatResumesAPausedTransferOnlyOpens(t *testing.T) {
	use, vault, tgt := &fakeUse{}, &fakeVault{}, goodTarget()
	f := newFactory(use, vault, fakeWorld{}, tgt)
	built := 0
	f.target = func(transferconn.Connection, transferconn.Secrets, time.Duration) liveTargetCloser {
		built++
		return tgt
	}
	if err := f.Credentials(context.Background(), 7); err != nil {
		t.Fatal(err)
	}
	if use.peeks != 1 || use.calls != 0 || vault.calls != 0 || vault.opens != 1 || built != 0 {
		t.Errorf("peeks %d, uses %d, ensures %d, opens %d, targets %d", use.peeks, use.calls, vault.calls, vault.opens, built)
	}
	// a secret that does not open keeps the transfer paused, with the reason
	vault.err = fmt.Errorf("%w: x", livetransfer.ErrCredentialMissing)
	if err := f.Credentials(context.Background(), 7); livetransfer.CredentialDetail(err) != "credential_missing" {
		t.Errorf("%v", err)
	}
}

// The age of the sweep is more than three times the limit of a write, so an id that a write still going has put on the list is never swept.
func TestTheSweepWaitsLongerThanAnyWriteCanTake(t *testing.T) {
	if liveSecretSweepAge < 3*transferconn.WriteLimit {
		t.Errorf("the sweep age %v is not above three times the limit of a write %v", liveSecretSweepAge, transferconn.WriteLimit)
	}
}

// After a rotation the record holds generation 2: the role that the secret is opened for, and that the run builds its statements with, is the role of that
// generation, and the run can rotate again.
func TestTheFactoryBuildsTheRunWithTheRoleOfTheRecordsGeneration(t *testing.T) {
	use, vault, tgt := &fakeUse{}, &fakeVault{}, goodTarget()
	f := newFactory(use, vault, fakeWorld{}, tgt)
	f.rotState = func(context.Context, int64) (livetransfer.RotationState, error) {
		return livetransfer.RotationState{RoleGen: 3}, nil
	}
	var asked []string
	f.rotation = func(id int64, params func(int) livetransfer.RoleParams) livetransfer.Rotator {
		asked = append(asked, params(4).Role)
		return livetransfer.Rotation{ID: id, Params: params}
	}
	run, err := f.Open(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if vault.params.Role != "kingres_xfer_7_r3" || run.RoleGen != 3 || run.Rotation == nil || run.MakeVerifier == nil || len(asked) != 1 || asked[0] != "kingres_xfer_7_r4" {
		t.Fatalf("role %q gen %d asked %v", vault.params.Role, run.RoleGen, asked)
	}
	if err := f.Credentials(context.Background(), 7); err != nil || vault.params.Role != "kingres_xfer_7_r3" {
		t.Fatalf("the look opens the secret of another generation: %q %v", vault.params.Role, err)
	}
	f.rotState = func(context.Context, int64) (livetransfer.RotationState, error) {
		return livetransfer.RotationState{}, errors.New("record down")
	}
	if _, err := f.Open(context.Background(), 7); err == nil {
		t.Fatal("a run was built without knowing the generation")
	}
}

// A run that is opened to remove what a transfer made opens with the target gone, a connection that was deleted, or a password that cannot be read (review N2).
func TestARunForARemovalOpensWithoutTheTarget(t *testing.T) {
	ctx := livetransfer.WithOptionalTarget(context.Background())
	tgt := goodTarget()
	tgt.err = &livetransfer.TargetError{Code: "unreachable"}
	run, err := newFactory(&fakeUse{}, &fakeVault{}, fakeWorld{}, tgt).Open(ctx, 7)
	if err != nil || run == nil {
		t.Fatalf("target down: %v", err)
	}
	if _, ok := run.Target.(goneTarget); !ok || tgt.closed != 1 {
		t.Errorf("target %T closed %d", run.Target, tgt.closed)
	}
	if err := run.Target.Exec(ctx, livetransfer.Stmt{SQL: "SELECT 1"}); !errors.Is(err, livetransfer.ErrTargetGone) {
		t.Errorf("%v", err)
	}
	// the connection is gone
	f := newFactory(&fakeUse{err: errors.New("no such connection")}, &fakeVault{err: errors.New("no secret")}, fakeWorld{}, goodTarget())
	if run, err = f.Open(ctx, 7); err != nil {
		t.Fatalf("connection gone: %v", err)
	} else if _, ok := run.Target.(goneTarget); !ok {
		t.Errorf("target %T", run.Target)
	}
	f.read = func(_ context.Context, id int64) (liveRecord, error) {
		return liveRecord{ID: id, Direction: "out", Mode: "push", Database: "app", NameHex: "0123abcd", ClusterID: "c1"}, nil
	}
	if _, err = f.Open(ctx, 7); err != nil {
		t.Errorf("no connection row: %v", err)
	}
	// the same failures still refuse a run that is not a removal
	if _, err = f.Open(context.Background(), 7); err == nil {
		t.Error("a step that is not a removal opened without a connection")
	}
	tgt2 := goodTarget()
	tgt2.err = &livetransfer.TargetError{Code: "unreachable"}
	if _, err = newFactory(&fakeUse{}, &fakeVault{}, fakeWorld{}, tgt2).Open(context.Background(), 7); err == nil {
		t.Error("a step opened with the target down")
	}
}
