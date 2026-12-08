// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package transferconn_test

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

// pair makes two services over two connections to one system database, so that two requests can really run at the same time.
func pair(t *testing.T, store transferconn.SecretStore, wrap func(livetransfer.Records) livetransfer.Records) (a, b *transferconn.Service) {
	t.Helper()
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	if _, err := sysdb.Migrate(ctx, in.Connect(t, "kingres_system")); err != nil {
		t.Fatal(err)
	}
	mk := func() *transferconn.Service {
		conn := in.Connect(t, "kingres_system")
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
		raw := rs
		if wrap != nil {
			rs = wrap(rs)
		}
		return &transferconn.Service{Records: rs, Store: store, Pending: livetransfer.SecretPending{Records: raw}, Guard: &transferconn.Guard{
			Resolve:      func(context.Context, string) ([]netip.Addr, error) { return nil, errors.New("none") },
			ClusterAddrs: func(context.Context) ([]netip.Addr, error) { return nil, nil },
			LocalAddrs:   func() ([]netip.Addr, error) { return nil, nil },
		}}
	}
	return mk(), mk()
}

func passwordOf(m *transferconn.MemStore) string {
	for _, s := range m.Data {
		return string(s[transferconn.SecretPassword])
	}
	return ""
}

// A delete that comes while an update holds the connection waits for it: the secret of the update is not written for a row that is gone.
func TestADeleteWaitsForAnUpdateAndLeavesNoSecret(t *testing.T) {
	ctx := context.Background()
	h := newMem(true)
	a, b := pair(t, h, nil)
	c, err := a.Create(ctx, alice, input("race"))
	if err != nil {
		t.Fatal(err)
	}
	deleted := make(chan error, 1)
	h.OnWrite = func(transferconn.Write) { // inside the update, after it has the row and before it has written the secret
		go func() { deleted <- b.Delete(ctx, c.ID) }()
		select {
		case err := <-deleted:
			t.Errorf("the delete did not wait for the update: %v", err)
			deleted <- err
		case <-time.After(1500 * time.Millisecond):
		}
	}
	if _, _, err := a.Update(ctx, c.ID, transferconn.Input{Secrets: transferconn.Secrets{transferconn.SecretPassword: []byte("rotated-password")}}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-deleted:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the delete never went on")
	}
	if len(h.Data) != 0 {
		t.Errorf("the store holds %d secrets of a connection that is gone", len(h.Data))
	}
	if _, err := a.Get(ctx, c.ID); codeOf(err) != problem.NotFound {
		t.Errorf("%v", err)
	}
}

// Two updates at once do not lose a rotation: the second waits, reads what the first wrote and writes after it.
func TestTwoUpdatesAtOnceKeepBothRotations(t *testing.T) {
	ctx := context.Background()
	h := newMem(true)
	a, b := pair(t, h, nil)
	c, err := a.Create(ctx, alice, input("two"))
	if err != nil {
		t.Fatal(err)
	}
	_, root := certPair(t)
	second := make(chan error, 1)
	var once sync.Once
	h.OnWrite = func(transferconn.Write) {
		once.Do(func() { h.OnWrite = nil })
		go func() { // a rotation of the root certificate while the first rotates the password
			_, _, err := b.Update(ctx, c.ID, transferconn.Input{Secrets: transferconn.Secrets{transferconn.SecretRootCertificate: root}})
			second <- err
		}()
		time.Sleep(700 * time.Millisecond)
	}
	if _, _, err := a.Update(ctx, c.ID, transferconn.Input{Secrets: transferconn.Secrets{transferconn.SecretPassword: []byte("first-rotation")}}); err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	for _, s := range h.Data {
		if string(s[transferconn.SecretPassword]) != "first-rotation" || len(s[transferconn.SecretRootCertificate]) == 0 {
			t.Errorf("a rotation was lost: password %q, root %d bytes", s[transferconn.SecretPassword], len(s[transferconn.SecretRootCertificate]))
		}
	}
}

// When the row cannot be written the old login stays: the new secret is put back as it was.
func TestAFailedUpdateKeepsTheOldPassword(t *testing.T) {
	ctx := context.Background()
	m := newMem(true)
	failing := false
	a, _ := pair(t, m, func(rs livetransfer.Records) livetransfer.Records {
		return livetransfer.Records{Run: func(ctx context.Context, f func(tx pgx.Tx) error) error {
			return rs.Run(ctx, func(tx pgx.Tx) error {
				if err := f(tx); err != nil {
					return err
				}
				if failing {
					return errors.New("the commit failed")
				}
				return nil
			})
		}}
	})
	c, err := a.Create(ctx, alice, input("keep"))
	if err != nil {
		t.Fatal(err)
	}
	failing = true
	if _, _, err := a.Update(ctx, c.ID, transferconn.Input{Secrets: transferconn.Secrets{transferconn.SecretPassword: []byte("never-committed")}}); err == nil {
		t.Fatal("the update did not fail")
	}
	if got := passwordOf(m); got != "pa55-word-pa55" {
		t.Errorf("the password after a failed update is %q", got)
	}
}

