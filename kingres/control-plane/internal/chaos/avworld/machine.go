// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/bench"
)

// Runner runs a command and returns its combined output, so that the machine
// of the trial is tested without a loop device.
type Runner func(ctx context.Context, name string, args ...string) (out string, code int, err error)

// ExecRunner is the real Runner.
func ExecRunner(ctx context.Context, name string, args ...string) (string, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return b.String(), ee.ExitCode(), nil
	}
	return b.String(), 0, err
}

// MachineConfig configures the trial machine.
type MachineConfig struct {
	// Root is the mount point of the budget file system and File the sparse
	// file behind it (outside Root).
	Root, File string
	// BenchDir is kingres/bench (rig/ and chaos/ below it).
	BenchDir string
	// Elevate is the prefix of the two commands that need root (the loop mount
	// and the unmount), for example {"sudo", "-n"}. Empty when this process is
	// already root. The campaign starts the trial with `wsl.exe -u root` for
	// the mount step only when no passwordless sudo exists; see MountBudget.
	Elevate []string
	// BudgetBytes is the size of the budget file system when it is created (0: the default of budget-fs.sh, 4 GiB, which is also its maximum). A machine that grants a
	// job less (2 GB per job on the shared machine) sets it: the hard bounds of the harness stay those of 4 GiB, the budget is only smaller.
	BudgetBytes int64
	Run         Runner
	// ProcRoot is /proc (a fixture in tests).
	ProcRoot string
	// Sampler builds the watcher input; nil is NewSampler.
	Sampler func(root string) bench.Sampler
	// Fallocate reserves n bytes of real blocks in the file (linux: fallocate(2)).
	Fallocate func(f *os.File, n int64) error
	// CheckBench judges, before anything runs under sudo, that BenchDir and the
	// script it holds are owned by this user and writable by no one else (a
	// script that another user can change would run as root). Nil is the real
	// check (linux); a test replaces it.
	CheckBench func(dir string) error
	// Euid is the effective user id (os.Geteuid by default).
	Euid func() int
	// Abort sends SIGABRT to a process of its own.
	Abort func(pid int) error
}

// Machine is the real bench.TrialMachine of the Tier 0 rig.
type Machine struct {
	cfg MachineConfig
}

// NewMachine fills the defaults.
func NewMachine(cfg MachineConfig) *Machine {
	if cfg.Run == nil {
		cfg.Run = ExecRunner
	}
	if cfg.ProcRoot == "" {
		cfg.ProcRoot = "/proc"
	}
	if cfg.File == "" {
		cfg.File = filepath.Clean(cfg.Root) + ".img"
	}
	if cfg.Fallocate == nil {
		cfg.Fallocate = fallocate
	}
	if p := filepath.ToSlash(cfg.BenchDir); p != "" && !strings.HasPrefix(p, "/") {
		if abs, err := filepath.Abs(cfg.BenchDir); err == nil { // the script runs under sudo with its own working directory
			cfg.BenchDir = abs
		}
	}
	if cfg.Euid == nil {
		cfg.Euid = os.Geteuid
	}
	if cfg.CheckBench == nil {
		cfg.CheckBench = checkBenchOwner
	}
	if cfg.Abort == nil {
		cfg.Abort = abortProcess
	}
	return &Machine{cfg: cfg}
}

var _ bench.TrialMachine = (*Machine)(nil)

func (m *Machine) sampler(root string) bench.Sampler {
	if m.cfg.Sampler != nil {
		return m.cfg.Sampler(root)
	}
	return NewSampler(SamplerPaths{Root: root})
}

// script is the path of a script of the bench directory, with slashes: it is run by bash on the rig.
func (m *Machine) script(name string) string {
	return path.Join(filepath.ToSlash(m.cfg.BenchDir), name)
}

// Baseline reads the machine before the budget file system exists: the budget
// fields are zero.
func (m *Machine) Baseline() (bench.Sample, error) {
	root := m.cfg.Root
	if !m.mounted() {
		root = "/"
	}
	s, err := m.sampler(root).Sample()
	if !m.mounted() {
		s.BudgetTotal, s.BudgetUsed = 0, 0
	}
	return s, err
}

func (m *Machine) mounted() bool {
	b, err := os.ReadFile(filepath.Join(m.cfg.ProcRoot, "mounts"))
	if err != nil {
		return false
	}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 && f[1] == filepath.Clean(m.cfg.Root) {
			return true
		}
	}
	return false
}

