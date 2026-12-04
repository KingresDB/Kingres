// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
)

// The WAL directory of an instance (phase 20, design section 17): the layout below the root, the markers, the refusals, the check at every start, the
// standby paths and the removal. The PostgreSQL programs are replaced by a fake that does what initdb and pg_basebackup do with --waldir: the directory
// is made (it must be absent or empty) and pg_wal of the data directory becomes a link to it.

const (
	tCluster = "c1"
	tServer  = "s1"
)

type walFake struct {
	*fakeServer
	t        *testing.T
	args     map[string][]string // the last arguments of each program
	failInit bool
}

func (f *walFake) run(ctx context.Context, prog string, args ...string) (string, error) {
	switch prog {
	case "initdb", "pg_basebackup":
		f.args[prog] = args
		var data, waldir string
		for i, a := range args {
			if a == "-D" {
				data = args[i+1]
			}
			if strings.HasPrefix(a, "--waldir=") {
				waldir = strings.TrimPrefix(a, "--waldir=")
			}
		}
		if err := os.MkdirAll(data, 0o700); err != nil {
			f.t.Fatal(err)
		}
		if waldir != "" {
			if ents, err := os.ReadDir(waldir); err == nil && len(ents) > 0 {
				return "pg_basebackup: error: directory \"" + waldir + "\" exists but is not empty", errors.New("exit 1")
			}
			if err := os.MkdirAll(waldir, 0o700); err != nil {
				f.t.Fatal(err)
			}
			if err := os.Symlink(waldir, filepath.Join(data, "pg_wal")); err != nil {
				f.t.Skipf("no symbolic links here: %v", err)
			}
		} else if err := os.MkdirAll(filepath.Join(data, "pg_wal"), 0o700); err != nil {
			f.t.Fatal(err)
		}
		for _, n := range []string{"postgresql.conf", "pg_hba.conf"} {
			if err := os.WriteFile(filepath.Join(data, n), []byte("# fake\n"), 0o600); err != nil {
				f.t.Fatal(err)
			}
		}
		if f.failInit && prog == "initdb" {
			return "initdb: error", errors.New("exit 1")
		}
		return "", nil
	}
	return f.fakeServer.run(ctx, prog, args...)
}

type walEnv struct {
	m    *Manager
	f    *walFake
	root string
}

