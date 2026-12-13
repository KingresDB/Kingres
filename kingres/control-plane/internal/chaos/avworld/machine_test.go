// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/bench"
)

type fixedSampler struct{ s bench.Sample }

func (f fixedSampler) Sample() (bench.Sample, error)        { return f.s, nil }
func (f fixedSampler) Processes() ([]bench.ProcInfo, error) { return nil, nil }

func machine(t *testing.T) (*Machine, *[]string, string) {
	t.Helper()
	root := t.TempDir()
	proc := t.TempDir()
	var calls []string
	m := NewMachine(MachineConfig{Root: root, File: filepath.Join(t.TempDir(), "budget.img"), BenchDir: "/bench", Elevate: []string{"sudo", "-n"}, ProcRoot: proc, CheckBench: func(string) error { return nil },
		Run: func(_ context.Context, name string, args ...string) (string, int, error) {
			calls = append(calls, name+" "+strings.Join(args, " "))
			return "", 0, nil
		},
		Sampler: func(string) bench.Sampler {
			return fixedSampler{bench.Sample{BudgetTotal: 4 * bench.GiB, BudgetUsed: bench.GiB, RootFree: 100 * bench.GiB, CFree: 100 * bench.GiB, TmpFree: bench.GiB, MemAvailable: 8 * bench.GiB}}
		}})
	return m, &calls, proc
}

