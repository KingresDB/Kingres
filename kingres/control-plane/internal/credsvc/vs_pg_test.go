// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package credsvc_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The items "needs verification" of the design (credential-store-040.md section 15) that a real PostgreSQL settles. They run against the test instance of
// the installation under test (PostgreSQL 18 and 19 here); the targets 16 and 17 of V-S3 are not in this environment and are listed as not verified.

// V-S4: the Go client of kingresd has require_auth (pgx v5), and it refuses a server that offers another method than the one required. The pgx module in go.mod
// has it; this test shows the effect.
func TestVS4RequireAuthInTheGoClient(t *testing.T) {
	in := pgtest.Start(t, nil)
	cfg, err := pgx.ParseConfig(in.DSN("postgres"))
	if err != nil {
		t.Fatal(err)
	}
	try := func(method string) error {
		c := cfg.Copy()
		c.Config.RequireAuth = method
		conn, err := pgx.ConnectConfig(context.Background(), c)
		if err == nil {
			_ = conn.Close(context.Background())
		}
		return err
	}
	if err := try("scram-sha-256"); err != nil {
		t.Fatalf("a server that offers SCRAM is accepted when SCRAM is required: %v", err)
	}
	for _, refused := range []string{"password", "md5", "none", "gss"} {
		if err := try(refused); err == nil {
			t.Errorf("require_auth=%s: a SCRAM server was accepted", refused)
		}
	}
}