func newWalEnv(t *testing.T) *walEnv {
	t.Helper()
	fs := &fakeServer{starts: []fakeStart{{ok: true}}}
	m := newFakeManager(t, fs)
	root := t.TempDir()
	m.walRoot = root
	m.SetWalFsType(func(string) (string, error) { return "ext4", nil })
	f := &walFake{fakeServer: fs, t: t, args: map[string][]string{}}
	m.runner = f.run
	// Cleanup runs before the removal of the temporary directories (last in, first out): remove the links first, then the trees, and retry, because on Windows a
	// link or a file that was just closed can still hold its directory.
	t.Cleanup(func() {
		for try := 0; try < 20; try++ {
			_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
				if err == nil && d.Type()&os.ModeSymlink != 0 {
					_ = os.Remove(p)
				}
				return nil
			})
			if os.RemoveAll(root) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	return &walEnv{m: m, f: f, root: root}
}

func (e *walEnv) markRoot(t *testing.T, cluster, server string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(e.root, walcheck.RootMarker), []byte(walcheck.MarkerText(cluster, server)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (e *walEnv) spec(id int) Spec {
	return Spec{ID: id, SuperuserPassword: "pw", Settings: ManagedSettings{Port: 57001, ListenAddresses: "127.0.0.1", MaxConnections: 50}.WithWal(e.root, tCluster, tServer, "ext4")}
}

func (e *walEnv) standby(id int) StandbySpec {
	s := e.spec(id).Settings
	s.WalToken = "inherited-from-the-own-instance"
	return StandbySpec{ID: id, Settings: s, Conninfo: "host=x", Slot: "s"}
}

func TestInitWithAWalRootMakesTheLayoutAndTheLink(t *testing.T) {
	e := newWalEnv(t)
	e.markRoot(t, tCluster, tServer)
	if err := e.m.Init(context.Background(), e.spec(1)); err != nil {
		t.Fatal(err)
	}
	s, _ := e.m.Settings(1)
	if s.WalToken == "" || s.WalRoot != e.root {
		t.Fatalf("settings: %+v", s)
	}
	b, err := os.ReadFile(filepath.Join(e.root, "1", walcheck.InstanceMarker))
	if err != nil || string(b) != walcheck.InstanceMarkerText(tCluster, 1, s.WalToken) {
		t.Fatalf("instance marker: %q %v", b, err)
	}
	want := filepath.Join(e.root, "1", "pg_wal")
	var got string
	for _, a := range e.f.args["initdb"] {
		if strings.HasPrefix(a, "--waldir=") {
			got = strings.TrimPrefix(a, "--waldir=")
		}
	}
	if got != want {
		t.Fatalf("initdb --waldir = %q, want %q", got, want)
	}
	data, _ := e.m.DataDir(1)
	if tgt, err := os.Readlink(filepath.Join(data, "pg_wal")); err != nil || tgt != want {
		t.Fatalf("link: %q %v", tgt, err)
	}
	mk, _ := e.m.Managed(1)
	if mk.WalPath != want {
		t.Fatalf("marker WalPath %q", mk.WalPath)
	}
	// the instance starts: the check passes
	if err := e.m.Start(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
}

func TestInitWithoutAWalRootIsAsBefore(t *testing.T) {
	e := newWalEnv(t)
	sp := e.spec(1)
	sp.Settings = ManagedSettings{Port: 57001, ListenAddresses: "127.0.0.1", MaxConnections: 50}
	if err := e.m.Init(context.Background(), sp); err != nil {
		t.Fatal(err)
	}
	for _, a := range e.f.args["initdb"] {
		if strings.HasPrefix(a, "--waldir") {
			t.Fatal("initdb got --waldir for an instance without a WAL root")
		}
	}
	if ents, _ := os.ReadDir(e.root); len(ents) != 0 {
		t.Fatalf("the root was touched: %v", ents)
	}
}

func TestInitRefusesARootThatHasNoMarkerAndCreatesNothing(t *testing.T) {
	e := newWalEnv(t) // a device that is not mounted: an empty directory
	err := e.m.Init(context.Background(), e.spec(1))
	if !errors.Is(err, ErrWalDirectoryUnrecognised) {
		t.Fatalf("err = %v", err)
	}
	if ents, _ := os.ReadDir(e.root); len(ents) != 0 {
		t.Fatalf("something was created on the empty mount point: %v", ents)
	}
	if e.m.Exists(1) {
		t.Fatal("the instance was created")
	}
	// the marker of another cluster is no better
	e.markRoot(t, "other", tServer)
	if err := e.m.Init(context.Background(), e.spec(1)); !errors.Is(err, ErrWalDirectoryUnrecognised) {
		t.Fatalf("another cluster's marker: %v", err)
	}
}

func TestInitRefusesAFileSystemThatIsNotOnTheAllowlist(t *testing.T) {
	e := newWalEnv(t)
	e.markRoot(t, tCluster, tServer)
	e.m.SetWalFsType(func(string) (string, error) { return "tmpfs", nil })
	if err := e.m.Init(context.Background(), e.spec(1)); !errors.Is(err, ErrWalDirectoryUnrecognised) {
		t.Fatalf("err = %v", err)
	}
}

func TestAFailedInitRemovesTheDirectoryItMadeBelowTheRoot(t *testing.T) {
	e := newWalEnv(t)
	e.markRoot(t, tCluster, tServer)
	e.f.failInit = true
	if err := e.m.Init(context.Background(), e.spec(1)); err == nil {
		t.Fatal("initdb failed and Init did not")
	}
	ents, _ := os.ReadDir(e.root)
	if len(ents) != 1 || ents[0].Name() != walcheck.RootMarker {
		t.Fatalf("what is left below the root: %v", ents)
	}
}

func TestALeftoverDirectoryOfAnotherInstanceIsRefusedAndNeverDeleted(t *testing.T) {
	e := newWalEnv(t)
	e.markRoot(t, tCluster, tServer)
	foreign := filepath.Join(e.root, "1")
	if err := os.MkdirAll(filepath.Join(foreign, "pg_wal"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foreign, walcheck.InstanceMarker), []byte(walcheck.InstanceMarkerText("other", 1, "t")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foreign, "pg_wal", "000000010000000000000001"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Init(context.Background(), e.spec(1)); !errors.Is(err, ErrWalDirectoryUnrecognised) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(foreign, "pg_wal", "000000010000000000000001")); err != nil {
		t.Fatalf("the foreign file was deleted: %v", err)
	}
	// a leftover of this cluster and instance with an empty pg_wal is reused, one with WAL in it is not
	if err := os.WriteFile(filepath.Join(foreign, walcheck.InstanceMarker), []byte(walcheck.InstanceMarkerText(tCluster, 1, "old")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Init(context.Background(), e.spec(1)); !errors.Is(err, ErrWalDirectoryUnrecognised) {
		t.Fatalf("a leftover with WAL in it: %v", err)
	}
	if err := os.Remove(filepath.Join(foreign, "pg_wal", "000000010000000000000001")); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Init(context.Background(), e.spec(1)); err != nil {
		t.Fatalf("an empty leftover of this instance: %v", err)
	}
}

func TestTheStartChecksTheMarkerTheTokenAndTheFileSystem(t *testing.T) {
	ctx := context.Background()
	e := newWalEnv(t)
	e.markRoot(t, tCluster, tServer)
	if err := e.m.Init(ctx, e.spec(1)); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(e.root, "1", walcheck.InstanceMarker)
	good, _ := os.ReadFile(marker)

	// another token: not started, the refusal is recorded and clears when the marker is right again
	if err := os.WriteFile(marker, []byte(walcheck.InstanceMarkerText(tCluster, 1, "other")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Start(ctx, 1); !errors.Is(err, ErrWalDirectoryUnrecognised) {
		t.Fatalf("another token: %v", err)
	}
	if _, ok := e.m.WalRefused()[1]; !ok {
		t.Fatal("the refusal is not recorded")
	}
	if n := e.f.nStart; n != 0 {
		t.Fatalf("pg_ctl start ran %d times for a refused instance", n)
	}
	// another cluster
	if err := os.WriteFile(marker, []byte(walcheck.InstanceMarkerText("other", 1, "x")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Start(ctx, 1); !errors.Is(err, ErrWalDirectoryUnrecognised) {
		t.Fatalf("another cluster: %v", err)
	}
	// no marker
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Start(ctx, 1); !errors.Is(err, ErrWalDirectoryUnrecognised) {
		t.Fatalf("no marker: %v", err)
	}
	// the device is not mounted: the target is gone
	if err := os.WriteFile(marker, good, 0o600); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(e.root, "1", "pg_wal.away")
	if err := os.Rename(filepath.Join(e.root, "1", "pg_wal"), moved); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Start(ctx, 1); !errors.Is(err, ErrWalDirectoryUnrecognised) {
		t.Fatalf("no target: %v", err)
	}
	if err := os.Rename(moved, filepath.Join(e.root, "1", "pg_wal")); err != nil {
		t.Fatal(err)
	}
	// a file system that is not on the allowlist
	e.m.SetWalFsType(func(string) (string, error) { return "nfs", nil })
	if err := e.m.Start(ctx, 1); !errors.Is(err, ErrWalDirectoryUnrecognised) {
		t.Fatalf("nfs: %v", err)
	}
	e.m.SetWalFsType(func(string) (string, error) { return "xfs", nil })
	if err := e.m.Start(ctx, 1); err != nil {
		t.Fatalf("the right directory does not start: %v", err)
	}
	if _, ok := e.m.WalRefused()[1]; ok {
		t.Fatal("the refusal did not clear")
	}
}

func TestAnInstanceWithoutAWalRootIsNotLookedAtEvenWithALinkOfAnOperator(t *testing.T) {
	ctx := context.Background()
	e := newWalEnv(t)
	sp := e.spec(1)
	sp.Settings = ManagedSettings{Port: 57001, ListenAddresses: "127.0.0.1", MaxConnections: 50}
	if err := e.m.Init(ctx, sp); err != nil {
		t.Fatal(err)
	}
	data, _ := e.m.DataDir(1)
	elsewhere := t.TempDir()
	if err := os.RemoveAll(filepath.Join(data, "pg_wal")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(data, "pg_wal")); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	if err := e.m.Start(ctx, 1); err != nil {
		t.Fatalf("an operator's link must start as before (rule 1): %v", err)
	}
}

func TestTheMoveHookNamesTheTokenOfAnInstanceUnderAMove(t *testing.T) {
	ctx := context.Background()
	e := newWalEnv(t)
	e.markRoot(t, tCluster, tServer)
	if err := e.m.Init(ctx, e.spec(1)); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(e.root, "1", walcheck.InstanceMarker)
	if err := os.WriteFile(marker, []byte(walcheck.InstanceMarkerText(tCluster, 1, "new")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Start(ctx, 1); !errors.Is(err, ErrWalDirectoryUnrecognised) {
		t.Fatalf("without the hook: %v", err)
	}
	e.m.SetWalMoveHook(func(int, string) (string, bool) { return "new", true })
	if err := e.m.Start(ctx, 1); err != nil {
		t.Fatalf("with the token of the move: %v", err)
	}
}

func TestAStandbyGetsItsOwnDirectoryAndTokenAndRemovesWhatItMade(t *testing.T) {
	ctx := context.Background()
	e := newWalEnv(t)
	e.markRoot(t, tCluster, tServer)
	sp := e.standby(101)
	if err := e.m.InitStandby(ctx, sp); err != nil {
		t.Fatal(err)
	}
	s, _ := e.m.Settings(101)
	if s.WalToken == "" || s.WalToken == "inherited-from-the-own-instance" {
		t.Fatalf("the standby kept the token of another instance: %q", s.WalToken)
	}
	want := filepath.Join(e.root, "101", "pg_wal")
	var got string
	for _, a := range e.f.args["pg_basebackup"] {
		if strings.HasPrefix(a, "--waldir=") {
			got = strings.TrimPrefix(a, "--waldir=")
		}
	}
	if got != want {
		t.Fatalf("pg_basebackup --waldir = %q, want %q", got, want)
	}
	// a rebuild empties the pg_wal below the root (and only that), keeps the marker, and the base backup then finds it empty
	seg := filepath.Join(want, "000000010000000000000001")
	if err := os.WriteFile(seg, []byte("wal"), 0o600); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(e.root, "101", walcheck.InstanceMarker)
	if err := e.m.RebaseStandby(ctx, 101, StandbySpec{ID: 101, Settings: ManagedSettings{Port: 57001, ListenAddresses: "127.0.0.1", MaxConnections: 50}, Conninfo: "host=x", Slot: "s"}); err != nil {
		t.Fatalf("the rebuild of a standby with its WAL below the root: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("the marker is gone: %v", err)
	}
	if _, err := os.Stat(seg); err == nil {
		t.Fatal("the old WAL segment is still there")
	}
	s2, _ := e.m.Settings(101)
	if s2.WalRoot != e.root || s2.WalToken != s.WalToken {
		t.Fatalf("the rebuild lost the placement: %+v", s2)
	}
	// a failed creation removes its directory below the root, so that the second try is not refused
	e2 := newWalEnv(t)
	e2.markRoot(t, tCluster, tServer)
	e2.m.runner = func(ctx context.Context, prog string, args ...string) (string, error) {
		if prog == "pg_basebackup" {
			return "no", errors.New("exit 1")
		}
		return e2.f.run(ctx, prog, args...)
	}
	if err := e2.m.InitStandby(ctx, e2.standby(101)); err == nil {
		t.Fatal("pg_basebackup failed and InitStandby did not")
	}
	if ents, _ := os.ReadDir(e2.root); len(ents) != 1 {
		t.Fatalf("a failed standby left %v below the root", ents)
	}
}

func TestARebuildRefusesAnInstanceWhoseMarkerIsNotItsOwn(t *testing.T) {
	ctx := context.Background()
	e := newWalEnv(t)
	e.markRoot(t, tCluster, tServer)
	if err := e.m.InitStandby(ctx, e.standby(101)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.root, "101", walcheck.InstanceMarker), []byte(walcheck.InstanceMarkerText(tCluster, 101, "stranger")), 0o600); err != nil {
		t.Fatal(err)
	}
	seg := filepath.Join(e.root, "101", "pg_wal", "000000010000000000000001")
	if err := os.WriteFile(seg, []byte("wal"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.m.RebaseStandby(ctx, 101, StandbySpec{ID: 101, Settings: ManagedSettings{Port: 57001}, Conninfo: "host=x", Slot: "s"}); !errors.Is(err, ErrWalDirectoryUnrecognised) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(seg); err != nil {
		t.Fatalf("a directory that is not ours was emptied: %v", err)
	}
}

func TestARebaseDoesNotKeepADirectoryOfAMove(t *testing.T) {
	d := t.TempDir()
	for _, n := range []string{"pg_wal.kingres-moved-7", "base", "pg_wal.old"} {
		if err := os.MkdirAll(filepath.Join(d, n), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeMovedWalDirs(d); err != nil {
		t.Fatal(err)
	}
	for n, want := range map[string]bool{"pg_wal.kingres-moved-7": false, "base": true, "pg_wal.old": true} {
		if _, err := os.Stat(filepath.Join(d, n)); (err == nil) != want {
			t.Fatalf("%s present = %v, want %v", n, err == nil, want)
		}
	}
}

func TestRemoveTakesTheWalDirectoryAndTheRootMarkerWithTheLastInstance(t *testing.T) {
	ctx := context.Background()
	e := newWalEnv(t)
	e.markRoot(t, tCluster, tServer)
	if err := e.m.Init(ctx, e.spec(1)); err != nil {
		t.Fatal(err)
	}
	if err := e.m.InitStandby(ctx, e.standby(101)); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Remove(ctx, 101); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.root, "101")); err == nil {
		t.Fatal("the WAL directory of the removed instance is still there")
	}
	if _, err := os.Stat(filepath.Join(e.root, walcheck.RootMarker)); err != nil {
		t.Fatal("the root marker went while another instance lives here")
	}
	if err := e.m.Remove(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(e.root); len(ents) != 0 {
		t.Fatalf("what is left below the root after the last instance: %v", ents)
	}
}

func TestRemoveLeavesADirectoryWhoseMarkerIsNotItsOwnAndTheRoot(t *testing.T) {
	ctx := context.Background()
	e := newWalEnv(t)
	e.markRoot(t, tCluster, tServer)
	if err := e.m.Init(ctx, e.spec(1)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.root, "1", walcheck.InstanceMarker), []byte(walcheck.InstanceMarkerText(tCluster, 1, "stranger")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Remove(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.root, "1", "pg_wal")); err != nil {
		t.Fatalf("a directory with a stranger's marker was deleted: %v", err)
	}
	if _, err := os.Stat(e.root); err != nil {
		t.Fatal("the root is gone")
	}
	if e.m.Exists(1) {
		t.Fatal("the instance is still there")
	}
}

func TestWriteManagedKeepsThePlacementOfTheWal(t *testing.T) {
	ctx := context.Background()
	e := newWalEnv(t)
	e.markRoot(t, tCluster, tServer)
	if err := e.m.Init(ctx, e.spec(1)); err != nil {
		t.Fatal(err)
	}
	before, _ := e.m.Settings(1)
	// a caller that built its settings from nothing
	if err := e.m.WriteManaged(1, ManagedSettings{Port: 57001, ListenAddresses: "127.0.0.1", MaxConnections: 60}); err != nil {
		t.Fatal(err)
	}
	after, _ := e.m.Settings(1)
	if after.WalRoot != before.WalRoot || after.WalToken != before.WalToken || after.WalCluster != tCluster || after.MaxConnections != 60 {
		t.Fatalf("settings after: %+v", after)
	}
	// the move's own writers change their own fields only
	if err := e.m.SetWalPlacement(1, "", ""); err != nil {
		t.Fatal(err)
	}
	cur, _ := e.m.Settings(1)
	if cur.WalRoot != "" || cur.MaxConnections != 60 {
		t.Fatalf("SetWalPlacement: %+v", cur)
	}
}

func TestAnInstanceMadeFromAnotherInheritsTheRootButNotTheToken(t *testing.T) {
	s := ManagedSettings{WalRoot: "/r", WalCluster: "c", WalServer: "s", WalToken: "t", WalDevice: "d"}
	n := s.ForNewInstance(nil, 0)
	if n.WalRoot != "/r" || n.WalCluster != "c" || n.WalServer != "s" || n.WalDevice != "d" || n.WalToken != "" {
		t.Fatalf("%+v", n)
	}
}

func TestNeedBytesAddsEveryTermOfTheDesign(t *testing.T) {
	const gib = int64(1) << 30
	in := []walcheck.InstanceNeed{{MaxWalSizeBytes: 1 * gib, WalKeepSizeBytes: 2 * gib, Standbys: 1}, {MaxWalSizeBytes: 1 * gib}}
	if got, want := walcheck.NeedBytes(in, 4*gib, nil), 1*gib+2*gib+4*gib+1*gib+1*gib; got != want {
		t.Fatalf("need %d, want %d", got, want)
	}
	if got := walcheck.NeedBytes(in, 4*gib, func(int) int64 { return gib }); got != 9*gib+2*gib {
		t.Fatalf("with an allowance: %d", got)
	}
}

func TestTheGuardRefusesByPhaseAndLetsTheMoveAndTheRecoveryPass(t *testing.T) {
	ctx := context.Background()
	e := newWalEnv(t)
	e.markRoot(t, tCluster, tServer)
	if err := e.m.Init(ctx, e.spec(1)); err != nil {
		t.Fatal(err)
	}
	put := func(phase, ended string) {
		p, _ := e.m.MovePaths(1)
		_ = os.WriteFile(filepath.Join(p.Dir, "wal-move.json"), []byte(`{"task":1,"instance":1,"phase":"`+phase+`","ended":"`+ended+`"}`), 0o600)
	}
	for _, phase := range []string{"prepared", "stopping", "stopped", "copying", "copied", "swapping", "swapped"} {
		put(phase, "")
		if err := e.m.Start(ctx, 1); !errors.Is(err, ErrWalMoveInProgress) {
			t.Fatalf("start in %s: %v", phase, err)
		}
		if err := e.m.Stop(ctx, 1); !errors.Is(err, ErrWalMoveInProgress) {
			t.Fatalf("stop in %s: %v", phase, err)
		}
		if err := e.m.Restart(ctx, 1); !errors.Is(err, ErrWalMoveInProgress) {
			t.Fatalf("restart in %s: %v", phase, err)
		}
		if err := e.m.Remove(ctx, 1); !errors.Is(err, ErrWalMoveInProgress) {
			t.Fatalf("remove in %s: %v", phase, err)
		}
		if _, err := e.m.Rewind(ctx, 1, "host=x"); !errors.Is(err, ErrWalMoveInProgress) {
			t.Fatalf("rewind in %s: %v", phase, err)
		}
		if err := e.m.RebaseStandby(ctx, 1, StandbySpec{ID: 1, Conninfo: "x", Slot: "s"}); !errors.Is(err, ErrWalMoveInProgress) {
			t.Fatalf("rebuild in %s: %v", phase, err)
		}
		// the move's own step and the shutdown paths are not refused by the guard
		if err := e.m.moveGuard(WithMoveStep(ctx), 1, opStart); err != nil {
			t.Fatalf("the move's own step in %s: %v", phase, err)
		}
	}
	// after the point of no return a start and a stop are allowed, a rebuild, a rewind and a removal are not
	for _, phase := range []string{"starting", "started", "cleanup"} {
		put(phase, "")
		for _, op := range []moveOp{opStart, opStop} {
			if err := e.m.moveGuard(ctx, 1, op); err != nil {
				t.Fatalf("op %d in %s: %v", op, phase, err)
			}
		}
		if err := e.m.Remove(ctx, 1); !errors.Is(err, ErrWalMoveInProgress) {
			t.Fatalf("remove in %s: %v", phase, err)
		}
		if err := e.m.RebaseStandby(ctx, 1, StandbySpec{ID: 1, Conninfo: "x", Slot: "s"}); !errors.Is(err, ErrWalMoveInProgress) {
			t.Fatalf("rebuild in %s: %v", phase, err)
		}
	}
	// a move that the local recovery ended refuses nothing; an unreadable state file refuses everything
	put("copying", "rolledBackLocally")
	if err := e.m.Start(ctx, 1); err != nil {
		t.Fatalf("after the recovery: %v", err)
	}
	p, _ := e.m.MovePaths(1)
	_ = os.WriteFile(filepath.Join(p.Dir, "wal-move.json"), []byte("{"), 0o600)
	if err := e.m.Start(ctx, 1); !errors.Is(err, ErrWalMoveInProgress) {
		t.Fatalf("an unreadable state file: %v", err)
	}
}