// An update that gives nothing is refused, one that changes nothing keeps the last test, a certificate that does not match the stored
// key is a clear error, and what changed is named.
func TestUpdateOfNothingAndOfACertificate(t *testing.T) {
	ctx := context.Background()
	m := newMem(true)
	a, _ := pair(t, m, nil)
	key, cert := certPair(t)
	in := input("certs")
	in.Secrets = transferconn.Secrets{transferconn.SecretClientKey: key, transferconn.SecretClientCertificate: cert}
	c, err := a.Create(ctx, alice, in)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.RecordTest(ctx, c.ID, "ok", 180003); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.Update(ctx, c.ID, transferconn.Input{}); codeOf(err) != problem.ValidationFailed {
		t.Errorf("an empty update: %v", err)
	}
	// The same values again change nothing and the last test stays.
	u, changed, err := a.Update(ctx, c.ID, transferconn.Input{Port: 5432, Host: "203.0.113.5"})
	if err != nil || len(changed) != 0 || u.LastTestCode == nil || *u.LastTestCode != "ok" {
		t.Errorf("%+v %v %v", u, changed, err)
	}
	// A certificate for another key does not match the key that is stored with it.
	_, other := certPair(t)
	if _, _, err := a.Update(ctx, c.ID, transferconn.Input{Secrets: transferconn.Secrets{transferconn.SecretClientCertificate: other}}); codeOf(err) != problem.ValidationFailed {
		t.Errorf("a certificate that does not match the stored key: %v", err)
	}
	// What changed is named, and nothing else.
	u, changed, err = a.Update(ctx, c.ID, transferconn.Input{Database: "elsewhere"})
	if err != nil || len(changed) != 1 || changed[0] != "databaseName" || u.LastTestCode != nil {
		t.Errorf("%+v %v %v", u, changed, err)
	}
}

// The test works from what it read and writes its result only into the row that it read; a row that is gone is 404.
func TestATestWritesOnlyIntoTheRowItRead(t *testing.T) {
	ctx := context.Background()
	m := newMem(true)
	a, b := pair(t, m, nil)
	release := make(chan struct{})
	entered := make(chan struct{}, 4)
	a.Guard.Dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
		entered <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, errors.New("the other end is down")
	}
	c, err := a.Create(ctx, alice, input("probe"))
	if err != nil {
		t.Fatal(err)
	}
	// 1. The connection is changed while the probe runs: its result belongs to the old row and is not written.
	res := make(chan error, 1)
	go func() { _, err := a.Test(ctx, c.ID, 20*time.Second); res <- err }()
	<-entered
	if _, _, err := b.Update(ctx, c.ID, transferconn.Input{Database: "changed", Secrets: transferconn.Secrets{transferconn.SecretPassword: []byte("new-password!")}}); err != nil {
		t.Fatal(err)
	}
	release <- struct{}{}
	if err := <-res; err != nil {
		t.Fatal(err)
	}
	if got, _ := b.Get(ctx, c.ID); got.LastTestCode != nil {
		t.Errorf("the result of a test of the old row was written: %v", *got.LastTestCode)
	}
	// 2. The connection is deleted while the probe runs: 404, and nothing is written.
	go func() { _, err := a.Test(ctx, c.ID, 20*time.Second); res <- err }()
	<-entered
	if err := b.Delete(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	release <- struct{}{}
	if err := <-res; codeOf(err) != problem.NotFound {
		t.Errorf("a connection that went during its test: %v", err)
	}
	// 3. A test of a row that did not change records its result.
	c2, err := a.Create(ctx, alice, input("probe2"))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, err := a.Test(ctx, c2.ID, 20*time.Second); res <- err }()
	<-entered
	release <- struct{}{}
	if err := <-res; err != nil {
		t.Fatal(err)
	}
	if got, _ := a.Get(ctx, c2.ID); got.LastTestCode == nil || *got.LastTestCode != transferconn.CodeUnreachable {
		t.Errorf("%+v", got.LastTestCode)
	}
}

