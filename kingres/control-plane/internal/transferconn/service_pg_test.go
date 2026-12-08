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
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

func newMem(ready bool) *transferconn.MemStore { return transferconn.NewMemStore(ready) }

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
	return &transferconn.Service{Records: rs, Store: store, Guard: guard, Pending: livetransfer.SecretPending{Records: rs}}, conn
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
	if len(store.Data) != 1 || store.Writes != 1 {
		t.Fatalf("the store holds %d secrets after %d writes", len(store.Data), store.Writes)
	}
	// Nothing of the row, in any column, is the password.
	var row string
	if err := conn.QueryRow(ctx, `SELECT t::text FROM kingres_cp.transfer_connection t`).Scan(&row); err != nil || strings.Contains(row, "pa55") {
		t.Errorf("the row: %s %v", row, err)
	}
	var sid string
	var gen int64
	if err := conn.QueryRow(ctx, `SELECT secret_id, secret_generation FROM kingres_cp.transfer_connection`).Scan(&sid, &gen); err != nil || gen != 1 || string(store.Data[sid][transferconn.SecretPassword]) != "pa55-word-pa55" {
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
		"loopback typed":        {true, func(i *transferconn.Input) { i.Host = "127.0.0.1" }, problem.AddressRefused, 0},
		"a cluster address":     {true, func(i *transferconn.Input) { i.Host = "203.0.113.99" }, problem.AddressRefused, 0},
		"a name that is lost":   {true, func(i *transferconn.Input) { i.Host = "lost.example.org" }, problem.AddressRefused, 0},
		"a server is not ready": {false, func(*transferconn.Input) {}, problem.CredentialSealUnavailable, 0},
		"not valid":             {true, func(i *transferconn.Input) { i.SSLMode = "require" }, problem.ValidationFailed, 0},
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
			if store.Writes != tc.puts || len(store.Data) != 0 {
				t.Errorf("the store was written %d times and holds %d", store.Writes, len(store.Data))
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
		if len(store.Data) != 1 {
			t.Errorf("the store holds %d secrets, want the one of the first connection", len(store.Data))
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
	var sid0 string
	if err := conn.QueryRow(ctx, `SELECT secret_id FROM kingres_cp.transfer_connection`).Scan(&sid0); err != nil {
		t.Fatal(err)
	}
	u, _, err := svc.Update(ctx, c.ID, transferconn.Input{Port: 6432, Secrets: transferconn.Secrets{transferconn.SecretPassword: []byte("new-pass-new")}})
	if err != nil || u.Port != 6432 || u.Host != "203.0.113.5" || u.LastTestCode != nil || u.User != "kingres_push" {
		t.Fatalf("%+v %v", u, err)
	}
	// A new port is a new binding: the login is a new secret under a new id and the old one is gone.
	var sid1 string
	if err := conn.QueryRow(ctx, `SELECT secret_id FROM kingres_cp.transfer_connection`).Scan(&sid1); err != nil || sid1 == sid0 {
		t.Fatalf("the id did not change with the binding: %q %q %v", sid0, sid1, err)
	}
	if dl := store.LastDeadline; dl.IsZero() || time.Until(dl) > transferconn.WriteLimit {
		t.Errorf("a write has no limit of time: %v", dl)
	}
	if _, old := store.Data[sid0]; old || len(store.Data) != 1 {
		t.Errorf("the old secret stays (%d secrets)", len(store.Data))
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
	if err := conn.QueryRow(ctx, `SELECT secret_id, secret_generation FROM kingres_cp.transfer_connection`).Scan(&sid, &gen); err != nil || gen != 2 {
		t.Errorf("generation %d: %v", gen, err)
	}
	if string(store.Data[sid][transferconn.SecretPassword]) != "another-password" || len(store.Data[sid][transferconn.SecretRootCertificate]) == 0 {
		t.Errorf("the store holds %v", store.Data[sid])
	}
	// A change of a secret needs the seal like a new connection.
	store.Down = []string{"s2"}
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
	if len(store.Data) != 1 {
		t.Errorf("the secret was removed although the connection stays")
	}
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.live_transfer SET state = 'finished' WHERE transfer_id = $1`, active); err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, c.ID); err != nil {
		t.Fatalf("an ended transfer does not hold it: %v", err)
	}
	if len(store.Data) != 0 {
		t.Errorf("the secret stays after the connection went: %d", len(store.Data))
	}
	var left *int64
	if err := conn.QueryRow(ctx, `SELECT connection_id FROM kingres_cp.live_transfer WHERE transfer_id = $1`, active).Scan(&left); err != nil || left != nil {
		t.Errorf("the ended transfer still names the connection: %v %v", left, err)
	}
	if err := svc.Delete(ctx, c.ID); codeOf(err) != problem.NotFound {
		t.Errorf("deleting twice: %v", err)
	}
}

// A change of the address without a new password keeps the password under the new binding; a change of the values alone is a new generation of the same secret;
// and what a transfer reads is the secret for the row as it is now.
func TestAChangeOfTheBindingKeepsTheLoginAndUseOpensItForTheRowAsItIs(t *testing.T) {
	ctx := context.Background()
	store := newMem(true)
	svc, conn := newService(t, store)
	c, err := svc.Create(ctx, alice, input("bind"))
	if err != nil {
		t.Fatal(err)
	}
	read := func() (string, int64) {
		var id string
		var gen int64
		if err := conn.QueryRow(ctx, `SELECT secret_id, secret_generation FROM kingres_cp.transfer_connection WHERE connection_id = $1`, c.ID).Scan(&id, &gen); err != nil {
			t.Fatal(err)
		}
		return id, gen
	}
	id0, _ := read()
	// the database name is part of the binding: a new secret, and the password is the one that was stored
	if _, _, err := svc.Update(ctx, c.ID, transferconn.Input{Database: "elsewhere"}); err != nil {
		t.Fatal(err)
	}
	id1, gen1 := read()
	if id1 == id0 || gen1 != 1 || len(store.Data) != 1 {
		t.Fatalf("%q -> %q generation %d, %d secrets", id0, id1, gen1, len(store.Data))
	}
	// a look opens the secrets and writes nothing
	if _, sec, err := svc.Peek(ctx, c.ID); err != nil || string(sec[transferconn.SecretPassword]) != "pa55-word-pa55" {
		t.Fatalf("Peek: %v", err)
	}
	var peeked *time.Time
	if err := conn.QueryRow(ctx, `SELECT last_used_at FROM kingres_cp.transfer_connection`).Scan(&peeked); err != nil || peeked != nil {
		t.Fatalf("a look wrote the time of a use: %v %v", peeked, err)
	}
	got, sec, err := svc.Use(ctx, c.ID)
	if err != nil || got.Database != "elsewhere" || string(sec[transferconn.SecretPassword]) != "pa55-word-pa55" {
		t.Fatalf("%+v %v", got, err)
	}
	var used *time.Time
	if err := conn.QueryRow(ctx, `SELECT last_used_at FROM kingres_cp.transfer_connection`).Scan(&used); err != nil || used == nil {
		t.Errorf("the use is not recorded: %v %v", used, err)
	}
	// a new password under the same binding is the next generation of the same secret
	if _, _, err := svc.Update(ctx, c.ID, transferconn.Input{Secrets: transferconn.Secrets{transferconn.SecretPassword: []byte("second-password")}}); err != nil {
		t.Fatal(err)
	}
	if id2, gen2 := read(); id2 != id1 || gen2 != 2 {
		t.Errorf("%q generation %d", id2, gen2)
	}
	// a row that was edited outside the console does not send the stored login anywhere else
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.transfer_connection SET host = '203.0.113.77'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Use(ctx, c.ID); !errors.Is(err, livetransfer.ErrCredentialBinding) || livetransfer.CredentialDetail(err) != "binding_mismatch" || codeOf(err) != problem.Conflict {
		t.Errorf("an edited row: %v", err)
	}
	if _, err := svc.Test(ctx, c.ID, time.Second); codeOf(err) != problem.Conflict {
		t.Errorf("a test of an edited row: %v", err)
	}
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.transfer_connection SET host = '203.0.113.5'`); err != nil {
		t.Fatal(err)
	}
	// a secret that is gone is credential_missing, and the answer is still the one of the contract
	store.Lose(id1)
	if _, _, err := svc.Use(ctx, c.ID); !errors.Is(err, livetransfer.ErrCredentialMissing) || livetransfer.CredentialDetail(err) != "credential_missing" || codeOf(err) != problem.ServiceUnavailable {
		t.Errorf("a missing secret: %v", err)
	}
	// the login is entered again at the same address: a new secret under the same row
	if _, _, err := svc.Update(ctx, c.ID, transferconn.Input{Database: "again"}); codeOf(err) != problem.ServiceUnavailable {
		t.Errorf("a change that needs the old login when it cannot be read: %v", err)
	}
	if _, _, err := svc.Update(ctx, c.ID, transferconn.Input{Secrets: transferconn.Secrets{transferconn.SecretPassword: []byte("entered-again-1")}}); err != nil {
		t.Fatalf("the login cannot be entered again at the same address: %v", err)
	}
	if _, sec, err := svc.Use(ctx, c.ID); err != nil || string(sec[transferconn.SecretPassword]) != "entered-again-1" {
		t.Errorf("%v", err)
	}
}

// A check that refuses the new login leaves the old one in force, and the answer is the validation of the contract.
func TestAnUpdateThatTheOtherServerRefusesKeepsTheOldLogin(t *testing.T) {
	ctx := context.Background()
	store := newMem(true)
	svc, _ := newService(t, store)
	c, err := svc.Create(ctx, alice, input("check"))
	if err != nil {
		t.Fatal(err)
	}
	svc.Check = func(_ context.Context, _ transferconn.Connection, s transferconn.Secrets) error {
		if string(s[transferconn.SecretPassword]) == "wrong-password" {
			return errors.New("password authentication failed for user")
		}
		return nil
	}
	_, _, err = svc.Update(ctx, c.ID, transferconn.Input{Secrets: transferconn.Secrets{transferconn.SecretPassword: []byte("wrong-password")}})
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.ValidationFailed || len(p.Errors) != 1 || p.Errors[0].Code != "check_failed" || strings.Contains(err.Error(), "authentication") {
		t.Fatalf("%v", err)
	}
	if _, sec, err := svc.Use(ctx, c.ID); err != nil || string(sec[transferconn.SecretPassword]) != "pa55-word-pa55" {
		t.Errorf("the old login is not in force: %v", err)
	}
	if _, _, err := svc.Update(ctx, c.ID, transferconn.Input{Secrets: transferconn.Secrets{transferconn.SecretPassword: []byte("right-password")}}); err != nil {
		t.Errorf("%v", err)
	}
}