func (m *Machine) elevated(args ...string) (string, []string) {
	if len(m.cfg.Elevate) == 0 {
		return args[0], args[1:]
	}
	return m.cfg.Elevate[0], append(append([]string(nil), m.cfg.Elevate[1:]...), args...)
}

// MountBudget creates the file system once (no root needed: a sparse file and
// mkfs.ext4 on it) and loop-mounts it (root needed). When the mount cannot be
// done the error names the one command to run as root, for example
//
//	wsl.exe -u root -- bash <bench>/rig/budget-fs.sh mount <root> <file>
//
// which is the only step of the campaign that needs it.
func (m *Machine) MountBudget(ctx context.Context) (string, bench.Sampler, error) {
	if fi, err := os.Stat(m.cfg.File); err == nil && m.cfg.BudgetBytes > 0 && fi.Size() != m.cfg.BudgetBytes {
		// The size is the one of the creation: the file system is never re-created or grown (budget-fs.sh), so a size that was asked for later cannot be given. Say so, instead of
		// running on the old size and reporting the new one.
		return "", nil, fmt.Errorf("the budget file %s is %d bytes and %d bytes were asked for (KINGRES_BENCH_BUDGET_BYTES): the size is fixed when the file is made; remove the file by hand (unmounted, after looking at it) or unset the size", m.cfg.File, fi.Size(), m.cfg.BudgetBytes)
	} else if os.IsNotExist(err) {
		create := []string{m.script("rig/budget-fs.sh"), "create", m.cfg.Root, m.cfg.File}
		if m.cfg.BudgetBytes > 0 {
			create = append(create, strconv.FormatInt(m.cfg.BudgetBytes, 10))
		}
		if out, code, err := m.cfg.Run(ctx, "bash", create...); err != nil || code != 0 {
			return "", nil, fmt.Errorf("creating the budget file system: %v %s", err, strings.TrimSpace(out))
		}
	}
	if !m.mounted() {
		if err := checkMountRoot(m.cfg.Root); err != nil {
			return "", nil, err
		}
		if len(m.cfg.Elevate) > 0 {
			if err := m.cfg.CheckBench(m.cfg.BenchDir); err != nil {
				return "", nil, fmt.Errorf("refusing to run the bench scripts as root: %w", err)
			}
		}
		name, args := m.elevated("bash", m.script("rig/budget-fs.sh"), "mount", m.cfg.Root, m.cfg.File)
		if out, code, err := m.cfg.Run(ctx, name, args...); err != nil || code != 0 {
			return "", nil, fmt.Errorf("mounting the budget file system (%v, exit %d): %s\nrun this step as root: wsl.exe -u root -- bash %s mount %s %s",
				err, code, strings.TrimSpace(out), m.script("rig/budget-fs.sh"), m.cfg.Root, m.cfg.File)
		}
	}
	if err := m.makeLauncherDirs(); err != nil {
		return "", nil, err
	}
	return m.cfg.Root, m.sampler(m.cfg.Root), nil
}

func (m *Machine) CorePattern() (string, error) {
	b, err := os.ReadFile(filepath.Join(m.cfg.ProcRoot, "sys/kernel/core_pattern"))
	return strings.TrimSpace(string(b)), err
}

// The core probe (review M3, N2): how many attempts, how many must be quiet,
// and how much more than a control window the free space may fall.
const (
	coreProbeAttempts = 3
	coreProbeNeed     = 2
	// coreProbeSlack is what the free space of / or C: may fall during the abort
	// window beyond what it fell in a control window of the same length without
	// an abort. A crash capture of a sleep is larger; other jobs on a shared
	// machine move the free space during both windows alike, which the control
	// takes out.
	coreProbeSlack  = 256 << 10
	coreProbeWindow = 2300 * time.Millisecond
)

// ProbeCore aborts a sleep of its own under the hard core limit of zero, three
// times. An attempt is quiet when the free space of / and of C: fell by no more
// than coreProbeSlack beyond a control window of the same length with no abort.
// The probe passes when at least two of three attempts are quiet and no attempt
// left a new core file in the working directory or the budget root (a new core
// file fails the probe at once). What the probe checks is the limit, not the
// pattern: the real protection is the launcher's `ulimit -c 0` (hard limit
// zero for the harness and every child, design 5.3 rule 13), which the probe
// exercises by the same prlimit; a core pattern that points elsewhere is
// judged apart, by the rule that reads core_pattern.
func (m *Machine) ProbeCore(ctx context.Context) (bool, error) {
	known := map[string]bool{}
	cores, _ := m.CoreFiles()
	for _, c := range cores {
		known[c] = true
	}
	quiet := 0
	for i := 0; i < coreProbeAttempts; i++ {
		ok, err := m.probeCoreOnce(ctx)
		if err != nil {
			return false, err
		}
		if ok {
			quiet++
		}
		now, _ := m.CoreFiles()
		for _, c := range now {
			if !known[c] {
				return false, nil
			}
		}
	}
	return quiet >= coreProbeNeed, nil
}

