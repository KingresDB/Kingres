// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package transferconn_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

// oneServer is the directory of a cluster of one server that hosts the map group.
type oneServer struct{}

func (oneServer) Servers(context.Context) (credsvc.Servers, error) {
	return credsvc.Servers{All: []string{"s1"}, MapGroup: []string{"s1"}}, nil
}

// realStore is the shared credential store of one server over a temporary directory: the sealed files, the key and the records are the real ones. The kind is
// opened for the test, as the start-up code of kingresd opens it.
// stubOwner is the owner provider of the connections with a fixed answer to what references a secret (the real one reads the system database).
type stubOwner struct {
	transferconn.OwnerProvider
	refs map[string][]credsvc.OwnerRef
}

func (s stubOwner) References(_ context.Context, id string) ([]credsvc.OwnerRef, error) {
	return s.refs[id], nil
}

func realStore(t *testing.T, owner credsvc.OwnerProvider) (*transferconn.CredStore, *credsvc.Service, *credsvc.MemRecords) {
	t.Helper()
	t.Cleanup(secretstore.SetKindAvailable(secretstore.KindTransferConnection, true))
	st, err := secretstore.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	local := &credsvc.Local{Store: st, ServerID: "s1"}
	recs := credsvc.NewMemRecords()
	owners := &credsvc.OwnerRegistry{}
	owners.Register(transferconn.OwnerKind, owner)
	svc := &credsvc.Service{Self: "s1", Local: local, Peers: credsvc.NoPeers{}, Dir: oneServer{}, Records: recs, Owners: owners}
	return transferconn.NewCredStore(svc), svc, recs
}

func testBinding(db string) secretstore.ConnectionBinding {
	return transferconn.BindingOf(transferconn.Connection{Purpose: transferconn.PurposeTarget, Host: "203.0.113.5", Port: 5432, Database: db, User: "kingres_push", SSLMode: transferconn.SSLVerifyFull})
}

func pw(s string) transferconn.Secrets {
	return transferconn.Secrets{transferconn.SecretPassword: []byte(s)}
}

// A write is stage, check and activate on the real store; the value comes back only for the binding it was written for.
func TestCredStoreWritesAndReadsForItsBindingOnly(t *testing.T) {
	ctx := context.Background()
	cs, _, _ := realStore(t, stubOwner{})
	b := testBinding("app")
	w, err := cs.Write(ctx, transferconn.Write{Owner: 7, Binding: b, Secrets: pw("first-pass-1"), Actor: "alice"})
	if err != nil || w.ID == "" || w.Generation != 1 {
		t.Fatalf("%+v %v", w, err)
	}
	got, err := cs.Read(ctx, w.ID, b)
	if err != nil || string(got[transferconn.SecretPassword]) != "first-pass-1" {
		t.Fatalf("%v %v", got, err)
	}
	// The same secret for another database, or another host, is refused: a row that was edited cannot send the login elsewhere.
	if _, err := cs.Read(ctx, w.ID, testBinding("other")); !errors.Is(err, secretstore.ErrBindingMismatch) {
		t.Errorf("another database: %v", err)
	}
	moved := b
	moved.Host = "203.0.113.6"
	if _, err := cs.Read(ctx, w.ID, moved); !errors.Is(err, secretstore.ErrBindingMismatch) {
		t.Errorf("another host: %v", err)
	}
	// A new generation of the same secret.
	w2, err := cs.Write(ctx, transferconn.Write{ID: w.ID, Owner: 7, Binding: b, Secrets: pw("second-pass-2"), Actor: "alice"})
	if err != nil || w2.ID != w.ID || w2.Generation != 2 {
		t.Fatalf("%+v %v", w2, err)
	}
	if got, _ := cs.Read(ctx, w.ID, b); string(got[transferconn.SecretPassword]) != "second-pass-2" {
		t.Errorf("the new generation is not the one that is read")
	}
	// A secret never changes its binding: a changed binding is a new secret.
	if _, err := cs.Write(ctx, transferconn.Write{ID: w.ID, Owner: 7, Binding: testBinding("other"), Secrets: pw("third-pass-3"), Actor: "alice"}); !errors.Is(err, credsvc.ErrBindingChange) {
		t.Errorf("a changed binding on the same id: %v", err)
	}
}

