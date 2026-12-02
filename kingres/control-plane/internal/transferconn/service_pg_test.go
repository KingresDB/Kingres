// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package transferconn_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

// memStore is a credential store that holds everything in memory and counts what is asked of it.
type memStore struct {
	sealed bool
	data   map[string]transferconn.Secrets
	gen    map[string]int64
	puts   int
}

func newMem(sealed bool) *memStore {
	return &memStore{sealed: sealed, data: map[string]transferconn.Secrets{}, gen: map[string]int64{}}
}

func (m *memStore) SealedEverywhere(context.Context) (bool, error) { return m.sealed, nil }
func (m *memStore) Put(_ context.Context, id string, s transferconn.Secrets) (int64, error) {
	m.puts++
	cp := transferconn.Secrets{}
	for k, v := range s {
		cp[k] = append([]byte(nil), v...)
	}
	m.data[id] = cp
	m.gen[id]++
	return m.gen[id], nil
}
func (m *memStore) Get(_ context.Context, id string) (transferconn.Secrets, error) {
	s, ok := m.data[id]
	if !ok {
		return nil, errors.New("no such secret")
	}
	return s, nil
}
func (m *memStore) Delete(_ context.Context, id string) error { delete(m.data, id); return nil }

func newService(t *testing.T, store transferconn.SecretStore) (*transferconn.Service, *pgx.Conn) {
	t.Helper()
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	guard := &transferconn.Guard{
		Resolve: func(context.Context, string) ([]netip.Addr, error) { return nil, errors.New("no resolver in the test") },
		ClusterAddrs: func(context.Context) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("203.0.113.99")}, nil
		},
		LocalAddrs: func() ([]netip.Addr, error) { return nil, nil },
	}
	rs := livetransfer.Records{Run: func(ctx context.Context, f func(tx pgx.Tx) error) error {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		if err := f(tx); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		return tx.Commit(ctx)
	}}
	return &transferconn.Service{Records: rs, Store: store, Guard: guard}, conn
}

var alice = transferconn.Actor{Name: "alice", OID: 16401}

func input(name string) transferconn.Input {
	return transferconn.Input{Name: name, Purpose: transferconn.PurposeTarget, Host: "203.0.113.5", Port: 5432, Database: "app", User: "kingres_push",
		SSLMode: transferconn.SSLVerifyFull, Secrets: transferconn.Secrets{transferconn.SecretPassword: []byte("pa55-word-pa55")}}
}

func codeOf(err error) problem.Code {
	var p *problem.Problem
	if errors.As(err, &p) {
		return p.Code
	}
	return ""
}

// The record keeps no secret, the secret goes to the store, and what is shown says only that a login is held.
func TestCreateKeepsNoSecretInTheRecord(t *testing.T) {
	store := newMem(true)
	svc, conn := newService(t, store)
	ctx := context.Background()
	c, err := svc.Create(ctx, alice, input("push-1"))
	if err != nil {
		t.Fatal(err)
	}
	if c.ID == 0 || c.Name != "push-1" || !c.HasPassword || c.HasClientCertificate || c.CreatedBy != "alice" || c.SSLMode != "verify-full" {
		t.Errorf("%+v", c)
	}
	if j, _ := json.Marshal(c); strings.Contains(string(j), "pa55") {
		t.Errorf("the record shows the password: %s", j)
	}
	if len(store.data) != 1 || store.puts != 1 {
		t.Fatalf("the store holds %d secrets after %d writes", len(store.data), store.puts)
	}
	// Nothing of the row, in any column, is the password.
	var row string
	if err := conn.QueryRow(ctx, `SELECT t::text FROM kingres_cp.transfer_connection t`).Scan(&row); err != nil || strings.Contains(row, "pa55") {
		t.Errorf("the row: %s %v", row, err)
	}
	var sid string
	var gen int64
	if err := conn.QueryRow(ctx, `SELECT secret_id, secret_generation FROM kingres_cp.transfer_connection`).Scan(&sid, &gen); err != nil || gen != 1 || string(store.data[sid][transferconn.SecretPassword]) != "pa55-word-pa55" {
		t.Errorf("the row names %q generation %d: %v", sid, gen, err)
	}
	got, err := svc.Get(ctx, c.ID)
	if err != nil || got.Name != "push-1" {
		t.Errorf("%+v %v", got, err)
	}
	list, err := svc.List(ctx)
	if err != nil || len(list) != 1 {
		t.Errorf("%v %v", list, err)
	}
	if _, err := svc.Get(ctx, c.ID+100); codeOf(err) != problem.NotFound {
		t.Errorf("a connection that is not there: %v", err)
	}
}

