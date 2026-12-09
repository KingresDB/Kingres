// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/avharness"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/bench"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
)

// fakeFault records the calls of a harness fault.
type fakeFault struct {
	log      *[]string
	name     string
	failOn   bool
	startErr error
	mu       *sync.Mutex
	active   bool
}

func (f *fakeFault) Name() string { return f.name }
func (f *fakeFault) Start(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	*f.log = append(*f.log, "start "+f.name)
	f.active = true
	return f.startErr
}
func (f *fakeFault) Stop(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	*f.log = append(*f.log, "stop "+f.name)
	f.active = false
	return nil
}

type fakeSrc struct {
	log     []string
	mu      sync.Mutex
	startEr error
}

func (s *fakeSrc) mk(format string, a ...any) avharness.Nemesis {
	return &fakeFault{log: &s.log, name: fmt.Sprintf(format, a...), mu: &s.mu, startErr: s.startEr}
}
func (s *fakeSrc) KillInstance(i int) avharness.Nemesis  { return s.mk("kill-instance-%d", i) }
func (s *fakeSrc) KillKingresd(i int) avharness.Nemesis  { return s.mk("kill-kingresd-%d", i) }
func (s *fakeSrc) PauseInstance(i int) avharness.Nemesis { return s.mk("pause-instance-%d", i) }
func (s *fakeSrc) PauseKingresd(i int) avharness.Nemesis { return s.mk("pause-kingresd-%d", i) }
func (s *fakeSrc) ControlPartition(side ...int) avharness.Nemesis {
	return s.mk("control-partition-%v", side)
}

func node(i int) chaos.Target { return chaos.Target{Name: TargetName(i)} }

func TestMapping(t *testing.T) {
	src := &fakeSrc{}
	nems := Nemeses(src, Config{Nodes: 3})
	ctx := context.Background()
	for _, c := range []struct {
		id   chaos.NemesisID
		args map[string]string
		want string
	}{
		{chaos.N1, nil, "kill-instance-1"},
		{chaos.N2, nil, "kill-kingresd-1"},
		{chaos.N9, nil, "pause-kingresd-1"},
		{chaos.N9, map[string]string{"what": "instance"}, "pause-instance-1"},
		{chaos.N4, nil, "control-partition-[1]"},
	} {
		src.log = nil
		if err := nems[c.id].Apply(ctx, node(1), c.args); err != nil {
			t.Fatalf("%s: %v", c.id, err)
		}
		if err := nems[c.id].Heal(ctx, node(1)); err != nil {
			t.Fatalf("%s heal: %v", c.id, err)
		}
		if got := strings.Join(src.log, ","); got != "start "+c.want+",stop "+c.want {
			t.Errorf("%s: calls %q, want start and stop of %s", c.id, got, c.want)
		}
	}
	if err := nems[chaos.N9].Apply(ctx, node(0), map[string]string{"what": "x"}); err == nil {
		t.Error("an unknown N9 form is refused")
	}
}

func TestNeverClockStepForN8(t *testing.T) {
	src := &fakeSrc{}
	var offsets []string
	nems := Nemeses(src, Config{Nodes: 3, SetClockOffset: func(i int, ms int64) { offsets = append(offsets, fmt.Sprintf("%d:%d", i, ms)) }})
	ctx := context.Background()
	if err := nems[chaos.N8].Apply(ctx, node(2), map[string]string{"offset_ms": "3000"}); err != nil {
		t.Fatal(err)
	}
	if err := nems[chaos.N8].Heal(ctx, node(2)); err != nil {
		t.Fatal(err)
	}
	if strings.Join(offsets, ",") != "2:3000,2:0" || len(src.log) != 0 {
		t.Fatalf("offsets %v, harness calls %v: N8 uses the hook only", offsets, src.log)
	}
	if err := nems[chaos.N8].Apply(ctx, node(0), map[string]string{"offset_ms": "x"}); err == nil {
		t.Error("a bad offset is refused")
	}
	if err := Nemeses(src, Config{Nodes: 3})[chaos.N8].Apply(ctx, node(0), nil); !errors.Is(err, ErrNotAvailable) {
		t.Errorf("without the hook N8 is not available: %v", err)
	}
}

