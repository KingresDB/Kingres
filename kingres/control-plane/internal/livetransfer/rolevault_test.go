// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

type memLink struct {
	mu sync.Mutex
	m  map[int64]string
}

func (l *memLink) Get(_ context.Context, id int64) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.m[id], nil
}

func (l *memLink) Set(_ context.Context, id int64, s string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if s == "" {
		delete(l.m, id)
		return nil
	}
	l.m[id] = s
	return nil
}

func (l *memLink) Referencing(_ context.Context, s string) ([]int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []int64
	for id, x := range l.m {
		if x == s {
			out = append(out, id)
		}
	}
	return out, nil
}

type oneServer struct{}

func (oneServer) Servers(context.Context) (credsvc.Servers, error) {
	return credsvc.Servers{All: []string{"s1"}, MapGroup: []string{"s1"}}, nil
}

// roleVault is the vault over the real store of one server (sealed files, key and records), with the link in memory.
func roleVault(t *testing.T) (*RoleVault, *memLink, *credsvc.Service, *credsvc.MemRecords) {
	t.Helper()
	t.Cleanup(secretstore.SetKindAvailable(secretstore.KindTransferRole, true))
	st, err := secretstore.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	local := &credsvc.Local{Store: st, ServerID: "s1"}
	recs := credsvc.NewMemRecords()
	link := &memLink{m: map[int64]string{}}
	owners := &credsvc.OwnerRegistry{}
	owners.Register(RoleOwnerKind, RoleOwner{Link: link})
	svc := &credsvc.Service{Self: "s1", Local: local, Peers: credsvc.NoPeers{}, Dir: oneServer{}, Records: recs, Owners: owners}
	return &RoleVault{Link: link, Store: svc, Local: local}, link, svc, recs
}

func roleParams() RoleParams {
	return RoleParams{TransferID: 42, Role: "kingres_xfer_42", Hosts: []string{"g1.example.net", "g0.example.net"}, SSLMode: "verify-full", ClusterRoot: strings.Repeat("ab", 32)}
}

// The password is made once, sealed, and named in the record by its id; a step that runs again reads the same password.
func TestRoleVaultMakesOnceAndReadsTheSame(t *testing.T) {
	ctx := context.Background()
	v, link, _, recs := roleVault(t)
	p := roleParams()
	first, err := v.Ensure(ctx, p)
	if err != nil || len(first) < 40 {
		t.Fatalf("%q %v", first, err)
	}
	id, _ := link.Get(ctx, 42)
	if id == "" || strings.Contains(id, first) {
		t.Fatalf("the record names %q", id)
	}
	again, err := v.Ensure(ctx, p)
	if err != nil || again != first {
		t.Errorf("a second Ensure made another password: %v", err)
	}
	opened, err := v.Open(ctx, p)
	if err != nil || opened != first {
		t.Errorf("%v", err)
	}
	if rec, ok, _ := recs.Get(ctx, id); !ok || rec.Kind != secretstore.KindTransferRole || rec.OwnerKind != RoleOwnerKind || rec.OwnerID != "42" || rec.ActiveGen != 1 {
		t.Errorf("%+v %v", rec, ok)
	}
	// The order of the hosts is not part of the binding; another host, role or TLS mode is a different place and the password is not given for it.
	swapped := p
	swapped.Hosts = []string{"g0.example.net", "g1.example.net"}
	if got, err := v.Open(ctx, swapped); err != nil || got != first {
		t.Errorf("the same hosts in another order: %v", err)
	}
	for name, mut := range map[string]func(*RoleParams){
		"host": func(p *RoleParams) { p.Hosts = []string{"g0.example.net", "other.example.net"} },
		"role": func(p *RoleParams) { p.Role = "kingres_xfer_43" },
		"mode": func(p *RoleParams) { p.SSLMode = "verify-ca" },
		"root": func(p *RoleParams) { p.ClusterRoot = strings.Repeat("cd", 32) },
	} {
		q := p
		mut(&q)
		if _, err := v.Open(ctx, q); !errors.Is(err, secretstore.ErrBindingMismatch) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := v.Ensure(ctx, q); !errors.Is(err, secretstore.ErrBindingMismatch) {
			t.Errorf("Ensure must not make a second password silently (%s): %v", name, err)
		}
	}
}