// V-S2: libpq reads the password file only when it is a plain file, so a pipe or /dev/fd/N cannot replace the 0600 file on the memory file system (G4). The fallback
// that the design wrote stays: a 0600 file, unlinked at once.
func TestVS2PgpassfileMustBeAPlainFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("pipes and file modes of Linux")
	}
	bin := pgtest.BinDir()
	psql := filepath.Join(bin, "psql")
	if _, err := os.Stat(psql); err != nil {
		t.Skip("no psql in KINGRES_PG_BIN")
	}
	in := pgtest.Start(t, nil)
	home := t.TempDir()
	run := func(passfile string) (string, error) {
		cmd := exec.Command(psql, "-w", "-h", "127.0.0.1", "-p", fmt.Sprint(in.Port), "-U", instance.ServiceRole, "-d", "postgres", "-Atc", "select 1")
		cmd.Env = []string{"HOME=" + home, "PGPASSFILE=" + passfile, "PGSSLMODE=disable", "PATH=" + os.Getenv("PATH")}
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		return out.String(), err
	}
	line := fmt.Sprintf("127.0.0.1:%d:*:%s:%s\n", in.Port, instance.ServiceRole, pgtest.Password)
	good := filepath.Join(home, "pw")
	if err := os.WriteFile(good, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := run(good); err != nil || !strings.Contains(out, "1") {
		t.Fatalf("a plain 0600 file: %v %s", err, out)
	}
	wide := filepath.Join(home, "wide")
	if err := os.WriteFile(wide, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(wide, 0o644)
	if out, err := run(wide); err == nil || !strings.Contains(out, "group or world access") {
		t.Errorf("a file that others can read is ignored by libpq: %v %s", err, out)
	}
	fifo := filepath.Join(home, "pipe")
	if out, err := exec.Command("mkfifo", "-m", "600", fifo).CombinedOutput(); err != nil {
		t.Skipf("no pipes here: %v %s", err, out)
	}
	go func() { // a writer that never blocks the test: if libpq did open the pipe it would read the line
		f, err := os.OpenFile(fifo, os.O_WRONLY, 0)
		if err == nil {
			_, _ = f.WriteString(line)
			_ = f.Close()
		}
	}()
	out, err := run(fifo)
	if err == nil || !strings.Contains(out, "not a plain file") {
		t.Errorf("a pipe as the password file must be refused by libpq: %v %s", err, out)
	}
	if strings.Contains(out, pgtest.Password) {
		t.Errorf("libpq printed the password: %s", out)
	}
	// /dev/fd/N is the same: the file behind it is a pipe
	if out, err := run("/dev/stdin"); err == nil || !strings.Contains(out, "plain file") && !strings.Contains(out, "password") {
		t.Errorf("/dev/stdin: %v %s", err, out)
	}
}

func readLogs(t *testing.T, in *pgtest.Instance) string {
	t.Helper()
	dir, err := in.Manager.LogDir(in.ID)
	if err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(dir)
	var b strings.Builder
	for _, e := range ents {
		d, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		b.Write(d)
	}
	return b.String()
}

func waitLog(t *testing.T, in *pgtest.Instance, marker string) string {
	t.Helper()
	for i := 0; i < 100; i++ {
		if l := readLogs(t, in); strings.Contains(l, marker) {
			return l
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("the marker %q did not reach the log", marker)
	return ""
}

// V-S3: on this PostgreSQL major, a superuser session of a push can set the five settings of 11.5 item 2, and with them a failing CREATE SUBSCRIPTION does not put
// the replication password in the server log, where without them (log_min_error_statement at its default error, or log_statement all) it does. The same session
// settings hide the statement from pg_stat_activity.
func TestVS3SessionSettingsKeepTheReplicationPasswordOutOfTheTargetLog(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	failing := func(c *pgx.Conn, canary string) {
		conn, ferr := pgconninfo.Format(pgconninfo.Pair{Key: "host", Value: "127.0.0.1"}, pgconninfo.Pair{Key: "port", Value: "1"}, pgconninfo.Pair{Key: "dbname", Value: "none"},
			pgconninfo.Pair{Key: "user", Value: "none"}, pgconninfo.Pair{Key: "password", Value: canary})
		if ferr != nil {
			t.Fatal(ferr)
		}
		_, err := c.Exec(ctx, "CREATE SUBSCRIPTION vs3 CONNECTION '"+strings.ReplaceAll(conn, "'", "''")+"' PUBLICATION p")
		if err == nil {
			t.Fatal("the subscription cannot work: nobody listens on port 1")
		}
	}
	sentinel := func(c *pgx.Conn, name string) string {
		if _, err := c.Exec(ctx, fmt.Sprintf("DO $$ BEGIN RAISE LOG '%s'; END $$", name)); err != nil {
			t.Fatal(err)
		}
		return waitLog(t, in, name)
	}

	// the target as the world has it: statements are logged on error (the PostgreSQL default of log_min_error_statement is error)
	plain := in.Connect(t, "postgres")
	for _, q := range []string{"SET log_min_error_statement = 'error'", "SET log_statement = 'all'"} {
		if _, err := plain.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	failing(plain, "CANARY-PLAIN-0xA1")
	log := sentinel(plain, "sentinel-plain")
	if !strings.Contains(log, "CANARY-PLAIN-0xA1") {
		t.Fatalf("the baseline must show the exposure R-H3: a failed CREATE SUBSCRIPTION is logged with its statement:\n%s", log)
	}

	// the session of the push, with the settings of 11.5 item 2: every one of them is accepted from a superuser
	hard := in.Connect(t, "postgres")
	for _, q := range []string{"SET log_statement = 'none'", "SET log_min_duration_statement = -1", "SET log_min_error_statement = 'panic'", "SET track_activities = off", "SET log_parameter_max_length_on_error = 0"} {
		if _, err := hard.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v (a login that cannot set it is treated as a non-superuser)", q, err)
		}
	}
	failing(hard, "CANARY-HARD-0xB2")
	log = sentinel(hard, "sentinel-hard")
	if strings.Contains(log, "CANARY-HARD-0xB2") {
		t.Fatalf("the hardened session still put the password in the log:\n%s", log)
	}
	// the settings of the hardened session do not leak into another session
	other := in.Connect(t, "postgres")
	var v string
	if err := other.QueryRow(ctx, "SHOW log_min_error_statement").Scan(&v); err != nil || v != "panic" {
		t.Fatalf("%q %v", v, err) // the instance's own managed setting is panic (CP-03); the hardened session did not change another one
	}

	// pg_stat_activity of a running statement of the hardened session shows no text
	var pid int
	if err := hard.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = hard.Exec(ctx, "SELECT pg_sleep(2), 'CANARY-ACTIVITY-0xC3'")
	}()
	time.Sleep(700 * time.Millisecond)
	var q string
	if err := other.QueryRow(ctx, "SELECT query FROM pg_stat_activity WHERE pid = $1", pid).Scan(&q); err != nil {
		t.Fatal(err)
	}
	<-done
	if strings.Contains(q, "CANARY-ACTIVITY") {
		t.Errorf("pg_stat_activity shows the statement of the hardened session: %q", q)
	}
}
