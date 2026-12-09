// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/avharness"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/bench"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
)

// Source is what the adapter needs of the faults of the phase 8 harness;
// *avharness.Cluster implements it.
type Source interface {
	KillInstance(i int) avharness.Nemesis
	KillKingresd(i int) avharness.Nemesis
	PauseInstance(i int) avharness.Nemesis
	PauseKingresd(i int) avharness.Nemesis
	ControlPartition(side ...int) avharness.Nemesis
}

// ErrNotAvailable is returned by a nemesis that cannot run on this machine
// (N7 without a tiny file system). The scheduler records it as an error entry
// of the event and goes on; the fault was not applied.
var ErrNotAvailable = errors.New("not available on this rig")

// Config of the nemeses of one cluster.
type Config struct {
	Nodes int
	// DataDir returns the data directory of node i (for the kill of a standby
	// instance, whose pid file is below it).
	DataDir func(i int) string
	// SetClockOffset sets the clock offset of node i's kingresd in
	// milliseconds (0 removes it): the fault hook of kingresd (N8). It
	// replaces the whole fault file of the node, so the adapter never runs it
	// beside a partition.
	SetClockOffset func(i int, offsetMs int64)
	// TinyDir is the directory of the tiny file system of design 5.3 rule 9
	// that holds the data of one instance; empty when it could not be mounted
	// (N7 is then not available).
	TinyDir string
	// PGBinDir is the bin directory of this run's PostgreSQL install: the
	// postmaster of a standby is killed only when /proc/<pid>/exe is a
	// postgres below it (review M4). Empty refuses every standby kill.
	PGBinDir string
	// VerifyPID checks that a pid read from postmaster.pid is the postmaster
	// of this run before it is killed (the file can be stale, and a pid is
	// reused). The default reads /proc; a test replaces it.
	VerifyPID func(pid int, pgdata string) error
	// KillPID kills the process with this pid; nil means the handle taken before the check is killed (a test replaces it).
	KillPID func(pid int) error
	// FreeBytes returns the free bytes of a directory (statfs by default).
	FreeBytes func(dir string) (int64, error)
}

// TargetName is the name of the target of node i, as Env.Resolve builds it.
func TargetName(i int) string { return "node-" + strconv.Itoa(i) }

// TargetInfo carries the instance of the target (the "instance=<id>" of a
// member of the replication topology).
func TargetInfo(instance int) string { return "instance=" + strconv.Itoa(instance) }

// ParseTarget reads the node index and the instance id (0 when absent) from a
// target and refuses an index outside the cluster.
func ParseTarget(t chaos.Target, nodes int) (node, instance int, err error) {
	s, ok := strings.CutPrefix(t.Name, "node-")
	if !ok {
		return 0, 0, fmt.Errorf("target %q is not a node", t.Name)
	}
	node, err = strconv.Atoi(s)
	if err != nil || node < 0 || node >= nodes {
		return 0, 0, fmt.Errorf("target %q is outside the cluster of %d nodes", t.Name, nodes)
	}
	if v, ok := strings.CutPrefix(t.Info, "instance="); ok {
		if instance, err = strconv.Atoi(v); err != nil {
			return 0, 0, fmt.Errorf("target info %q: %w", t.Info, err)
		}
	}
	return node, instance, nil
}

// Nemeses builds one chaos.Nemesis for each fault of the catalogue that runs
// on Tier 0 (N1, N2, N4, N7, N8 and N9). Faults of the harness map as
//
//	N1 -> KillInstance (a standby instance: the pid file is read and the
//	      process killed; kingresd brings it back)
//	N2 -> KillKingresd
//	N9 -> PauseKingresd, or PauseInstance with args["what"] = "instance"
//	N4 -> ControlPartition of the target (Heal is HealAll, so one partition
//	      is live at a time, and none beside a clock offset)
//
// N7 (the tiny file system) and N8 (the clock offset of the hook) are chaos
// code: ClockStep of the harness moves the clock of a PostgreSQL instance
// through a preload shim, which is not what N8 tests (the lease manager's
// clock), so it is not used.
func Nemeses(src Source, cfg Config) map[chaos.NemesisID]chaos.Nemesis {
	if cfg.VerifyPID == nil {
		binDir := cfg.PGBinDir
		if r, err := filepath.EvalSymlinks(binDir); err == nil { // /proc/<pid>/exe is always resolved
			binDir = r
		}
		cfg.VerifyPID = func(pid int, pgdata string) error { return verifyPostmasterProc(pid, pgdata, binDir) }
	}
	if cfg.FreeBytes == nil {
		cfg.FreeBytes = func(dir string) (int64, error) { free, _, err := bench.RealStatfs(dir); return free, err }
	}
	st := &state{clock: map[int]bool{}}
	mk := func(build func(node, instance int, args map[string]string) (avharness.Nemesis, error)) chaos.Nemesis {
		return &kept{cfg: cfg, build: build, live: map[string]avharness.Nemesis{}}
	}
	return map[chaos.NemesisID]chaos.Nemesis{
		chaos.N1: mk(func(i, inst int, _ map[string]string) (avharness.Nemesis, error) {
			if inst <= 1 {
				return src.KillInstance(i), nil
			}
			return &standbyKill{cfg: cfg, node: i, instance: inst}, nil
		}),
		chaos.N2: mk(func(i, _ int, _ map[string]string) (avharness.Nemesis, error) { return src.KillKingresd(i), nil }),
		chaos.N9: mk(func(i, _ int, args map[string]string) (avharness.Nemesis, error) {
			switch args["what"] {
			case "", "kingresd":
				return src.PauseKingresd(i), nil
			case "instance":
				return src.PauseInstance(i), nil
			}
			return nil, fmt.Errorf("N9: what is %q, want kingresd or instance", args["what"])
		}),
		chaos.N4: mk(func(i, _ int, _ map[string]string) (avharness.Nemesis, error) {
			return &guarded{inner: src.ControlPartition(i), st: st, partition: true, node: i}, nil
		}),
		chaos.N8: mk(func(i, _ int, args map[string]string) (avharness.Nemesis, error) {
			ms := int64(2000) // a small step: the lease manager must not care
			if v := args["offset_ms"]; v != "" {
				var err error
				if ms, err = strconv.ParseInt(v, 10, 64); err != nil {
					return nil, fmt.Errorf("N8: offset_ms: %w", err)
				}
			}
			if cfg.SetClockOffset == nil {
				return nil, ErrNotAvailable
			}
			return &guarded{inner: &clockOffset{set: cfg.SetClockOffset, node: i, ms: ms}, st: st, node: i, clock: true}, nil
		}),
		chaos.N7: mk(func(i, _ int, _ map[string]string) (avharness.Nemesis, error) {
			if cfg.TinyDir == "" {
				return nil, ErrNotAvailable
			}
			return &ballast{cfg: cfg}, nil
		}),
	}
}