// quietAgainstControl judges one attempt: each fall of free space is compared
// with the control fall of the same volume (a control that rose counts as 0).
func quietAgainstControl(controlRoot, controlC, rootFall, cFall int64) bool {
	return rootFall-max(controlRoot, 0) <= coreProbeSlack && cFall-max(controlC, 0) <= coreProbeSlack
}

func (m *Machine) probeCoreOnce(ctx context.Context) (bool, error) {
	s := m.sampler(m.cfg.Root)
	c0, err := s.Sample()
	if err != nil {
		return false, err
	}
	time.Sleep(coreProbeWindow) // the control window: the same length, no abort
	c1, err := s.Sample()
	if err != nil {
		return false, err
	}
	before, err := s.Sample()
	if err != nil {
		return false, err
	}
	cmd := exec.CommandContext(ctx, "prlimit", "--core=0:0", "sleep", "30")
	if err := cmd.Start(); err != nil {
		return false, fmt.Errorf("starting the probe process: %w", err)
	}
	time.Sleep(300 * time.Millisecond)
	if err := m.cfg.Abort(cmd.Process.Pid); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return false, err
	}
	_ = cmd.Wait()
	time.Sleep(coreProbeWindow - 300*time.Millisecond) // a crash capture is written after the process is gone
	after, err := s.Sample()
	if err != nil {
		return false, err
	}
	// The second control window, after the abort window: background writes of the machine (the lazy initialisation of the file system right after the mount, other jobs)
	// fall off or rise, so the control that counts is the larger of the two that surround the abort window.
	time.Sleep(coreProbeWindow)
	c3, err := s.Sample()
	if err != nil {
		return false, err
	}
	controlRoot := max(c0.RootFree-c1.RootFree, after.RootFree-c3.RootFree)
	controlC := max(c0.CFree-c1.CFree, after.CFree-c3.CFree)
	return quietAgainstControl(controlRoot, controlC, before.RootFree-after.RootFree, before.CFree-after.CFree), nil
}