func TestMountCreatesOnceAndElevatesOnlyTheMount(t *testing.T) {
	m, calls, _ := machine(t)
	if _, _, err := m.MountBudget(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 || !strings.HasPrefix((*calls)[0], "bash /bench/rig/budget-fs.sh create") || !strings.HasPrefix((*calls)[1], "sudo -n bash /bench/rig/budget-fs.sh mount") {
		t.Fatalf("calls %v: the create needs no root, the mount does", *calls)
	}
	// the budget file system is not really mounted in this test, so what the first call made in the root is removed again
	for _, d := range launcherDirs {
		if _, err := os.Stat(filepath.Join(m.cfg.Root, d)); err != nil {
			t.Fatalf("%s was not made after the mount: %v", d, err)
		}
		_ = os.Remove(filepath.Join(m.cfg.Root, d))
	}
	// the file now exists: a second call does not create again
	if err := os.WriteFile(m.cfg.File, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	*calls = nil
	_, _, _ = m.MountBudget(context.Background())
	if len(*calls) != 1 || !strings.Contains((*calls)[0], "mount") {
		t.Fatalf("calls %v", *calls)
	}
}

func TestMountedIsNotMountedAgainAndUnmountAsksRoot(t *testing.T) {
	m, calls, proc := machine(t)
	_ = os.WriteFile(m.cfg.File, nil, 0o600)
	line := "/dev/loop3 " + filepath.Clean(m.cfg.Root) + " ext4 rw 0 0\n"
	if err := os.WriteFile(filepath.Join(proc, "mounts"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.MountBudget(context.Background()); err != nil || len(*calls) != 0 {
		t.Fatalf("already mounted: %v %v", err, *calls)
	}
	if err := m.Unmount(context.Background()); err != nil || len(*calls) != 1 || !strings.HasPrefix((*calls)[0], "sudo -n bash /bench/rig/budget-fs.sh umount") {
		t.Fatalf("%v %v", err, *calls)
	}
}

func TestMountFailureNamesTheRootCommand(t *testing.T) {
	m, _, _ := machine(t)
	_ = os.WriteFile(m.cfg.File, nil, 0o600)
	m.cfg.Run = func(context.Context, string, ...string) (string, int, error) {
		return "sudo: a password is required", 1, nil
	}
	_, _, err := m.MountBudget(context.Background())
	if err == nil || !strings.Contains(err.Error(), "wsl.exe -u root") || !strings.Contains(err.Error(), "password is required") {
		t.Fatalf("%v", err)
	}
}

func TestCorePatternAndBaseline(t *testing.T) {
	m, _, proc := machine(t)
	_ = os.MkdirAll(filepath.Join(proc, "sys/kernel"), 0o755)
	_ = os.WriteFile(filepath.Join(proc, "sys/kernel/core_pattern"), []byte("|/wsl-capture-crash %t %E\n"), 0o600)
	p, err := m.CorePattern()
	if err != nil || p != "|/wsl-capture-crash %t %E" {
		t.Fatalf("%q %v", p, err)
	}
	s, err := m.Baseline()
	if err != nil || s.BudgetTotal != 0 || s.BudgetUsed != 0 || s.CFree == 0 {
		t.Fatalf("before the mount the budget fields are zero: %+v %v", s, err)
	}
}

func TestBallastFillsToThePercentAndIsRemoved(t *testing.T) {
	m, _, _ := machine(t)
	var got int64
	m.cfg.Fallocate = func(f *os.File, n int64) error { got = n; return nil }
	remove, err := m.Ballast(context.Background(), 85)
	if err != nil {
		t.Fatal(err)
	}
	want := 4*bench.GiB*85/100 - bench.GiB
	if got != want {
		t.Fatalf("ballast %d, want %d: the fill is to the percent of the whole, less what is used", got, want)
	}
	if _, err := os.Stat(m.ballastPath()); err != nil {
		t.Fatal(err)
	}
	if err := remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.ballastPath()); !os.IsNotExist(err) {
		t.Fatal("removed")
	}
	if err := remove(); err != nil {
		t.Fatal("removing twice is fine")
	}
	if _, err := m.Ballast(context.Background(), 0); err == nil {
		t.Fatal("0 percent")
	}
}

func TestBallastFailureLeavesNothing(t *testing.T) {
	m, _, _ := machine(t)
	m.cfg.Fallocate = func(*os.File, int64) error { return os.ErrPermission }
	if _, err := m.Ballast(context.Background(), 85); err == nil {
		t.Fatal("fallocate failed")
	}
	if _, err := os.Stat(m.ballastPath()); !os.IsNotExist(err) {
		t.Fatal("a failed ballast leaves no file")
	}
}

func TestShortRunWritesUntilStoppedAndCleansUp(t *testing.T) {
	m, _, _ := machine(t)
	r, err := m.StartShortRun(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	fi, err := os.Stat(filepath.Join(m.cfg.Root, "trial-spill"))
	if err != nil || fi.Size() == 0 {
		t.Fatalf("the short run writes: %v %v", fi, err)
	}
	if err := r.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := r.Stop(context.Background()); err != nil {
		t.Fatal("stop twice")
	}
	if _, err := os.Stat(filepath.Join(m.cfg.Root, "trial-spill")); !os.IsNotExist(err) {
		t.Fatal("the spill file is removed at stop")
	}
}

func TestCoreFiles(t *testing.T) {
	m, _, _ := machine(t)
	if c, _ := m.CoreFiles(); len(c) != 0 {
		t.Fatalf("%v", c)
	}
	// a source file, a script, an empty file and an executable with the name of a core are not core dumps; a dump that has the pid of the process in its name is
	_ = os.WriteFile(filepath.Join(m.cfg.Root, "core.go"), []byte("package core\n"), 0o600)
	_ = os.WriteFile(filepath.Join(m.cfg.Root, "core.js"), []byte("export {}\n"), 0o600)
	_ = os.WriteFile(filepath.Join(m.cfg.Root, "core.exe"), elf(2), 0o600)
	_ = os.WriteFile(filepath.Join(m.cfg.Root, "core.txt"), nil, 0o600)
	_ = os.WriteFile(filepath.Join(m.cfg.Root, "core.12x"), []byte("x"), 0o600)
	if c, _ := m.CoreFiles(); len(c) != 0 {
		t.Fatalf("files that are not core dumps were listed: %v", c)
	}
	_ = os.WriteFile(filepath.Join(m.cfg.Root, "core.123"), elf(4), 0o600)
	if c, _ := m.CoreFiles(); len(c) != 1 || filepath.Base(c[0]) != "core.123" {
		t.Fatalf("%v", c)
	}
	// A zero-length or truncated dump (no header to read) is a dump by its name: core, or core and digits.
	_ = os.Remove(filepath.Join(m.cfg.Root, "core.123"))
	_ = os.WriteFile(filepath.Join(m.cfg.Root, "core"), nil, 0o600)
	_ = os.WriteFile(filepath.Join(m.cfg.Root, "core.456"), elf(4)[:10], 0o600)
	c, _ := m.CoreFiles()
	got := map[string]bool{}
	for _, p := range c {
		got[filepath.Base(p)] = true
	}
	if len(c) != 2 || !got["core"] || !got["core.456"] {
		t.Fatalf("an empty or truncated dump was missed: %v", c)
	}
}

// elf is the start of a little endian ELF file of the given type (4 is a core dump, 2 an executable).
func elf(typ byte) []byte {
	h := make([]byte, 64)
	copy(h, []byte{0x7f, 'E', 'L', 'F', 2, 1, 1})
	h[16] = typ
	return h
}

// The refusals run real scripts; they exist only on the Linux rig, where the whole of them is run by campaign.sh offline and trial.
func TestRefusalsAgainstTheRealScripts(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the scripts run on the Linux rig")
	}
	m, _, _ := machine(t)
	m.cfg.Run = ExecRunner
	m.cfg.BenchDir = filepath.Join("..", "..", "..", "..", "bench")
	if _, err := os.Stat(filepath.Join(m.cfg.BenchDir, "rig/launch.sh")); err != nil {
		t.Skip("the bench scripts are not at ", m.cfg.BenchDir)
	}
	not, err := m.Refusals(context.Background())
	if err != nil || len(not) != 0 {
		t.Fatalf("not refused: %v (%v)", not, err)
	}
}

func TestMountRefusesANonEmptyRoot(t *testing.T) {
	m, calls, _ := machine(t)
	if err := os.WriteFile(filepath.Join(m.cfg.Root, "precious.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := m.MountBudget(context.Background())
	if err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("a root with files was not refused: %v", err)
	}
	for _, c := range *calls {
		if strings.Contains(c, " mount ") {
			t.Fatalf("mount was called: %v", *calls)
		}
	}
	// the marker alone, and an empty directory, are allowed
	if err := os.Remove(filepath.Join(m.cfg.Root, "precious.txt")); err != nil {
		t.Fatal(err)
	}
	if err := checkMountRoot(m.cfg.Root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.cfg.Root, ".kingres-bench-root"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkMountRoot(m.cfg.Root); err != nil {
		t.Fatalf("the marker alone is allowed: %v", err)
	}
	if err := checkMountRoot(filepath.Join(m.cfg.Root, "new")); err != nil {
		t.Fatalf("a missing directory is allowed: %v", err)
	}
}

func TestMountRefusesABenchDirThatFailsTheOwnerCheck(t *testing.T) {
	m, calls, _ := machine(t)
	m.cfg.CheckBench = func(string) error { return errors.New("owned by root") }
	_ = os.WriteFile(m.cfg.File, nil, 0o600)
	_, _, err := m.MountBudget(context.Background())
	if err == nil || !strings.Contains(err.Error(), "owned by root") || len(*calls) != 0 {
		t.Fatalf("%v %v", err, *calls)
	}
}

func TestQuietAgainstControl(t *testing.T) {
	const kb = int64(1 << 10)
	if !quietAgainstControl(0, 0, 100*kb, 100*kb) {
		t.Error("a small fall is quiet")
	}
	if quietAgainstControl(0, 0, 300*kb, 0) {
		t.Error("a fall of 300 KB with a quiet control is noisy")
	}
	if !quietAgainstControl(5000*kb, 0, 5200*kb, 0) {
		t.Error("a busy machine: the control fell as much")
	}
	if quietAgainstControl(0, 100*kb, 0, 5000*kb) {
		t.Error("C: fell far more than its control")
	}
	if !quietAgainstControl(-5*kb, 0, 100*kb, 0) {
		t.Error("a control that rose counts as zero")
	}
}

func TestRefusalsNeverRunDryAndNeverAsRoot(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the reference environment of the refusals is a Linux one")
	}
	m, _, _ := machine(t)
	var argv []string
	m.cfg.Run = func(_ context.Context, name string, args ...string) (string, int, error) {
		argv = append(argv, name+" "+strings.Join(args, " "))
		return "error: refused", 2, nil
	}
	m.cfg.Euid = func() int { return 1000 }
	if _, err := m.Refusals(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, a := range argv {
		if strings.Contains(a, "--dry-run") {
			t.Errorf("a dry run skips the guard and refuses nothing: %s", a)
		}
	}
	m.cfg.Euid = func() int { return 0 }
	argv = nil
	if _, err := m.Refusals(context.Background()); err == nil || len(argv) != 0 {
		t.Fatalf("as root: %v, %d calls", err, len(argv))
	}
}

// A budget size that is asked for when the file exists already cannot be given (the file system is never re-created or grown): the mount says so instead of running on the old size.
func TestMountRefusesABudgetSizeThatDiffersFromTheFile(t *testing.T) {
	m, calls, _ := machine(t)
	if err := os.WriteFile(m.cfg.File, make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	m.cfg.BudgetBytes = 1 << 30
	_, _, err := m.MountBudget(context.Background())
	if err == nil || !strings.Contains(err.Error(), "KINGRES_BENCH_BUDGET_BYTES") {
		t.Fatalf("a size that differs from the file was accepted: %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("something ran before the refusal: %v", *calls)
	}
	// The same size, or none asked for, is accepted.
	m.cfg.BudgetBytes = 4096
	if _, _, err := m.MountBudget(context.Background()); err != nil {
		t.Fatalf("the size of the file was refused: %v", err)
	}
	for _, d := range launcherDirs {
		_ = os.Remove(filepath.Join(m.cfg.Root, d))
	}
	m.cfg.BudgetBytes = 0
	if _, _, err := m.MountBudget(context.Background()); err != nil {
		t.Fatalf("no size asked for was refused: %v", err)
	}
}