func TestHealContract(t *testing.T) {
	src := &fakeSrc{}
	n := Nemeses(src, Config{Nodes: 3})[chaos.N2]
	ctx := context.Background()
	if err := n.Heal(ctx, node(1)); err != nil || len(src.log) != 0 {
		t.Fatalf("heal of nothing is a no-op: %v %v", err, src.log)
	}
	src.startEr = errors.New("boom")
	if err := n.Apply(ctx, node(1), nil); err == nil {
		t.Fatal("a failed start is reported")
	}
	if err := n.Heal(ctx, node(1)); err != nil { // heal after a failed apply
		t.Fatal(err)
	}
	if err := n.Heal(ctx, node(1)); err != nil { // heal twice
		t.Fatal(err)
	}
	if got := strings.Join(src.log, ","); got != "start kill-kingresd-1,stop kill-kingresd-1" {
		t.Fatalf("calls %q: one stop only", got)
	}
	src.startEr = nil
	if err := n.Apply(ctx, node(1), nil); err != nil {
		t.Fatal(err)
	}
	if err := n.Apply(ctx, node(1), nil); err == nil {
		t.Fatal("a second apply to the same target is refused")
	}
}

func TestTargetOutOfRange(t *testing.T) {
	n := Nemeses(&fakeSrc{}, Config{Nodes: 3})[chaos.N1]
	for _, name := range []string{"node-3", "node--1", "node-x", "server-1", ""} {
		if err := n.Apply(context.Background(), chaos.Target{Name: name}, nil); err == nil {
			t.Errorf("target %q is refused", name)
		}
	}
}

func TestPartitionAndClockShareTheFaultFile(t *testing.T) {
	src := &fakeSrc{}
	nems := Nemeses(src, Config{Nodes: 3, SetClockOffset: func(int, int64) {}})
	ctx := context.Background()
	if err := nems[chaos.N4].Apply(ctx, node(0), nil); err != nil {
		t.Fatal(err)
	}
	if err := nems[chaos.N4].Apply(ctx, node(1), nil); err == nil {
		t.Error("a second partition is refused: its heal is HealAll")
	}
	_ = nems[chaos.N4].Heal(ctx, node(1)) // the runner heals after a refused apply
	if err := nems[chaos.N8].Apply(ctx, node(2), nil); err == nil {
		t.Error("a clock offset beside a partition is refused: they replace each other's fault file")
	}
	_ = nems[chaos.N8].Heal(ctx, node(2))
	if err := nems[chaos.N4].Heal(ctx, node(0)); err != nil {
		t.Fatal(err)
	}
	if err := nems[chaos.N8].Apply(ctx, node(2), nil); err != nil {
		t.Fatalf("after the heal the clock offset runs: %v", err)
	}
	if err := nems[chaos.N4].Apply(ctx, node(1), nil); err == nil {
		t.Error("a partition beside a clock offset is refused")
	}
	_ = nems[chaos.N4].Heal(ctx, node(1))
	if err := nems[chaos.N8].Heal(ctx, node(2)); err != nil {
		t.Fatal(err)
	}
}

func TestStandbyKill(t *testing.T) {
	dir := t.TempDir()
	pgdata := filepath.Join(dir, "instances", "102", "pgdata")
	if err := os.MkdirAll(pgdata, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pgdata, "postmaster.pid"), []byte("4242\n/data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var killed []int
	src := &fakeSrc{}
	nems := Nemeses(src, Config{Nodes: 3, DataDir: func(int) string { return dir }, KillPID: func(p int) error { killed = append(killed, p); return nil },
		VerifyPID: func(int, string) error { return nil }})
	tg := chaos.Target{Name: TargetName(1), Info: TargetInfo(102)}
	if err := nems[chaos.N1].Apply(context.Background(), tg, nil); err != nil {
		t.Fatal(err)
	}
	if len(killed) != 1 || killed[0] != 4242 || len(src.log) != 0 {
		t.Fatalf("killed %v, harness calls %v: a standby is killed by its pid file", killed, src.log)
	}
	if err := nems[chaos.N1].Heal(context.Background(), tg); err != nil {
		t.Fatal(err)
	}
	// instance 1 goes through the harness
	if err := nems[chaos.N1].Apply(context.Background(), chaos.Target{Name: TargetName(0), Info: TargetInfo(1)}, nil); err != nil || len(src.log) != 1 {
		t.Fatalf("instance 1 uses KillInstance: %v %v", err, src.log)
	}
	// a missing pid file is an error, not a kill
	if err := nems[chaos.N1].Apply(context.Background(), chaos.Target{Name: TargetName(2), Info: TargetInfo(103)}, nil); err == nil {
		t.Fatal("a missing pid file is reported")
	}
	if len(killed) != 1 {
		t.Fatal("nothing was killed")
	}
}

func TestBallast(t *testing.T) {
	ctx := context.Background()
	if err := Nemeses(&fakeSrc{}, Config{Nodes: 3})[chaos.N7].Apply(ctx, node(0), nil); !errors.Is(err, ErrNotAvailable) {
		t.Fatalf("without a tiny file system N7 is not available: %v", err)
	}
	dir := t.TempDir()
	nems := Nemeses(&fakeSrc{}, Config{Nodes: 3, TinyDir: dir, FreeBytes: func(string) (int64, error) { return 1 << 20, nil }})
	if err := nems[chaos.N7].Apply(ctx, node(0), nil); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, "chaos-ballast-kingres-chaos"))
	if err != nil || fi.Size() != 1<<20 {
		t.Fatalf("ballast %v %v", fi, err)
	}
	if err := nems[chaos.N7].Heal(ctx, node(0)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "chaos-ballast-kingres-chaos")); !os.IsNotExist(err) {
		t.Fatal("heal removes the ballast")
	}
	big := Nemeses(&fakeSrc{}, Config{Nodes: 3, TinyDir: dir, FreeBytes: func(string) (int64, error) { return 3 << 30, nil }})
	if err := big[chaos.N7].Apply(ctx, node(0), nil); err == nil {
		t.Fatal("a file system larger than the tiny budget is refused: the budget file system is never filled")
	}
}

