// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package avharness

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

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

const probeC = `#include <stdio.h>
#include <time.h>
#include <sys/time.h>
int main(void) {
	struct timespec r, b, m; struct timeval tv;
	clock_gettime(CLOCK_REALTIME, &r); clock_gettime(CLOCK_BOOTTIME, &b); clock_gettime(CLOCK_MONOTONIC, &m);
	gettimeofday(&tv, NULL);
	printf("%lld %lld %lld %lld %lld\n", (long long) r.tv_sec, (long long) b.tv_sec, (long long) m.tv_sec, (long long) tv.tv_sec, (long long) time(NULL));
	return 0;
}
`

func testRoot(t *testing.T) string {
	t.Helper()
	root := os.Getenv("KINGRES_TEST_ROOT")
	if root == "" {
		t.Skip("KINGRES_TEST_ROOT is not set (the test runs inside the WSL runner, which sets it)")
	}
	d, err := os.MkdirTemp(root, "shimtest-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

func probe(t *testing.T, bin, preload, off string) [5]int64 {
	t.Helper()
	cmd := exec.Command(bin)
	cmd.Env = []string{"LD_PRELOAD=" + preload, "KG_TIMESHIM_FILE=" + off}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var v [5]int64
	for i, f := range strings.Fields(string(out)) {
		v[i], _ = strconv.ParseInt(f, 10, 64)
	}
	return v
}

// Each clock has its own offset, and the offsets move while the process runs (the file is mapped).
func TestShimMovesEachClockSeparately(t *testing.T) {
	if _, err := exec.LookPath("gcc"); err != nil {
		t.Skip("no C compiler")
	}
	dir := testRoot(t)
	lib, err := buildShimLib()
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "probe.c")
	if err := os.WriteFile(src, []byte(probeC), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "probe")
	if out, err := exec.Command("gcc", "-o", bin, src).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	s := &shim{offFile: filepath.Join(dir, "off")}
	if err := os.WriteFile(s.offFile, make([]byte, 24), 0o600); err != nil {
		t.Fatal(err)
	}
	base := probe(t, bin, lib, s.offFile)
	if err := s.set(time.Hour, 2*time.Hour, -30*time.Minute); err != nil {
		t.Fatal(err)
	}
	got := probe(t, bin, lib, s.offFile)
	near := func(what string, d, want int64) {
		t.Helper()
		if d < want-3 || d > want+3 {
			t.Errorf("%s moved by %d s, want %d", what, d, want)
		}
	}
	near("CLOCK_REALTIME", got[0]-base[0], 3600)
	near("CLOCK_BOOTTIME", got[1]-base[1], 7200)
	near("CLOCK_MONOTONIC", got[2]-base[2], -1800)
	near("gettimeofday", got[3]-base[3], 3600)
	near("time", got[4]-base[4], 3600)
	if err := s.add(-time.Hour, 0, 0); err != nil {
		t.Fatal(err)
	}
	if got = probe(t, bin, lib, s.offFile); got[0]-base[0] > 3 || got[0]-base[0] < -3 || got[1]-base[1] < 7195 {
		t.Errorf("after add: %v from %v", got, base)
	}
	// without the variable the library does nothing
	cmd := exec.Command(bin)
	cmd.Env = []string{"LD_PRELOAD=" + lib}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if f := strings.Fields(string(out)); len(f) != 5 {
		t.Errorf("probe without the file: %q", out)
	}
}

// The whole path the cluster uses: a directory of programs whose pg_ctl loads the shim, an instance started with it,
// and a clock step that the instance sees at its next statement, then undone.
func TestShimMovesTheClockOfAnInstance(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set")
	}
	if _, err := exec.LookPath("gcc"); err != nil {
		t.Skip("no C compiler")
	}
	dir := testRoot(t)
	lib, err := buildShimLib()
	if err != nil {
		t.Fatal(err)
	}
	real := pgtest.BinDir()
	binDir := filepath.Join(dir, "pgbin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	s := &shim{binDir: binDir, offFile: filepath.Join(dir, "off")}
	if err := os.WriteFile(s.offFile, make([]byte, 24), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(real)
	for _, e := range entries {
		if e.Name() != "pg_ctl" {
			_ = os.Symlink(filepath.Join(real, e.Name()), filepath.Join(binDir, e.Name()))
		}
	}
	script := fmt.Sprintf("#!/bin/sh\nLD_PRELOAD='%s'\nKG_TIMESHIM_FILE='%s'\nexport LD_PRELOAD KG_TIMESHIM_FILE\nexec '%s' \"$@\"\n", lib, s.offFile, filepath.Join(real, "pg_ctl"))
	if err := os.WriteFile(filepath.Join(binDir, "pg_ctl"), []byte(script), 0o700); err != nil { //nolint:gosec // test script
		t.Fatal(err)
	}
	data := filepath.Join(dir, "data")
	if out, err := exec.Command(filepath.Join(binDir, "initdb"), "-D", data, "-A", "trust", "-U", "postgres").CombinedOutput(); err != nil {
		t.Fatalf("initdb: %v\n%s", err, out)
	}
	port := pgtest.FreePort(t)
	sock := filepath.Join(dir, "s")
	_ = os.MkdirAll(sock, 0o700)
	start := exec.Command(filepath.Join(binDir, "pg_ctl"), "start", "-D", data, "-w", "-t", "60", "-l", filepath.Join(dir, "log"),
		"-o", fmt.Sprintf("-p %d -c listen_addresses=127.0.0.1 -c unix_socket_directories=%s", port, sock))
	if out, err := start.CombinedOutput(); err != nil {
		t.Fatalf("pg_ctl start: %v\n%s", err, out)
	}
	defer func() {
		_ = exec.Command(filepath.Join(real, "pg_ctl"), "stop", "-D", data, "-m", "immediate", "-w").Run()
	}()

	ctx := context.Background()
	dsn, err := pgconninfo.Format(pgconninfo.Pair{Key: "host", Value: "127.0.0.1"}, pgconninfo.Pair{Key: "port", Value: strconv.Itoa(port)}, pgconninfo.Pair{Key: "user", Value: "postgres"}, pgconninfo.Pair{Key: "dbname", Value: "postgres"}, pgconninfo.Pair{Key: "sslmode", Value: "disable"})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	skew := func() float64 {
		var d float64
		if err := conn.QueryRow(ctx, "SELECT extract(epoch FROM now()) - $1", float64(time.Now().UnixNano())/1e9).Scan(&d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := skew(); d > 3 || d < -3 {
		t.Fatalf("the instance is %f s off before any step", d)
	}
	if err := s.add(2*time.Hour, 0, 0); err != nil {
		t.Fatal(err)
	}
	if d := skew(); d < 7195 || d > 7205 {
		t.Errorf("after a step of two hours now() is %f s ahead", d)
	}
	if err := s.add(-3*time.Hour, 0, 0); err != nil {
		t.Fatal(err)
	}
	if d := skew(); d > -3595 || d < -3605 {
		t.Errorf("after a step back now() is %f s off", d)
	}
	if err := s.set(0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if d := skew(); d > 3 || d < -3 {
		t.Errorf("after the reset now() is %f s off", d)
	}
}