func TestRoleVaultOpenWithoutASecretSaysSo(t *testing.T) {
	v, _, _, _ := roleVault(t)
	if _, err := v.Open(context.Background(), roleParams()); !errors.Is(err, ErrRoleSecretMissing) {
		t.Errorf("%v", err)
	}
}

// The removal is the owner's: the secret goes, the record is cleared, and a transfer without one is not an error. The store itself refuses to delete a secret that
// a record still names.
func TestRoleVaultRemove(t *testing.T) {
	ctx := context.Background()
	v, link, svc, _ := roleVault(t)
	p := roleParams()
	if _, err := v.Ensure(ctx, p); err != nil {
		t.Fatal(err)
	}
	id, _ := link.Get(ctx, 42)
	var re *credsvc.ReferencedError
	if _, err := svc.Delete(ctx, "x", id); !errors.As(err, &re) {
		t.Fatalf("the store deleted a secret that a transfer names: %v", err)
	}
	if _, err := v.Open(ctx, p); err != nil {
		t.Fatalf("the refused delete took the value: %v", err)
	}
	if err := v.Remove(ctx, 42); err != nil {
		t.Fatal(err)
	}
	if got, _ := link.Get(ctx, 42); got != "" {
		t.Errorf("the record still names %q", got)
	}
	if _, err := v.Open(ctx, p); !errors.Is(err, ErrRoleSecretMissing) {
		t.Errorf("%v", err)
	}
	if err := v.Remove(ctx, 42); err != nil {
		t.Errorf("a second removal: %v", err)
	}
	// A new password after the old one is gone.
	if _, err := v.Ensure(ctx, p); err != nil {
		t.Errorf("%v", err)
	}
}

// When the record cannot be written the secret is not left in the store.
func TestRoleVaultDropsASecretThatNoRecordNames(t *testing.T) {
	ctx := context.Background()
	v, _, _, recs := roleVault(t)
	v.Link = failingLink{v.Link}
	if _, err := v.Ensure(ctx, roleParams()); err == nil {
		t.Fatal("the write of the record failed and Ensure did not")
	}
	list, _ := recs.List(ctx)
	for _, r := range list {
		if !r.Deleted {
			t.Errorf("a secret that no transfer names stays: %+v", r)
		}
	}
}

type failingLink struct{ RoleLink }

func (failingLink) Set(context.Context, int64, string) error {
	return errors.New("the system database is gone")
}

func TestNewRolePasswordIsLongAndDifferent(t *testing.T) {
	a, err1 := NewRolePassword()
	b, err2 := NewRolePassword()
	if err1 != nil || err2 != nil || a == b || len(a) < 40 || strings.ContainsAny(a, "' \\\n") {
		t.Errorf("%q %q", a, b)
	}
}

// A step that cannot use its secret is paused for a reason with a fixed code: the secret is not there or cannot be opened (credential_missing), or it is for another
// place than the record says (binding_mismatch). Anything else is not a reason about secrets.
func TestAStepThatCannotUseItsSecretNamesTheReason(t *testing.T) {
	ctx := context.Background()
	v, _, _, _ := roleVault(t)
	p := roleParams()
	_, err := v.Open(ctx, p)
	if CredentialDetail(err) != "credential_missing" {
		t.Errorf("no secret: %q (%v)", CredentialDetail(err), err)
	}
	if _, err := v.Ensure(ctx, p); err != nil {
		t.Fatal(err)
	}
	other := p
	other.Hosts = []string{"elsewhere.example.net"}
	_, err = v.Open(ctx, other)
	if CredentialDetail(err) != "binding_mismatch" || !errors.Is(err, secretstore.ErrBindingMismatch) {
		t.Errorf("another place: %q (%v)", CredentialDetail(err), err)
	}
	for _, e := range []error{secretstore.ErrUnreadable, secretstore.ErrKeyLost, secretstore.ErrKeyUnavailable, secretstore.ErrNotFound} {
		if CredentialDetail(ClassifyCredential(e)) != "credential_missing" {
			t.Errorf("%v", e)
		}
	}
	plain := errors.New("the target refused")
	if ClassifyCredential(plain) != plain || CredentialDetail(plain) != "" || ClassifyCredential(nil) != nil {
		t.Error("an error that is not about a secret was changed")
	}
}