// Every fault the catalogue allows on Tier 0 has a nemesis, so chaos.Run never meets an event without one.
func TestEveryTier0FaultHasANemesis(t *testing.T) {
	nems := Nemeses(&fakeSrc{}, Config{Nodes: 3})
	for _, sp := range chaos.ForTier(bench.Tier0Rig) {
		if nems[sp.ID] == nil {
			t.Errorf("no nemesis for %s", sp.ID)
		}
	}
}

func TestVerifyPostmaster(t *testing.T) {
	bin, pgdata := "/run/pg/bin", "/run/root/n0/instances/102/pgdata"
	cmd := []byte("/run/pg/bin/postgres\x00-D\x00" + pgdata + "\x00")
	if err := verifyPostmaster("/run/pg/bin/postgres", cmd, "", pgdata, bin); err != nil {
		t.Errorf("the right postmaster: %v", err)
	}
	if err := verifyPostmaster("/run/pg/bin/postgres", []byte("postgres\x00"), pgdata, pgdata, bin); err != nil {
		t.Errorf("the working directory proves the data directory: %v", err)
	}
	for name, c := range map[string]struct {
		exe, cwd, bin string
		cmd           []byte
	}{
		"not a postgres":       {"/run/pg/bin/sleep", "", bin, cmd},
		"another install":      {"/usr/lib/postgresql/18/bin/postgres", "", bin, cmd},
		"sibling prefix":       {"/run/pg/bin2/postgres", "", bin, cmd},
		"another data dir":     {"/run/pg/bin/postgres", "/home/x", bin, []byte("postgres\x00-D\x00/other\x00")},
		"unknown install":      {"/run/pg/bin/postgres", "", "", cmd},
		"no data dir evidence": {"/run/pg/bin/postgres", "", bin, []byte("postgres\x00")},
	} {
		if err := verifyPostmaster(c.exe, c.cmd, c.cwd, pgdata, c.bin); err == nil {
			t.Errorf("%s: the kill was not refused", name)
		}
	}
}

func TestStandbyKillRefusedWhenNotThePostmaster(t *testing.T) {
	dir := t.TempDir()
	pgdata := filepath.Join(dir, "instances", "102", "pgdata")
	if err := os.MkdirAll(pgdata, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pgdata, "postmaster.pid"), []byte("4242\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var killed []int
	nems := Nemeses(&fakeSrc{}, Config{Nodes: 3, DataDir: func(int) string { return dir }, KillPID: func(p int) error { killed = append(killed, p); return nil },
		VerifyPID: func(int, string) error { return errors.New("not ours") }})
	err := nems[chaos.N1].Apply(context.Background(), chaos.Target{Name: TargetName(1), Info: TargetInfo(102)}, nil)
	if err == nil || len(killed) != 0 || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("err %v killed %v", err, killed)
	}
}

func TestVerifyPostmasterFollowsSymlinks(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("no symbolic links here")
	}
	bin := "/run/pg/bin"
	cmd := []byte("postgres\x00-D\x00" + link + "\x00")
	if err := verifyPostmaster("/run/pg/bin/postgres", cmd, "", real, bin); err != nil {
		t.Errorf("the -D path is a link to the expected directory: %v", err)
	}
	if err := verifyPostmaster("/run/pg/bin/postgres", []byte("postgres\x00"), real, link, bin); err != nil {
		t.Errorf("the expected path is a link to the cwd: %v", err)
	}
}
