// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/jackc/pgx/v5"
)

// One server can hold the primaries of several groups (the normal state after a failover). Their restores of one restore id must each replay the WAL of their own lineage:
// with one state file per restore the group restored first fetched the WAL of the group restored last, and the whole cluster stayed down.
func TestTwoGroupsOfOneServerAreRestoredEachFromItsOwnLineage(t *testing.T) {
	ctx := context.Background()
	rigs := []*pgRig{newRig(t), newRig(t)}
	rows := []int{100, 200}
	var refs []engine.BackupRef
	for i, r := range rigs {
		c := r.conn()
		if _, err := c.Exec(ctx, fmt.Sprintf(`CREATE TABLE t AS SELECT generate_series(1, %d) i`, rows[i])); err != nil {
			t.Fatal(err)
		}
		_ = c.Close(ctx)
		ref, err := r.eng.Backup(ctx, r.inst, r.lin, engine.Full, r.opts())
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, ref)
	}
	// the server that restores both has one data directory of kingresd
	exe, _ := os.Executable()
	server := t.TempDir()
	dataDir := filepath.Join(rigs[0].in.Root, "server")
	eng := native.New(native.Options{Helper: exe, DataDir: dataDir, BinDir: pgtest.BinDir(), ScratchRoot: filepath.Join(server, "sc")})
	var dirs []string
	var options [][]string
	for i, r := range rigs {
		var opts []string
		dir := filepath.Join(rigs[0].in.Root, "restored-"+strconv.Itoa(i))
		ro := engine.RestoreOpts{BinDir: pgtest.BinDir(), RestoreID: 7, StateInstance: 100 + i, Instance: true, StartOptions: &opts}
		if err := eng.Restore(ctx, r.lin, refs[i], engine.RecoveryTarget{Kind: engine.TargetImmediate}, dir, ro); err != nil {
			t.Fatal(err)
		}
		dirs, options = append(dirs, dir), append(options, opts)
	}
	for i, dir := range dirs {
		auto, err := os.OpenFile(filepath.Join(dir, "postgresql.auto.conf"), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range options[i] {
			name, value, _ := strings.Cut(o, "=")
			fmt.Fprintf(auto, "%s = '%s'\n", name, strings.ReplaceAll(value, "'", "''"))
		}
		fmt.Fprint(auto, "archive_mode = 'off'\nsummarize_wal = 'off'\n")
		_ = auto.Close()
		port := pgtest.FreePort(t)
		log := filepath.Join(dir, "start.log")
		start := exec.Command(filepath.Join(pgtest.BinDir(), "pg_ctl"), "-D", dir, "-l", log, "-o", fmt.Sprintf("-p %d -c listen_addresses=127.0.0.1 -c unix_socket_directories=", port), "-w", "-t", "60", "start")
		if b, err := start.CombinedOutput(); err != nil {
			lb, _ := os.ReadFile(log)
			t.Fatalf("group %d: starting the restored instance: %v\n%s\n%s", i, err, b, lb)
		}
		t.Cleanup(func() {
			_ = exec.Command(filepath.Join(pgtest.BinDir(), "pg_ctl"), "-D", dir, "-m", "immediate", "-w", "stop").Run()
		})
		dsn, _ := pgconninfo.Format(pgconninfo.Pair{Key: "host", Value: "127.0.0.1"}, pgconninfo.Pair{Key: "port", Value: strconv.Itoa(port)}, pgconninfo.Pair{Key: "dbname", Value: "postgres"},
			pgconninfo.Pair{Key: "user", Value: instance.ServiceRole}, pgconninfo.Pair{Key: "password", Value: pgtest.Password}, pgconninfo.Pair{Key: "sslmode", Value: "disable"})
		var c *pgx.Conn
		for end := time.Now().Add(60 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			if c, err = pgx.Connect(ctx, dsn); err == nil {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("group %d: %v", i, err)
			}
		}
		if got := rigs[i].count(c, `SELECT count(*) FROM t`); got != rows[i] {
			t.Errorf("group %d has %d rows, want its own %d", i, got, rows[i])
		}
		_ = c.Close(ctx)
	}
}