// kept implements chaos.Nemesis over a factory of harness faults and keeps the
// one started for each target, so that Heal reaches it.
type kept struct {
	cfg   Config
	build func(node, instance int, args map[string]string) (avharness.Nemesis, error)
	mu    sync.Mutex
	live  map[string]avharness.Nemesis
}

func (k *kept) Apply(ctx context.Context, t chaos.Target, args map[string]string) error {
	node, inst, err := ParseTarget(t, k.cfg.Nodes)
	if err != nil {
		return err
	}
	k.mu.Lock()
	if _, ok := k.live[t.Name]; ok {
		k.mu.Unlock()
		return fmt.Errorf("%s is already applied", t.Name)
	}
	n, err := k.build(node, inst, args)
	if err != nil {
		k.mu.Unlock()
		return err
	}
	k.live[t.Name] = n
	k.mu.Unlock()
	return n.Start(ctx)
}

// Heal stops the kept fault; it is idempotent and safe after a failed Apply
// (the Stop of a harness fault is).
func (k *kept) Heal(ctx context.Context, t chaos.Target) error {
	k.mu.Lock()
	n := k.live[t.Name]
	delete(k.live, t.Name)
	k.mu.Unlock()
	if n == nil {
		return nil
	}
	return n.Stop(ctx)
}

// state serialises what shares the fault file of kingresd: a partition and a
// clock offset replace each other's file.
type state struct {
	mu        sync.Mutex
	partition bool
	clock     map[int]bool
}

type guarded struct {
	inner     avharness.Nemesis
	st        *state
	partition bool // this is the partition
	clock     bool // this is a clock offset
	node      int
	on        bool
}

func (g *guarded) Name() string { return g.inner.Name() }

func (g *guarded) Start(ctx context.Context) error {
	g.st.mu.Lock()
	switch {
	case g.partition && (g.st.partition || len(g.st.clock) > 0):
		g.st.mu.Unlock()
		return errors.New("a partition or a clock offset is live: they share the fault file of kingresd")
	case g.clock && (g.st.partition || g.st.clock[g.node]):
		g.st.mu.Unlock()
		return errors.New("a partition or a clock offset of this node is live: they share the fault file of kingresd")
	}
	if g.partition {
		g.st.partition = true
	} else {
		g.st.clock[g.node] = true
	}
	g.on = true
	g.st.mu.Unlock()
	return g.inner.Start(ctx)
}

func (g *guarded) Stop(ctx context.Context) error {
	g.st.mu.Lock()
	was := g.on
	g.on = false
	g.st.mu.Unlock()
	if !was {
		return nil
	}
	err := g.inner.Stop(ctx)
	g.st.mu.Lock()
	if g.partition {
		g.st.partition = false
	} else {
		delete(g.st.clock, g.node)
	}
	g.st.mu.Unlock()
	return err
}

type clockOffset struct {
	set  func(i int, ms int64)
	node int
	ms   int64
}

func (c *clockOffset) Name() string                { return fmt.Sprintf("clock-offset-%d-%dms", c.node, c.ms) }
func (c *clockOffset) Start(context.Context) error { c.set(c.node, c.ms); return nil }
func (c *clockOffset) Stop(context.Context) error  { c.set(c.node, 0); return nil }

// standbyKill kills the postmaster of a standby instance (one that is not the
// first instance of the node, which KillInstance handles). kingresd restarts
// it; the heal does not wait, the settling of the run does.
type standbyKill struct {
	cfg      Config
	node     int
	instance int
}

