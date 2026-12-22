// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package hostfacts

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func writeReport(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "report.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCdcSidecarHost(t *testing.T) {
	dir := t.TempDir()
	r := Reader{CdcSocket: filepath.Join(dir, "runner.sock"), Getenv: func(string) string { return "" }}
	now := time.Date(2026, 12, 22, 10, 0, 30, 0, time.UTC)
	clock := func() time.Time { return now }

	if st := r.CdcSidecarHost(clock); st.PackageVersion != nil || st.Socket != nil || st.Runners == nil {
		t.Fatalf("no report: %+v", st)
	}
	writeReport(t, dir, `not json`)
	if st := r.CdcSidecarHost(clock); st.PackageVersion != nil {
		t.Fatalf("a report that is not JSON must not count: %+v", st)
	}
	fresh := `{"schema":1,"version":"0.6.0","protocol":1,"runtime":{"version":"21.0.5","digest":"ab"},` +
		`"drivers":[{"kind":"oracle","file":"ojdbc11.jar","version":"23.5","digest":"cd"}],"maxRunners":2,"memoryLimitBytes":2281701376,"memoryFreeBytes":1500000000,"runners":0,"at":"2026-12-22T10:00:00Z"}`
	writeReport(t, dir, fresh)
	st := r.CdcSidecarHost(clock)
	if st.PackageVersion == nil || *st.PackageVersion != "0.6.0" || st.MaxRunners == nil || *st.MaxRunners != 2 ||
		st.FreeMemoryBytes == nil || *st.FreeMemoryBytes != 1500000000 || st.Runtime == nil || st.Runtime.Version != "21.0.5" || len(st.Drivers) != 1 || st.Drivers[0].Digest != "cd" {
		t.Fatalf("a fresh report: %+v", st)
	}
	// older than CdcReportMaxAge: the sidecar counts as absent
	now = now.Add(CdcReportMaxAge)
	if st := r.CdcSidecarHost(clock); st.PackageVersion != nil || st.MaxRunners != nil {
		t.Fatalf("a stale report: %+v", st)
	}
	// another schema is not read
	writeReport(t, dir, `{"schema":2,"version":"0.6.0","at":"2026-12-22T10:00:00Z"}`)
	now = now.Add(-CdcReportMaxAge)
	if st := r.CdcSidecarHost(clock); st.PackageVersion != nil {
		t.Fatalf("schema 2: %+v", st)
	}
}

func TestCdcSidecarHostSocketAndEnvPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a Unix socket file is judged on Linux")
	}
	dir := t.TempDir()
	sock := filepath.Join(dir, "runner.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("no Unix socket here: %v", err)
	}
	defer l.Close()
	other := filepath.Join(dir, "elsewhere.json")
	if err := os.WriteFile(other, []byte(`{"schema":1,"version":"0.6.0","protocol":1,"maxRunners":1,"at":"2026-12-22T10:00:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"KINGRES_CDC_SOCKET": sock, "KINGRES_CDC_REPORT": other}
	r := Reader{Getenv: func(k string) string { return env[k] }}
	st := r.CdcSidecarHost(func() time.Time { return time.Date(2026, 12, 22, 10, 0, 5, 0, time.UTC) })
	if st.Socket == nil || *st.Socket != sock || st.PackageVersion == nil {
		t.Fatalf("socket and report from the environment: %+v", st)
	}
}

func TestCdcSidecarHostRejectsAFutureReportAndSchemas(t *testing.T) {
	dir := t.TempDir()
	r := Reader{CdcSocket: filepath.Join(dir, "runner.sock"), Getenv: func(string) string { return "" }}
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	writeReport(t, dir, `{"schema":1,"version":"0.6.0","maxRunners":1,"at":"2026-12-22T10:00:30Z"}`)
	if st := r.CdcSidecarHost(clock); st.PackageVersion == nil {
		t.Fatal("30 s ahead is within the tolerance")
	}
	writeReport(t, dir, `{"schema":1,"version":"0.6.0","maxRunners":1,"at":"2026-12-22T10:02:00Z"}`)
	if st := r.CdcSidecarHost(clock); st.PackageVersion != nil {
		t.Fatal("a report dated two minutes ahead must not count")
	}
	writeReport(t, dir, `{"schema":2,"version":"0.6.0","at":"2026-12-22T10:00:00Z"}`)
	if st := r.CdcSidecarHost(clock); st.PackageVersion != nil {
		t.Fatal("an unknown schema must not count")
	}
	big := make([]byte, maxFile+10)
	for i := range big {
		big[i] = ' '
	}
	writeReport(t, dir, string(big))
	if st := r.CdcSidecarHost(clock); st.PackageVersion != nil {
		t.Fatal("an oversized report must not count")
	}
}

func TestCdcSidecarHostReportsRunnerFailures(t *testing.T) {
	dir := t.TempDir()
	r := Reader{CdcSocket: filepath.Join(dir, "runner.sock"), Getenv: func(string) string { return "" }}
	clock := func() time.Time { return time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC) }
	writeReport(t, dir, `{"schema":1,"version":"0.6.0","maxRunners":2,"runnerFailures":2,"lastRunnerExit":"exit status 1","lastRunnerExitAt":"2026-12-22T09:59:50Z","at":"2026-12-22T10:00:00Z"}`)
	st := r.CdcSidecarHost(clock)
	if st.RunnerFailures == nil || *st.RunnerFailures != 2 || st.RunnerFailing || st.LastRunnerExit == nil || *st.LastRunnerExit != "exit status 1" || st.LastRunnerExitAt == nil {
		t.Fatalf("two failures: %+v", st)
	}
	writeReport(t, dir, `{"schema":1,"version":"0.6.0","maxRunners":2,"runnerFailures":3,"lastRunnerExit":"killed","at":"2026-12-22T10:00:00Z"}`)
	if st := r.CdcSidecarHost(clock); !st.RunnerFailing || st.LastRunnerExitAt != nil {
		t.Fatalf("three failures is failing: %+v", st)
	}
	writeReport(t, dir, `{"schema":1,"version":"0.6.0","maxRunners":2,"at":"2026-12-22T10:00:00Z"}`)
	if st := r.CdcSidecarHost(clock); st.RunnerFailing || st.LastRunnerExit != nil {
		t.Fatalf("a report without the fields: %+v", st)
	}
}