func pendingCount(t *testing.T, a *transferconn.Service) int {
	t.Helper()
	l, err := a.Pending.Older(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	return len(l)
}

// A create whose commit fails leaves nothing: the secret is removed and the list is empty. When the removal fails too, the secret stays on the list and the sweep
// removes it; a secret that a row names is never removed by the sweep.
func TestAFailedCreateLeavesNoSecretThatNobodyFinds(t *testing.T) {
	ctx := context.Background()
	m := newMem(true)
	failing := true
	a, _ := pair(t, m, func(rs livetransfer.Records) livetransfer.Records {
		return livetransfer.Records{Run: func(ctx context.Context, f func(tx pgx.Tx) error) error {
			return rs.Run(ctx, func(tx pgx.Tx) error {
				if err := f(tx); err != nil {
					return err
				}
				if failing {
					return errors.New("the commit failed")
				}
				return nil
			})
		}}
	})
	if _, err := a.Create(ctx, alice, input("lost")); err == nil {
		t.Fatal("the create did not fail")
	}
	if len(m.Data) != 0 || pendingCount(t, a) != 0 {
		t.Fatalf("%d secrets, %d on the list", len(m.Data), pendingCount(t, a))
	}
	// the removal fails as well: the id stays on the list
	m.RemoveErr = errors.New("the store is down")
	var told []string
	a.Warn = func(msg, id string) { told = append(told, id) }
	if _, err := a.Create(ctx, alice, input("lost2")); err == nil {
		t.Fatal("the create did not fail")
	}
	if len(m.Data) != 1 || pendingCount(t, a) != 1 || len(told) != 1 {
		t.Fatalf("%d secrets, %d on the list, told %v", len(m.Data), pendingCount(t, a), told)
	}
	for id := range m.Data {
		if told[0] != id {
			t.Errorf("told of %q, the secret is %q", told[0], id)
		}
	}
	m.RemoveErr = nil
	removed, failed, err := a.Sweep(ctx, 0)
	if err != nil || removed != 1 || len(failed) != 0 || len(m.Data) != 0 || pendingCount(t, a) != 0 {
		t.Errorf("sweep: %d %v %v; %d secrets, %d on the list", removed, failed, err, len(m.Data), pendingCount(t, a))
	}
	// the list keeps no secret that a row names
	failing = false
	c, err := a.Create(ctx, alice, input("kept"))
	if err != nil {
		t.Fatal(err)
	}
	var sid string
	if c.ID == 0 || len(m.Data) != 1 {
		t.Fatalf("%+v", c)
	}
	for id := range m.Data {
		sid = id
	}
	if err := a.Pending.Mark(ctx, sid, "transfer.connection"); err != nil {
		t.Fatal(err)
	}
	if removed, _, _ := a.Sweep(ctx, 0); removed != 0 || len(m.Data) != 1 || pendingCount(t, a) != 0 {
		t.Errorf("the sweep touched a secret that a row names: removed %d, %d secrets, %d on the list", removed, len(m.Data), pendingCount(t, a))
	}
}

// A change of the binding whose old secret cannot be removed leaves the old id on the list; the sweep removes it and the new secret stays.
func TestARebindWhoseOldSecretStaysIsSweptLater(t *testing.T) {
	ctx := context.Background()
	m := newMem(true)
	a, _ := pair(t, m, nil)
	c, err := a.Create(ctx, alice, input("rebind"))
	if err != nil {
		t.Fatal(err)
	}
	m.RemoveErr = errors.New("the store is down")
	if _, _, err := a.Update(ctx, c.ID, transferconn.Input{Database: "other"}); err != nil {
		t.Fatal(err)
	}
	if len(m.Data) != 2 || pendingCount(t, a) != 1 {
		t.Fatalf("%d secrets, %d on the list", len(m.Data), pendingCount(t, a))
	}
	m.RemoveErr = nil
	if removed, _, err := a.Sweep(ctx, 0); err != nil || removed != 1 || len(m.Data) != 1 {
		t.Fatalf("%d %v, %d secrets", removed, err, len(m.Data))
	}
	if _, sec, err := a.Use(ctx, c.ID); err != nil || string(sec[transferconn.SecretPassword]) != "pa55-word-pa55" {
		t.Errorf("the connection lost its login: %v", err)
	}
}

// Both the new and the old secret of a rebind are on the list before the row commits, so that a crash after the commit leaves nothing unlisted.
func TestARebindPutsTheOldSecretOnTheListBeforeTheCommit(t *testing.T) {
	ctx := context.Background()
	m := newMem(true)
	a, b := pair(t, m, nil)
	c, err := a.Create(ctx, alice, input("listed"))
	if err != nil {
		t.Fatal(err)
	}
	var seen = -1
	m.OnWrite = func(transferconn.Write) { // inside the update, before the row is committed
		_ = b.Pending.Records.Run(ctx, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.live_transfer_secret_pending`).Scan(&seen)
		})
	}
	if _, _, err := a.Update(ctx, c.ID, transferconn.Input{Database: "other"}); err != nil {
		t.Fatal(err)
	}
	if seen != 2 {
		t.Errorf("%d ids were on the list before the commit, want the new and the old", seen)
	}
}