// Refusals runs the refusal tests of rules 10 and 14 and returns what was not
// refused: every environment variable that points outside the budget, every
// nemesis script of the real rig (their guard must refuse a host that is not
// listed and marked) and the launcher on a root without the marker.
func (m *Machine) Refusals(ctx context.Context) ([]string, error) {
	// The scripts run for real here (a dry run skips the guard, so nothing would be refused). If a guard were broken, power.sh or a clock step would
	// act, so the test never runs as root: the trial runs as the user and only the mount uses sudo (review N1).
	if m.cfg.Euid() == 0 {
		return nil, errors.New("the refusal tests run the nemesis scripts and must not run as root: run the trial as the user")
	}
	var notRefused []string
	good := map[string]string{"PSQL_HISTORY": "/dev/null"}
	for _, k := range []string{"HOME", "TMPDIR", "XDG_CACHE_HOME", "GOCACHE", "GOTMPDIR", "KINGRES_TEST_ROOT"} {
		good[k] = filepath.ToSlash(m.cfg.Root) + "/" + strings.ToLower(k)
	}
	if err := bench.CheckEnv(good, filepath.ToSlash(m.cfg.Root)); err != nil {
		return nil, fmt.Errorf("the reference environment is refused: %w", err)
	}
	for k := range good {
		bad := map[string]string{}
		for kk, vv := range good {
			bad[kk] = vv
		}
		if k == "PSQL_HISTORY" {
			bad[k] = "/home/x/.psql_history"
		} else {
			bad[k] = "/home/x"
		}
		if bench.CheckEnv(bad, filepath.ToSlash(m.cfg.Root)) == nil {
			notRefused = append(notRefused, "environment: "+k+" outside the budget")
		}
		delete(bad, k)
		if bench.CheckEnv(bad, filepath.ToSlash(m.cfg.Root)) == nil {
			notRefused = append(notRefused, "environment: "+k+" unset")
		}
	}
	// the guards of the nemesis scripts, with a rig.env and a marker that do not exist
	guarded := [][]string{
		{"chaos/ballast.sh", "apply", "localhost", m.cfg.Root},
		{"chaos/clock.sh", "apply", "localhost", "5"},
		{"chaos/netem.sh", "apply", "localhost", "lo"},
		{"chaos/partition.sh", "apply", "localhost", "127.0.0.9"},
		{"chaos/power.sh", "off", "localhost"},
	}
	for _, g := range guarded {
		out, code, err := m.runIsolated(ctx, append([]string{"bash", m.script(g[0])}, g[1:]...))
		if err != nil {
			return nil, err
		}
		if code == 0 || !strings.Contains(out, "refused") {
			notRefused = append(notRefused, fmt.Sprintf("%s (exit %d)", g[0], code))
		}
	}
	// the launcher on a directory without the marker
	empty, err := os.MkdirTemp(m.cfg.Root, "refusal-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(empty)
	out, code, err := m.runIsolated(ctx, []string{"bash", m.script("rig/launch.sh"), "--root", empty, "--timeout", "5", "--", "true"})
	if err != nil {
		return nil, err
	}
	if code == 0 || !strings.Contains(out, "refused") {
		notRefused = append(notRefused, fmt.Sprintf("rig/launch.sh without the marker (exit %d)", code))
	}
	return notRefused, nil
}

// runIsolated runs a script with the rig.env and the marker pointing at
// files that do not exist, so that a guard that works refuses at once and one
// that does not is seen by the exit code.
func (m *Machine) runIsolated(ctx context.Context, argv []string) (string, int, error) {
	env := []string{"env", "KINGRES_BENCH_RIG_ENV=" + filepath.Join(m.cfg.Root, "no-such-rig.env"), "KINGRES_BENCH_HOST_MARKER=" + filepath.Join(m.cfg.Root, "no-such-marker")}
	return m.cfg.Run(ctx, env[0], append(env[1:], argv...)...)
}

func (m *Machine) ballastPath() string { return filepath.Join(m.cfg.Root, "trial-ballast") }

// Ballast fills the budget file system to percent with a file.
func (m *Machine) Ballast(ctx context.Context, percent int) (func() error, error) {
	if percent <= 0 || percent > 100 {
		return nil, fmt.Errorf("ballast of %d percent", percent)
	}
	s, err := m.sampler(m.cfg.Root).Sample()
	if err != nil {
		return nil, err
	}
	want := s.BudgetTotal*int64(percent)/100 - s.BudgetUsed
	if want <= 0 {
		return func() error { return nil }, nil
	}
	f, err := os.OpenFile(m.ballastPath(), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	err = m.cfg.Fallocate(f, want)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	remove := func() error {
		if e := os.Remove(m.ballastPath()); e != nil && !os.IsNotExist(e) {
			return e
		}
		return nil
	}
	if err != nil {
		_ = remove()
		return nil, fmt.Errorf("filling the budget file system: %w", err)
	}
	return remove, nil
}

// spill is the short run of the trial: a writer that keeps appending to a file
// below the budget root until it is stopped or the file system answers "no
// space". The watcher must see the filled file system and stop it. (A cluster
// formed on a file system that is already at the fill line cannot form at all,
// so the trial does not form one; the formed cluster is covered by the
// cluster test.)
type spill struct {
	stop chan struct{}
	done chan struct{}
	once sync.Once
	path string
}

func (m *Machine) StartShortRun(ctx context.Context) (bench.ShortRun, error) {
	sp := &spill{stop: make(chan struct{}), done: make(chan struct{}), path: filepath.Join(m.cfg.Root, "trial-spill")}
	f, err := os.OpenFile(sp.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	go func() {
		defer close(sp.done)
		defer f.Close()
		buf := make([]byte, 1<<20)
		for {
			select {
			case <-sp.stop:
				return
			default:
			}
			if _, err := f.Write(buf); err != nil {
				<-sp.stop // the file system is full; wait to be stopped
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	return sp, nil
}

func (s *spill) Stop(context.Context) error {
	s.once.Do(func() { close(s.stop) })
	select {
	case <-s.done:
	case <-time.After(10 * time.Second):
		return errors.New("the short run did not stop")
	}
	if err := os.Remove(s.path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// CoreFiles lists the core dumps below the budget root and in the working directory: files named core or core.* that are ELF files of the type ET_CORE (a name alone
// also matches core.go and core.js). The budget root is searched through; the working directory only itself, because a process that dumps core leaves the file in its own
// working directory and the working directory may be a whole source tree.
func (m *Machine) CoreFiles() ([]string, error) {
	var out []string
	named := func(n string) bool { return n == "core" || strings.HasPrefix(n, "core.") }
	if m.cfg.Root != "" {
		_ = filepath.WalkDir(m.cfg.Root, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if !d.IsDir() && named(d.Name()) && isCoreFile(p) {
				out = append(out, p)
			}
			return nil
		})
	}
	if wd, err := os.Getwd(); err == nil && wd != "" && filepath.Clean(wd) != filepath.Clean(m.cfg.Root) {
		if ents, err := os.ReadDir(wd); err == nil {
			for _, e := range ents {
				if !e.IsDir() && named(e.Name()) && isCoreFile(filepath.Join(wd, e.Name())) {
					out = append(out, filepath.Join(wd, e.Name()))
				}
			}
		}
	}
	return out, nil
}

func (m *Machine) Unmount(ctx context.Context) error {
	if !m.mounted() {
		return nil
	}
	name, args := m.elevated("bash", m.script("rig/budget-fs.sh"), "umount", m.cfg.Root, m.cfg.File)
	if out, code, err := m.cfg.Run(ctx, name, args...); err != nil || code != 0 {
		return fmt.Errorf("unmounting (%v, exit %d): %s", err, code, strings.TrimSpace(out))
	}
	return nil
}

// checkMountRoot refuses a mount point that exists and is not empty: a loop
// mount over a directory hides what is in it, and a root that was chosen by a
// mistake (a home directory) must never be mounted over, chowned or used as
// the harness root (review M5). A missing directory, an empty one and one that
// holds only the launcher marker are allowed.
func checkMountRoot(root string) error {
	ents, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("the budget root %s cannot be read: %w", root, err)
	}
	for _, e := range ents {
		if e.Name() != ".kingres-bench-root" {
			return fmt.Errorf("the budget root %s is not empty (%s): refused, it must be a new or empty directory", root, e.Name())
		}
	}
	return nil
}

// launcherDirs are the directories that rig/launch.sh points HOME, TMPDIR, XDG_CACHE_HOME, GOCACHE, GOTMPDIR and KINGRES_TEST_ROOT at, below the budget root.
var launcherDirs = []string{"home", "tmp", "cache", "gocache", "gotmp", "test"}

// makeLauncherDirs makes them once the budget file system is mounted. The launcher does not make them before the mount: a directory in the root that is not mounted yet
// makes checkMountRoot refuse the mount (and the mount would hide it).
func (m *Machine) makeLauncherDirs() error {
	for _, d := range launcherDirs {
		if err := os.MkdirAll(filepath.Join(m.cfg.Root, d), 0o755); err != nil {
			return fmt.Errorf("making %s in the budget file system: %w", d, err)
		}
	}
	return nil
}

// isCoreFile says whether a file is a core dump: it is named core or core.*, and it is an ELF file of the type ET_CORE. (A name alone also matches core.go and core.js of
// a source tree.)
func isCoreFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return dumpName(filepath.Base(path))
	}
	defer f.Close()
	var h [18]byte
	if _, err := io.ReadFull(f, h[:]); err != nil {
		// A dump that was cut short (the disk was full, or the process was killed while it was written) or an empty one has no header to read: by the name the kernel gives
		// (core, or core and the pid) it is still the trace of a crash that the limit of zero should have prevented.
		return dumpName(filepath.Base(path))
	}
	if h[0] != 0x7f || h[1] != 'E' || h[2] != 'L' || h[3] != 'F' {
		return false
	}
	// e_type is at offset 16, in the byte order of the file (EI_DATA at offset 5: 1 little endian, 2 big endian); 4 is ET_CORE.
	if h[5] == 2 {
		return h[16] == 0 && h[17] == 4
	}
	return h[16] == 4 && h[17] == 0
}

// dumpName says whether a name is one that the kernel gives a core dump by default: core, or core. and the pid (a name like core.go or core.js is not).
func dumpName(n string) bool {
	if n == "core" {
		return true
	}
	rest, ok := strings.CutPrefix(n, "core.")
	if !ok || rest == "" {
		return false
	}
	for _, c := range rest {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