// A check that refuses leaves the old values in force and nothing staged, and the error says nothing the check said.
func TestCredStoreCheckFailureKeepsTheOldLogin(t *testing.T) {
	ctx := context.Background()
	cs, _, recs := realStore(t, stubOwner{})
	b := testBinding("app")
	w, err := cs.Write(ctx, transferconn.Write{Owner: 7, Binding: b, Secrets: pw("good-old-pass"), Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = cs.Write(ctx, transferconn.Write{ID: w.ID, Owner: 7, Binding: b, Secrets: pw("refused-new-pass"), Actor: "alice",
		Check: func(_ context.Context, s transferconn.Secrets) error {
			return errors.New("the other server said no to " + string(s[transferconn.SecretPassword]))
		}})
	if !errors.Is(err, transferconn.ErrCheckFailed) {
		t.Fatalf("%v", err)
	}
	if strings.Contains(err.Error(), "refused-new-pass") || strings.Contains(err.Error(), "said no") {
		t.Errorf("the error carries the text of the check: %v", err)
	}
	if got, _ := cs.Read(ctx, w.ID, b); string(got[transferconn.SecretPassword]) != "good-old-pass" {
		t.Errorf("the old login is not in force: %q", got[transferconn.SecretPassword])
	}
	if rec, _, _ := recs.Get(ctx, w.ID); rec.StagedGen != 0 || rec.ActiveGen != 1 {
		t.Errorf("a refused login is still staged: active %d staged %d", rec.ActiveGen, rec.StagedGen)
	}
	// The same write without a check goes through.
	if w2, err := cs.Write(ctx, transferconn.Write{ID: w.ID, Owner: 7, Binding: b, Secrets: pw("accepted-pass"), Actor: "alice"}); err != nil || w2.Generation != 3 {
		t.Errorf("%+v %v", w2, err)
	}
}

// Remove writes a tombstone: the value is gone, a second remove is not an error, and a secret that an owner still references is refused.
func TestCredStoreRemove(t *testing.T) {
	ctx := context.Background()
	cs, _, _ := realStore(t, stubOwner{})
	b := testBinding("app")
	w, err := cs.Write(ctx, transferconn.Write{Owner: 7, Binding: b, Secrets: pw("remove-me-1"), Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	// While the owner record still names it, the removal is refused and the value stays.
	owner := stubOwner{refs: map[string][]credsvc.OwnerRef{w.ID: {{Kind: transferconn.OwnerKind, ID: "7"}}}}
	cs, _, _ = realStore(t, owner)
	w, err = cs.Write(ctx, transferconn.Write{Owner: 7, Binding: b, Secrets: pw("remove-me-1"), Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	owner.refs[w.ID] = []credsvc.OwnerRef{{Kind: transferconn.OwnerKind, ID: "7"}}
	var re *credsvc.ReferencedError
	if err := cs.Remove(ctx, w.ID); !errors.As(err, &re) {
		t.Fatalf("a referenced secret was removed: %v", err)
	}
	if _, err := cs.Read(ctx, w.ID, b); err != nil {
		t.Errorf("the refused removal took the value: %v", err)
	}
	delete(owner.refs, w.ID)
	if err := cs.Remove(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.Read(ctx, w.ID, b); err == nil {
		t.Error("the value is still readable after the removal")
	}
	if err := cs.Remove(ctx, w.ID); err != nil {
		t.Errorf("a second removal: %v", err)
	}
	if err := cs.Remove(ctx, "s-000000000000000000000000"); err != nil {
		t.Errorf("a secret that never was: %v", err)
	}
}

type downServer struct{ bad map[string]bool }

func (d downServer) Servers(context.Context) ([]string, error) {
	return []string{"s3", "s1", "s2"}, nil
}
func (d downServer) Ready(_ context.Context, s string) error {
	if d.bad[s] {
		return errors.New("key unreadable")
	}
	return nil
}

func TestNotReadyNamesTheServersThatCannotHoldASecret(t *testing.T) {
	cs := &transferconn.CredStore{Audience: downServer{bad: map[string]bool{"s3": true, "s2": true}}}
	bad, err := cs.NotReady(context.Background())
	if err != nil || strings.Join(bad, ",") != "s2,s3" {
		t.Errorf("%v %v", bad, err)
	}
	cs = &transferconn.CredStore{Audience: downServer{}}
	if bad, _ := cs.NotReady(context.Background()); len(bad) != 0 {
		t.Errorf("%v", bad)
	}
}

// A connection without a pinned certificate is bound to the constant that says so, a pinned one to its digest, and both are bindings the store accepts.
func TestBindingOfAConnection(t *testing.T) {
	c := transferconn.Connection{Purpose: transferconn.PurposeSource, Host: "Db.Example.Net", Port: 0, Database: "app", User: "repl", SSLMode: transferconn.SSLVerifyCA}
	b := transferconn.BindingOf(c)
	if b.RootCertDigest != transferconn.SystemRootsDigest {
		t.Errorf("%q", b.RootCertDigest)
	}
	if _, err := b.Canonical(); err != nil {
		t.Errorf("the binding of a connection without a pinned root is refused by the store: %v", err)
	}
	c.RootCertificateDigest = strings.Repeat("ab", 32)
	pinned := transferconn.BindingOf(c)
	x, _ := b.Canonical()
	y, _ := pinned.Canonical()
	if x == y || pinned.RootCertDigest != c.RootCertificateDigest {
		t.Errorf("pinning a certificate must change the binding")
	}
}

func TestStoreProblemMapsToTheContract(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want problem.Code
	}{
		{&credsvc.ServersError{Op: "stage", Servers: []string{"s2"}}, problem.ServiceUnavailable},
		{&credsvc.ReferencedError{Owners: []credsvc.OwnerRef{{Kind: "x", ID: "1"}}}, problem.ConnectionInUse},
		{secretstore.ErrBindingMismatch, problem.Conflict},
		{secretstore.ErrUnreadable, problem.ServiceUnavailable},
		{secretstore.ErrKeyLost, problem.ServiceUnavailable},
		{credsvc.ErrKindUnavailable, problem.CredentialSealUnavailable},
		{transferconn.ErrCheckFailed, problem.ValidationFailed},
	} {
		var p *problem.Problem
		if got := transferconn.StoreProblem(tc.err); !errors.As(got, &p) || p.Code != tc.want {
			t.Errorf("%v: %v", tc.err, got)
		}
	}
	if transferconn.StoreProblem(nil) != nil {
		t.Error("nil")
	}
	other := errors.New("something else")
	if transferconn.StoreProblem(other) != other {
		t.Error("an error that is not the store's is passed on")
	}
}

func TestNoStoreIsNeverReady(t *testing.T) {
	bad, err := transferconn.NoStore{}.NotReady(context.Background())
	if err != nil || len(bad) == 0 {
		t.Errorf("%v %v", bad, err)
	}
	if _, err := (transferconn.NoStore{}).Write(context.Background(), transferconn.Write{}); err == nil {
		t.Error("a write without a store")
	}
}