func (s *standbyKill) Name() string { return fmt.Sprintf("kill-standby-%d-%d", s.node, s.instance) }

func (s *standbyKill) Start(context.Context) error {
	if s.cfg.DataDir == nil {
		return ErrNotAvailable
	}
	b, err := os.ReadFile(filepath.Join(s.cfg.DataDir(s.node), "instances", strconv.Itoa(s.instance), "pgdata", "postmaster.pid"))
	if err != nil {
		return fmt.Errorf("the instance does not run: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0]))
	if err != nil || pid <= 1 {
		return fmt.Errorf("postmaster.pid of the instance: %q", strings.SplitN(string(b), "\n", 2)[0])
	}
	// The handle is taken BEFORE the check and the same handle is killed after it: on Linux (Go 1.23 and later, go.mod says 1.27) FindProcess holds a pidfd,
	// so a pid that is reused between the check and the kill is not hit (review).
	proc, ferr := os.FindProcess(pid)
	if ferr != nil && s.cfg.KillPID == nil {
		return fmt.Errorf("the process %d: %w", pid, ferr)
	}
	if proc != nil {
		defer proc.Release()
	}
	pgdata := filepath.Join(s.cfg.DataDir(s.node), "instances", strconv.Itoa(s.instance), "pgdata")
	if err := s.cfg.VerifyPID(pid, pgdata); err != nil {
		return fmt.Errorf("kill of pid %d refused: %w", pid, err)
	}
	if s.cfg.KillPID != nil { // a test replaces the kill
		return s.cfg.KillPID(pid)
	}
	return proc.Kill()
}

func (s *standbyKill) Stop(context.Context) error { return nil }

// ballast fills the tiny file system of rule 9 and removes the file at heal.
type ballast struct{ cfg Config }

func (b *ballast) Name() string { return "full-disk" }

func (b *ballast) path() string { return filepath.Join(b.cfg.TinyDir, "chaos-ballast-kingres-chaos") }

func (b *ballast) Start(context.Context) error {
	free, err := b.cfg.FreeBytes(b.cfg.TinyDir)
	if err != nil {
		return err
	}
	if free <= 0 {
		return errors.New("no free space to fill in the tiny file system")
	}
	if free > 256<<20 {
		return fmt.Errorf("the tiny file system has %d free bytes: more than the 256 MiB of its budget, refused", free)
	}
	f, err := os.OpenFile(b.path(), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, werr := io.CopyN(f, zeros{}, free)
	if cerr := f.Close(); werr == nil || errors.Is(werr, io.EOF) {
		werr = cerr
	}
	// a full file system answers "no space left" at the end: that is the goal
	if werr != nil && !strings.Contains(werr.Error(), "no space left") {
		return werr
	}
	return nil
}

func (b *ballast) Stop(context.Context) error {
	if err := os.Remove(b.path()); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

// verifyPostmasterProc reads /proc/<pid> and judges it with verifyPostmaster.
// On a system without /proc every pid is refused.
func verifyPostmasterProc(pid int, pgdata, binDir string) error {
	root := "/proc/" + strconv.Itoa(pid)
	exe, err := os.Readlink(root + "/exe")
	if err != nil {
		return fmt.Errorf("cannot read the executable of the process: %w", err)
	}
	cmd, err := os.ReadFile(root + "/cmdline")
	if err != nil {
		return fmt.Errorf("cannot read the command line of the process: %w", err)
	}
	cwd, _ := os.Readlink(root + "/cwd") // may be unreadable; the -D argument can still prove the data directory
	return verifyPostmaster(exe, cmd, cwd, pgdata, binDir)
}

// verifyPostmaster is the judgement: the executable is a postgres below the
// bin directory of this run's install, and the process runs on the expected
// data directory (its -D argument or its working directory, which a
// postmaster sets to the data directory).
func verifyPostmaster(exe string, cmdline []byte, cwd, pgdata, binDir string) error {
	if binDir == "" {
		return errors.New("the install of this run is not known")
	}
	exe = strings.TrimSuffix(exe, " (deleted)")
	if filepath.Base(exe) != "postgres" {
		return fmt.Errorf("the executable %q is not a postgres", exe)
	}
	rel, err := filepath.Rel(filepath.Clean(binDir), filepath.Clean(exe))
	if err != nil || strings.HasPrefix(rel, "..") {
		return fmt.Errorf("the executable %q is not in the install of this run", exe)
	}
	want := resolve(pgdata)
	args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
	for i, a := range args {
		if a == "-D" && i+1 < len(args) && resolve(args[i+1]) == want {
			return nil
		}
		if d, ok := strings.CutPrefix(a, "-D"); ok && d != "" && resolve(d) == want {
			return nil
		}
	}
	if cwd != "" && resolve(cwd) == want {
		return nil
	}
	return fmt.Errorf("the process does not run on the data directory %q", pgdata)
}

// resolve cleans a path and follows its symbolic links when it can, so that the
// expected data directory and the one of the process compare equal whatever
// links lead to them.
func resolve(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}
