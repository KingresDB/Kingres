// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcframe

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

func spoolFiles(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

// A transaction larger than the memory bound (and than the old in-memory quota) is delivered with its events on disk, read back one by one, and its file goes
// away on Ack; the transaction after it flows.
func TestATransactionAboveTheMemoryQuotaGoesToTheSpool(t *testing.T) {
	fr, conn := newPair(t)
	const fragments, per = 400, 4000 // about 1.6 MB of rows in 400 fragments
	go func() {
		fr.handshake("oracle", "start")
		fr.drain()
		_ = fr.wr.Write(structureFrame)
		for i := 0; i < fragments; i++ {
			if fr.wr.Write(txnFrame(1, i, i == fragments-1, per)) != nil {
				return
			}
		}
		_ = fr.wr.Write(txnFrame(2, 0, true, 10))
	}()
	dir := filepath.Join(t.TempDir(), "spool")
	o := startOpts()
	o.SpoolDir, o.SpoolMemBytes = dir, 16<<10
	o.SpoolQuota = 8 << 20 // disk quota: above the transaction (the memory-only receiver refuses 1.6 MB under 1 MiB)
	c, err := Open(context.Background(), conn, o)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := c.Next(ctx); err != nil { // structure
		t.Fatal(err)
	}
	it, err := c.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tx := it.(*cce.Txn)
	if tx.Spooled == nil || len(tx.Events) != 0 || tx.EventCount() != fragments || !tx.Final || tx.Seq != 1 || tx.Position.Kind != cce.KindOracle {
		t.Fatalf("spooled=%v events=%d count=%d %+v", tx.Spooled != nil, len(tx.Events), tx.EventCount(), tx.Position)
	}
	if n := len(spoolFiles(t, dir)); n != 1 {
		t.Fatalf("%d files in the spool", n)
	}
	// two reads give the same events, in order, each with its own row
	for pass := 0; pass < 2; pass++ {
		n := 0
		err := tx.EachEvent(func(e *cce.Event) error {
			if e.Op != cce.OpInsert || len(e.After) != 1 {
				t.Fatalf("event %d: %+v", n, e)
			}
			n++
			return nil
		})
		if err != nil || n != fragments {
			t.Fatalf("pass %d: %d events, %v", pass, n, err)
		}
	}
	if c.Held() < int64(fragments*per) {
		t.Fatalf("held %d: the disk bytes count against the quota", c.Held())
	}
	if err := c.Ack(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if n := len(spoolFiles(t, dir)); n != 0 {
		t.Fatalf("%d files after Ack", n)
	}
	if err := tx.EachEvent(func(*cce.Event) error { return nil }); err == nil {
		t.Fatal("a released transaction can still be read")
	}
	it, err = c.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if tx2 := it.(*cce.Txn); tx2.Spooled != nil || len(tx2.Events) != 1 || tx2.Seq != 2 {
		t.Fatalf("%+v", tx2)
	}
}

// A fragmented transaction below the memory bound stays in memory and makes no file; Load makes a spooled one a plain one.
func TestSmallFragmentedTransactionStaysInMemoryAndLoadWorks(t *testing.T) {
	fr, conn := newPair(t)
	go func() {
		fr.handshake("oracle", "start")
		fr.drain()
		_ = fr.wr.Write(structureFrame)
		for i := 0; i < 3; i++ {
			_ = fr.wr.Write(txnFrame(1, i, i == 2, 50))
		}
		for i := 0; i < 30; i++ {
			_ = fr.wr.Write(txnFrame(2, i, i == 29, 2000))
		}
	}()
	dir := t.TempDir()
	o := startOpts()
	o.SpoolDir, o.SpoolMemBytes = dir, 16<<10
	c, err := Open(context.Background(), conn, o)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, _ = c.Next(ctx)
	it, err := c.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if tx := it.(*cce.Txn); tx.Spooled != nil || len(tx.Events) != 3 {
		t.Fatalf("%+v", tx)
	}
	if n := len(spoolFiles(t, dir)); n != 0 {
		t.Fatalf("%d files for a small transaction", n)
	}
	it, err = c.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tx := it.(*cce.Txn)
	if tx.Spooled == nil || tx.EventCount() != 30 {
		t.Fatalf("%+v", tx)
	}
	if err := tx.Load(); err != nil || len(tx.Events) != 30 {
		t.Fatalf("%d %v", len(tx.Events), err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if n := len(spoolFiles(t, dir)); n != 0 {
		t.Fatalf("%d files after Close", n)
	}
}

// The disk quota is the last bound: a transaction larger than it ends the stream with ErrSpoolQuota and leaves no file behind.
func TestSpoolQuotaStillStopsAnImpossibleTransaction(t *testing.T) {
	fr, conn := newPair(t)
	go func() {
		fr.handshake("oracle", "start")
		fr.drain()
		_ = fr.wr.Write(structureFrame)
		for i := 0; i < 400; i++ {
			if fr.wr.Write(txnFrame(1, i, false, 4000)) != nil {
				return
			}
		}
	}()
	dir := t.TempDir()
	o := startOpts()
	o.SpoolDir, o.SpoolMemBytes, o.SpoolQuota = dir, 16<<10, 300<<10
	c, err := Open(context.Background(), conn, o)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, _ = c.Next(ctx)
	if _, err := c.Next(ctx); !errors.Is(err, ErrSpoolQuota) {
		t.Fatalf("want ErrSpoolQuota, got %v", err)
	}
	c.Close()
	for i := 0; i < 100 && len(spoolFiles(t, dir)) > 0; i++ { // the reader goroutine removes the file as it ends
		time.Sleep(20 * time.Millisecond)
	}
	if n := len(spoolFiles(t, dir)); n != 0 {
		t.Fatalf("%d files left", n)
	}
}

func TestCleanSpoolRemovesOnlyItsOwnFiles(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{SpoolPrefix + "1.spool", SpoolPrefix + "2.spool", "other.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := CleanSpool(dir); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(spoolFiles(t, dir), ","); got != "other.txt" {
		t.Fatal(got)
	}
	if err := CleanSpool(filepath.Join(dir, "missing")); err != nil {
		t.Fatal(err)
	}
}
