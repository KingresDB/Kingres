// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcrun"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/hostfacts"
)

type fixedMirrors []cdcstore.Mirror

func (f fixedMirrors) ListMirrors(context.Context) ([]cdcstore.Mirror, error) { return f, nil }

// The heap of a runner comes from the environment of the sidecar, the settings file of the host or the default; it never goes through the cluster settings (a host setting, which
// panics there: trial K-T3 saw every Debezium source test return 500).
func TestRunnerHeapIsReadWithoutTheClusterSettings(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "cdc-runner.conf")
	none := func(string) string { return "" }
	if got := cdcRunnerHeapMB(none, filepath.Join(dir, "missing")); got != 512 {
		t.Errorf("default: %d", got)
	}
	if err := os.WriteFile(conf, []byte("# c\nHEAP_MB=768\nEXTRA_JVM_OPTS=\"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := cdcRunnerHeapMB(none, conf); got != 768 {
		t.Errorf("file: %d", got)
	}
	if got := cdcRunnerHeapMB(func(string) string { return "1024" }, conf); got != 1024 {
		t.Errorf("environment: %d", got)
	}
	if got := cdcRunnerHeapMB(func(string) string { return "5" }, conf); got != 768 {
		t.Errorf("an environment value out of range is ignored: %d", got)
	}
}

func TestFreeMemoryClosureOfTheWiring(t *testing.T) {
	free := int64(300 << 20)
	f := newCdcFreeMemory(func(context.Context) api.CdcServer { return api.CdcServer{FreeMemoryBytes: &free} }, func() int64 { return 512 })
	got, need, ok := f(context.Background())
	if !ok || got != free || need != 1024<<20 {
		t.Fatalf("%d %d %v", got, need, ok)
	}
	if _, _, ok := newCdcFreeMemory(func(context.Context) api.CdcServer { return api.CdcServer{} }, func() int64 { return 512 })(context.Background()); ok {
		t.Fatal("no report: unknown")
	}
}

// Sidecar mode: the supervisor asks the capacity while it holds its lock, and the server's own report lists the supervisor's runners (which takes the same lock). The capacity is read
// from the report file only, so Reconcile ends (trial K-T3: it waited for ever, no runner started and nothing was logged). Run with -race.
func TestReconcileInSidecarModeDoesNotDeadlock(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "runner.sock")
	report := filepath.Join(dir, "report.json")
	at := time.Now().UTC().Format(time.RFC3339)
	if err := os.WriteFile(report, []byte(`{"schema":1,"version":"0.6.0","protocol":1,"maxRunners":1,"at":"`+at+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KINGRES_CDC_SOCKET", sock)
	t.Setenv("KINGRES_CDC_REPORT", report)
	asked := make(chan int64, 4)
	var sup *cdcrun.Supervisor
	sup = &cdcrun.Supervisor{
		Records:    fixedMirrors{{ID: 1, State: "streaming"}, {ID: 2, State: "streaming"}},
		Log:        slog.Default(),
		Runner:     func(_ context.Context, m cdcstore.Mirror) (*cdcrun.Runner, error) { asked <- m.ID; return nil, nil },
		UsesRunner: func(context.Context, cdcstore.Mirror) bool { return true },
		MaxRunners: newSidecarMaxRunners(hostfacts.Reader{}),
	}
	// what the server's report does with the supervisor, as in cdc_wiring.go
	local := func() api.CdcServer {
		st := hostfacts.Reader{}.CdcSidecarHost(nil)
		st.Runners = sup.Running()
		return st
	}
	done := make(chan error, 1)
	go func() { done <- sup.Reconcile(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Reconcile did not return: the capacity closure waits for the lock of the supervisor")
	}
	if st := local(); st.MaxRunners == nil || *st.MaxRunners != 1 {
		t.Fatalf("the report: %+v", st)
	}
	if len(asked) == 0 {
		t.Fatal("no runner was asked for")
	}
}