// Every refusal leaves nothing behind: no row, and no secret in the store.
func TestCreateRefusalsLeaveNothing(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		seal   bool
		mutate func(*transferconn.Input)
		want   problem.Code
		puts   int
	}{
		"loopback typed":      {true, func(i *transferconn.Input) { i.Host = "127.0.0.1" }, problem.AddressRefused, 0},
		"a cluster address":   {true, func(i *transferconn.Input) { i.Host = "203.0.113.99" }, problem.AddressRefused, 0},
		"a name that is lost": {true, func(i *transferconn.Input) { i.Host = "lost.example.org" }, problem.AddressRefused, 0},
		"no passphrase file":  {false, func(*transferconn.Input) {}, problem.CredentialSealUnavailable, 0},
		"not valid":           {true, func(i *transferconn.Input) { i.SSLMode = "require" }, problem.ValidationFailed, 0},
	} {
		t.Run(name, func(t *testing.T) {
			store := newMem(tc.seal)
			svc, conn := newService(t, store)
			in := input("x1")
			tc.mutate(&in)
			_, err := svc.Create(ctx, alice, in)
			if codeOf(err) != tc.want {
				t.Fatalf("%v, want %s", err, tc.want)
			}
			var n int
			if err := conn.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.transfer_connection`).Scan(&n); err != nil || n != 0 {
				t.Errorf("%d rows (%v)", n, err)
			}
			if store.puts != tc.puts || len(store.data) != 0 {
				t.Errorf("the store was written %d times and holds %d", store.puts, len(store.data))
			}
		})
	}
	t.Run("a duplicate name takes its secret back", func(t *testing.T) {
		store := newMem(true)
		svc, _ := newService(t, store)
		if _, err := svc.Create(ctx, alice, input("same")); err != nil {
			t.Fatal(err)
		}
		_, err := svc.Create(ctx, alice, input("same"))
		if codeOf(err) != problem.AlreadyExists {
			t.Fatalf("%v", err)
		}
		if len(store.data) != 1 {
			t.Errorf("the store holds %d secrets, want the one of the first connection", len(store.data))
		}
	})
	t.Run("without a store nothing is saved", func(t *testing.T) {
		svc, _ := newService(t, transferconn.NoStore{})
		if _, err := svc.Create(ctx, alice, input("x2")); codeOf(err) != problem.CredentialSealUnavailable {
			t.Errorf("%v", err)
		}
	})
}

func TestUpdateChangesWhatIsGivenAndChecksTheAddress(t *testing.T) {
	ctx := context.Background()
	store := newMem(true)
	svc, conn := newService(t, store)
	c, err := svc.Create(ctx, alice, input("u1"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RecordTest(ctx, c.ID, "ok", 170003); err != nil {
		t.Fatal(err)
	}
	c, _ = svc.Get(ctx, c.ID)
	if c.LastTestCode == nil || *c.LastTestCode != "ok" || c.LastTestVersion == nil || *c.LastTestVersion != 170003 || c.LastTestAt == nil {
		t.Fatalf("%+v", c)
	}
	// A new port changes the port and forgets the result of the old test; the rest stays.
	// A new port, host or user would send the stored password somewhere else: it is refused unless the password comes with it.
	for _, in := range []transferconn.Input{{Port: 6432}, {Host: "203.0.113.7"}, {User: "someone_else"}} {
		_, _, err := svc.Update(ctx, c.ID, in)
		var p *problem.Problem
		if !errors.As(err, &p) || p.Code != problem.ValidationFailed || len(p.Errors) != 1 || p.Errors[0].Code != "reenter_secret" {
			t.Errorf("%+v: %v", in, err)
		}
	}
	if got, _ := svc.Get(ctx, c.ID); got.Port != 5432 || got.Host != "203.0.113.5" || got.User != "kingres_push" {
		t.Fatalf("a refused change was stored: %+v", got)
	}
	u, _, err := svc.Update(ctx, c.ID, transferconn.Input{Port: 6432, Secrets: transferconn.Secrets{transferconn.SecretPassword: []byte("new-pass-new")}})
	if err != nil || u.Port != 6432 || u.Host != "203.0.113.5" || u.LastTestCode != nil || u.User != "kingres_push" {
		t.Fatalf("%+v %v", u, err)
	}
	// A new host is checked as a new address.
	if _, _, err := svc.Update(ctx, c.ID, transferconn.Input{Host: "127.0.0.1"}); codeOf(err) != problem.AddressRefused {
		t.Errorf("%v", err)
	}
	if got, _ := svc.Get(ctx, c.ID); got.Host != "203.0.113.5" {
		t.Errorf("a refused host was stored: %s", got.Host)
	}
	// The purpose is not changed.
	if _, _, err := svc.Update(ctx, c.ID, transferconn.Input{Purpose: transferconn.PurposeSource}); codeOf(err) != problem.ValidationFailed {
		t.Errorf("%v", err)
	}
	// A new password replaces the old one, the generation goes up, and the other secrets stay.
	_, root := certPair(t)
	if _, _, err := svc.Update(ctx, c.ID, transferconn.Input{Secrets: transferconn.Secrets{transferconn.SecretRootCertificate: root}}); err != nil {
		t.Fatal(err)
	}
	u, _, err = svc.Update(ctx, c.ID, transferconn.Input{Secrets: transferconn.Secrets{transferconn.SecretPassword: []byte("another-password")}})
	if err != nil || !u.HasPassword || len(u.RootCertificateDigest) != 64 {
		t.Fatalf("%+v %v", u, err)
	}
	var sid string
	var gen int64
	if err := conn.QueryRow(ctx, `SELECT secret_id, secret_generation FROM kingres_cp.transfer_connection`).Scan(&sid, &gen); err != nil || gen != 4 {
		t.Errorf("generation %d: %v", gen, err)
	}
	if string(store.data[sid][transferconn.SecretPassword]) != "another-password" || len(store.data[sid][transferconn.SecretRootCertificate]) == 0 {
		t.Errorf("the store holds %v", store.data[sid])
	}
	// A change of a secret needs the seal like a new connection.
	store.sealed = false
	if _, _, err := svc.Update(ctx, c.ID, transferconn.Input{Secrets: transferconn.Secrets{transferconn.SecretPassword: []byte("third-password")}}); codeOf(err) != problem.CredentialSealUnavailable {
		t.Errorf("%v", err)
	}
	if _, _, err := svc.Update(ctx, c.ID+50, transferconn.Input{Port: 1}); codeOf(err) != problem.NotFound {
		t.Errorf("%v", err)
	}
}

func TestDeleteIsRefusedForAnActiveTransferAndFreesTheSecretOtherwise(t *testing.T) {
	ctx := context.Background()
	store := newMem(true)
	svc, conn := newService(t, store)
	c, err := svc.Create(ctx, alice, input("d1"))
	if err != nil {
		t.Fatal(err)
	}
	const ins = `INSERT INTO kingres_cp.live_transfer (direction, database_name, state, mode, connection_id, name_hex, cluster_id, options, created_by, created_by_oid)
		VALUES ('out', $1, $2, 'push', $3, '0123abcd', 'c1', '{}', 'alice', 16401) RETURNING transfer_id`
	var active int64
	if err := conn.QueryRow(ctx, ins, "shop", livetransfer.StateStreaming, c.ID).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, c.ID); codeOf(err) != problem.ConnectionInUse {
		t.Fatalf("an active transfer uses it: %v", err)
	}
	if len(store.data) != 1 {
		t.Errorf("the secret was removed although the connection stays")
	}
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.live_transfer SET state = 'finished' WHERE transfer_id = $1`, active); err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, c.ID); err != nil {
		t.Fatalf("an ended transfer does not hold it: %v", err)
	}
	if len(store.data) != 0 {
		t.Errorf("the secret stays after the connection went: %d", len(store.data))
	}
	var left *int64
	if err := conn.QueryRow(ctx, `SELECT connection_id FROM kingres_cp.live_transfer WHERE transfer_id = $1`, active).Scan(&left); err != nil || left != nil {
		t.Errorf("the ended transfer still names the connection: %v %v", left, err)
	}
	if err := svc.Delete(ctx, c.ID); codeOf(err) != problem.NotFound {
		t.Errorf("deleting twice: %v", err)
	}
}
