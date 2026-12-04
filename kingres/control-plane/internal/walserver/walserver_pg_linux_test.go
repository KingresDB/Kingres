// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package walserver_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/standby"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walmove"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walserver"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// fakeHost is a WAL root on a scratch directory: mounted, another device, ext4, owned by the test user.
type fakeHost struct{ root string }

func (fakeHost) InContainer() bool { return false }
func (h fakeHost) Open(string) (walcheck.Facts, bool, error) {
	return walcheck.Facts{IsDir: true, Dev: 2, ParentDev: 1, UID: os.Getuid(), Mode: 0o700, FsType: "ext4", FreeBytes: 1 << 40}, true, nil
}
func (h fakeHost) Mounts() ([]walcheck.Mount, error) {
	return []walcheck.Mount{{Point: walcheck.Root, Source: "/dev/test", FsType: "ext4"}}, nil
}
func (h fakeHost) List(string) ([]string, error) {
	ents, err := os.ReadDir(h.root)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out, nil
}
func (h fakeHost) ReadFile(p string) ([]byte, error) {
	return os.ReadFile(filepath.Join(h.root, filepath.Base(p)))
}
func (fakeHost) Probe(string) error     { return nil }
func (fakeHost) SELinuxEnforcing() bool { return false }
func (fakeHost) ServiceUID() int        { return os.Getuid() }

type env struct {
	m    *instance.Manager
	srv  *walserver.Server
	root string
	port int
	dsn  string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set")
	}
	base, err := os.MkdirTemp(os.Getenv("KINGRES_TEST_ROOT"), "kgm-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	root := filepath.Join(base, "walroot")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	m, err := instance.New(instance.Options{Root: filepath.Join(base, "inst"), BinDir: pgtest.BinDir(), WalRoot: root, SocketDir: filepath.Join(base, "s")})
	if err != nil {
		t.Fatal(err)
	}
	m.SetWalFsType(func(string) (string, error) { return "ext4", nil })
	port := pgtest.FreePort(t)
	hba := []instance.HBARule{{Type: "host", Databases: []string{"all"}, Users: []string{"all"}, Address: "127.0.0.0/8", Method: "scram-sha-256"}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := m.Init(ctx, instance.Spec{ID: 1, SuperuserPassword: pgtest.Password, HBA: hba, Settings: instance.ManagedSettings{Port: port, ListenAddresses: "127.0.0.1", MaxConnections: 50}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, cn := context.WithTimeout(context.Background(), time.Minute)
		defer cn()
		_ = m.Stop(c, 1)
	})
	if err := m.Start(ctx, 1); err != nil {
		t.Fatal(err)
	}
	dsn, derr := pgconninfo.Format(pgconninfo.Pair{Key: "host", Value: "127.0.0.1"}, pgconninfo.Pair{Key: "port", Value: strconv.Itoa(port)}, pgconninfo.Pair{Key: "user", Value: "kingresd"}, pgconninfo.Pair{Key: "password", Value: pgtest.Password}, pgconninfo.Pair{Key: "dbname", Value: "postgres"}, pgconninfo.Pair{Key: "sslmode", Value: "disable"})
	if derr != nil {
		t.Fatal(derr)
	}
	e := &env{m: m, root: root, port: port, dsn: dsn}
	e.srv = &walserver.Server{Local: walcheck.Local{Host: fakeHost{root: root}}, Manager: func() *instance.Manager { return m }, ServerID: "s1", Root: root}
	e.srv.Conn = func(ctx context.Context, _ int) (*pgx.Conn, error) { return pgx.Connect(ctx, e.dsn) }
	e.srv.VerifyWait = 3 * time.Second
	m.SetWalMoveHook(e.srv.Expect)
	return e
}

func (e *env) exec(t *testing.T, sql string) {
	t.Helper()
	c, err := pgx.Connect(context.Background(), e.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(context.Background()) }()
	if _, err := c.Exec(context.Background(), sql); err != nil {
		t.Fatal(err)
	}
}

func (e *env) count(t *testing.T) int {
	t.Helper()
	c, err := pgx.Connect(context.Background(), e.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(context.Background()) }()
	var n int
	if err := c.QueryRow(context.Background(), "SELECT count(*) FROM wm").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *env) prepared(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(e.root, walcheck.RootMarker), []byte(walcheck.MarkerText("c1", "s1")), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (e *env) req(phase wire.WalMovePhase) wire.WalMoveRequest {
	return wire.WalMoveRequest{Phase: phase, InstanceID: 1, TaskID: 7, Directory: e.root, ClusterID: "c1", ServerID: "s1", StopWaitMinutes: 2, OrphanMinutes: 10}
}

func (e *env) waitEnded(t *testing.T) wire.WalMoveResponse {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		r, err := e.srv.WalMove(context.Background(), e.req(wire.WalMoveStatus))
		if err != nil {
			t.Fatal(err)
		}
		if r.State != "running" {
			return r
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("the move did not end")
	return wire.WalMoveResponse{}
}

// The move of the WAL of a real instance of this major (the major of KINGRES_PG_BIN): stopped, copied, linked, started again, and every row is still there.
func TestAMoveOfARealInstanceEndsOnTheNewDirectoryWithItsData(t *testing.T) {
	e := newEnv(t)
	e.exec(t, "CREATE TABLE wm AS SELECT g FROM generate_series(1, 5000) g")
	e.prepared(t)
	if _, err := e.srv.WalMove(context.Background(), e.req(wire.WalMovePrepare)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.srv.WalMove(context.Background(), e.req(wire.WalMoveRun)); err != nil {
		t.Fatal(err)
	}
	if r := e.waitEnded(t); r.State != "idle" {
		t.Fatalf("the move ended as %+v (no state file means done)", r)
	}
	data, _ := e.m.DataDir(1)
	want := filepath.Join(e.root, "1", "pg_wal")
	if tgt, err := os.Readlink(filepath.Join(data, "pg_wal")); err != nil || tgt != want {
		t.Fatalf("pg_wal is %q (%v), want a link to %s", tgt, err, want)
	}
	if up, _ := e.m.Running(context.Background(), 1); !up {
		t.Fatal("the instance does not run after the move")
	}
	if n := e.count(t); n != 5000 {
		t.Fatalf("%d rows after the move", n)
	}
	s, _ := e.m.Settings(1)
	if s.WalRoot != e.root || s.WalToken == "" || s.WalCluster != "c1" {
		t.Fatalf("settings: %+v", s)
	}
	mk, _ := e.m.Managed(1)
	if mk.WalPath != want {
		t.Fatalf("marker WalPath %q", mk.WalPath)
	}
	if ents, _ := filepath.Glob(filepath.Join(data, "pg_wal.kingres-moved-*")); len(ents) != 0 {
		t.Fatalf("the old directory is left: %v", ents)
	}
	if _, ok, _ := e.m.MoveState(1); ok {
		t.Fatal("the state file is still there")
	}
	// the new WAL is used: a commit after the move and a restart
	e.exec(t, "INSERT INTO wm VALUES (5001)")
	if err := e.m.Restart(context.Background(), 1); err != nil {
		t.Fatalf("a restart after the move: %v", err)
	}
	if n := e.count(t); n != 5001 {
		t.Fatalf("%d rows after the restart", n)
	}
	// another move of the same instance has nothing to do
	r, err := e.srv.WalMove(context.Background(), e.req(wire.WalMovePrepare))
	if err != nil || r.Ended != "alreadyBelowRoot" {
		t.Fatalf("a second prepare: %+v %v", r, err)
	}
}

// A crash before the swap: the local recovery puts the instance back on its own directory, with nothing lost, and it starts.
func TestARealInstanceRecoversLocallyFromACrashBeforeTheSwap(t *testing.T) {
	e := newEnv(t)
	e.exec(t, "CREATE TABLE wm AS SELECT g FROM generate_series(1, 3000) g")
	e.prepared(t)
	crash := errors.New("crash")
	e.srv.Fault = func(point string) error {
		if point == "before:swapping" {
			return crash
		}
		return nil
	}
	if _, err := e.srv.WalMove(context.Background(), e.req(wire.WalMovePrepare)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.srv.WalMove(context.Background(), e.req(wire.WalMoveRun)); err != nil {
		t.Fatal(err)
	}
	if r := e.waitEnded(t); r.State != "failed" {
		t.Fatalf("status %+v", r)
	}
	// the instance is stopped and the guard keeps everything else away from it
	if up, _ := e.m.Running(context.Background(), 1); up {
		t.Fatal("the instance runs in the middle of a move")
	}
	if err := e.m.Start(context.Background(), 1); !errors.Is(err, instance.ErrWalMoveInProgress) {
		t.Fatalf("a start during the move: %v", err)
	}
	e.srv.Fault = nil
	r, err := e.srv.WalMove(context.Background(), e.req(wire.WalMoveRollback))
	if err != nil || r.Ended != string(walmove.RolledBack) {
		t.Fatalf("rollback: %+v %v", r, err)
	}
	if err := e.m.Start(context.Background(), 1); err != nil {
		t.Fatalf("the start after the local recovery: %v", err)
	}
	if n := e.count(t); n != 3000 {
		t.Fatalf("%d rows after the rollback", n)
	}
	data, _ := e.m.DataDir(1)
	if fi, err := os.Lstat(filepath.Join(data, "pg_wal")); err != nil || !fi.IsDir() {
		t.Fatalf("pg_wal is not the original directory: %v %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(e.root, "1", "pg_wal")); err == nil {
		t.Fatal("the copy was not removed")
	}
	if s, _ := e.m.Settings(1); s.WalRoot != "" {
		t.Fatalf("the settings name a root after a rollback: %+v", s)
	}
	// The record of the ended move stays in the state file; a later move of the same instance (another task) is no less possible for it. The cluster test
	// of the move found that every later prepare was refused with wal_move_in_progress.
	again := e.req(wire.WalMovePrepare)
	again.TaskID = 8
	if r, err := e.srv.WalMove(context.Background(), again); err != nil || r.Phase != string(walmove.Prepared) {
		t.Fatalf("a prepare of a later task after the rollback: %+v %v", r, err)
	}
	// ...but never while a move has not ended
	other := e.req(wire.WalMovePrepare)
	other.TaskID = 9
	if _, err := e.srv.WalMove(context.Background(), other); err == nil {
		t.Fatal("a prepare of a third task was accepted while the second move has not ended")
	}
}

// A crash after the point of no return: the instance keeps the new directory, the recovery finishes the cleanup, and it starts on it.
func TestARealInstanceKeepsTheNewDirectoryAfterThePointOfNoReturn(t *testing.T) {
	e := newEnv(t)
	e.exec(t, "CREATE TABLE wm AS SELECT g FROM generate_series(1, 2000) g")
	e.prepared(t)
	e.srv.Fault = func(point string) error {
		if point == "before:starting" {
			return errors.New("crash")
		}
		return nil
	}
	if _, err := e.srv.WalMove(context.Background(), e.req(wire.WalMovePrepare)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.srv.WalMove(context.Background(), e.req(wire.WalMoveRun)); err != nil {
		t.Fatal(err)
	}
	_ = e.waitEnded(t)
	// the fault point before:starting is hit with the state already written as starting: the point of no return is passed
	e.srv.Fault = nil
	st, ok, _ := e.m.MoveState(1)
	if !ok || !st.Phase.PastNoReturn() {
		t.Fatalf("state %+v", st)
	}
	rec := e.srv.RecoverAll(context.Background())
	if len(rec) != 1 || rec[0].Outcome != walmove.Finished {
		t.Fatalf("recovered: %+v", rec)
	}
	if err := e.m.Start(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t); n != 2000 {
		t.Fatalf("%d rows", n)
	}
	data, _ := e.m.DataDir(1)
	if tgt, err := os.Readlink(filepath.Join(data, "pg_wal")); err != nil || tgt != filepath.Join(e.root, "1", "pg_wal") {
		t.Fatalf("the new directory was not kept: %q %v", tgt, err)
	}
	if ents, _ := filepath.Glob(filepath.Join(data, "pg_wal.kingres-moved-*")); len(ents) != 0 {
		t.Fatalf("the old directory is left: %v", ents)
	}
}

func TestAMoveIsRefusedForALinkThatThisServiceDidNotMake(t *testing.T) {
	e := newEnv(t)
	if err := e.m.Stop(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	data, _ := e.m.DataDir(1)
	other := filepath.Join(filepath.Dir(e.root), "other-wal")
	if err := os.Rename(filepath.Join(data, "pg_wal"), other); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(data, "pg_wal")); err != nil {
		t.Fatal(err)
	}
	e.prepared(t)
	_, err := e.srv.WalMove(context.Background(), e.req(wire.WalMovePrepare))
	var we *walserver.Error
	if !errors.As(err, &we) || we.Code() != "wal_link_unknown" {
		t.Fatalf("err = %v", err)
	}
	if _, ok, _ := e.m.MoveState(1); ok {
		t.Fatal("a state file was made for a link that is not ours")
	}
	if ents, _ := os.ReadDir(e.root); len(ents) > 1 {
		t.Fatalf("something was made below the root: %v", ents)
	}
}

func TestACheckAndAPreparationWriteTheRootMarkerOnce(t *testing.T) {
	e := newEnv(t)
	r := e.srv.WalCheck(context.Background(), wire.WalCheckRequest{Directory: "/mnt/other"})
	if r.OK || len(r.Reasons) == 0 || r.Reasons[0].Code != walcheck.OutsideWalRoot {
		t.Fatalf("a path outside the root: %+v", r)
	}
	// the Local of this test works on the fixed path of walcheck.Root only for the path comparison; the marker is written below the scratch root
	p := e.srv.Local
	p.Write = func(path string, data []byte) error {
		return os.WriteFile(filepath.Join(e.root, filepath.Base(path)), data, 0o600)
	}
	e.srv.Local = p
	if _, err := e.srv.WalPrepare(context.Background(), wire.WalPrepareRequest{Directory: walcheck.Root, ClusterID: "c1", ServerID: "s1"}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(e.root, walcheck.RootMarker))
	if err != nil || string(b) != walcheck.MarkerText("c1", "s1") {
		t.Fatalf("root marker: %q %v", b, err)
	}
}

// The checks of the phase started: a check that fails is a warning, not a rollback. The instance runs on the new directory, the old one is kept until
// somebody has looked, and the resume finishes the cleanup.
func TestAFailedCheckAfterTheStartPausesTheMoveWithTheInstanceRunning(t *testing.T) {
	e := newEnv(t)
	e.exec(t, "CREATE TABLE wm AS SELECT g FROM generate_series(1, 1500) g")
	e.prepared(t)
	good := e.srv.Conn
	var calls int
	e.srv.Conn = func(ctx context.Context, id int) (*pgx.Conn, error) {
		calls++
		return nil, errors.New("connection refused by the test")
	}
	if _, err := e.srv.WalMove(context.Background(), e.req(wire.WalMovePrepare)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.srv.WalMove(context.Background(), e.req(wire.WalMoveRun)); err != nil {
		t.Fatal(err)
	}
	r := e.waitEnded(t)
	if r.State != "paused" || r.Pause != walmove.PauseStartedWithWarning || r.Warning == "" || !r.Passed {
		t.Fatalf("status %+v", r)
	}
	if calls == 0 {
		t.Fatal("the check was not made")
	}
	if up, _ := e.m.Running(context.Background(), 1); !up {
		t.Fatal("the instance does not run")
	}
	data, _ := e.m.DataDir(1)
	if ents, _ := filepath.Glob(filepath.Join(data, "pg_wal.kingres-moved-*")); len(ents) != 1 {
		t.Fatalf("the old directory must wait for the resume: %v", ents)
	}
	// While the old directory is kept, a base backup from this instance is refused (the agent asks the primary this question).
	if n := e.queryInt(t, standby.MovingSourceSQL); n != 1 {
		t.Fatalf("the primary does not show the old pg_wal: %d", n)
	}
	e.srv.Conn = good
	if _, err := e.srv.WalMove(context.Background(), e.req(wire.WalMoveResume)); err != nil {
		t.Fatal(err)
	}
	if r := e.waitEnded(t); r.State != "idle" {
		t.Fatalf("after the resume: %+v", r)
	}
	if ents, _ := filepath.Glob(filepath.Join(data, "pg_wal.kingres-moved-*")); len(ents) != 0 {
		t.Fatalf("the old directory is left after the resume: %v", ents)
	}
	if n := e.count(t); n != 1500 {
		t.Fatalf("%d rows", n)
	}
	if n := e.queryInt(t, standby.MovingSourceSQL); n != 0 {
		t.Fatalf("the primary still shows an old pg_wal after the cleanup: %d", n)
	}
}

func (e *env) queryInt(t *testing.T, sql string) int {
	t.Helper()
	c, err := pgx.Connect(context.Background(), e.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(context.Background()) }()
	var n int
	if err := c.QueryRow(context.Background(), sql).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// An instance under a move is known to the manager as such until the move has ended (the agents skip it), and not after.
func TestAnInstanceIsUnderAMoveUntilItHasEnded(t *testing.T) {
	e := newEnv(t)
	e.prepared(t)
	if e.m.UnderMove(1) {
		t.Fatal("an instance with no move is under a move")
	}
	if _, err := e.srv.WalMove(context.Background(), e.req(wire.WalMovePrepare)); err != nil {
		t.Fatal(err)
	}
	if !e.m.UnderMove(1) {
		t.Fatal("a prepared move is a move")
	}
	if r, err := e.srv.WalMove(context.Background(), e.req(wire.WalMoveRollback)); err != nil || r.Ended != string(walmove.RolledBack) {
		t.Fatalf("rollback: %+v %v", r, err)
	}
	if e.m.UnderMove(1) {
		t.Fatal("an instance whose move was rolled back is still under a move")
	}
}

// The rollback asked while the copy runs (the slot of the standby is at risk): the run stops, the local recovery puts the instance back, nothing is lost.
func TestARollbackAskedWhileTheMoveRunsStopsItBeforeThePointOfNoReturn(t *testing.T) {
	e := newEnv(t)
	e.exec(t, "CREATE TABLE wm AS SELECT g FROM generate_series(1, 2500) g")
	e.prepared(t)
	reached, gate := make(chan struct{}), make(chan struct{})
	e.srv.Fault = func(point string) error {
		if point == "before:copying" {
			close(reached)
			<-gate
		}
		return nil
	}
	if _, err := e.srv.WalMove(context.Background(), e.req(wire.WalMovePrepare)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.srv.WalMove(context.Background(), e.req(wire.WalMoveRun)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reached:
	case <-time.After(2 * time.Minute):
		t.Fatal("the move did not reach the copy")
	}
	type ans struct {
		r   wire.WalMoveResponse
		err error
	}
	done := make(chan ans, 1)
	go func() {
		r, err := e.srv.WalMove(context.Background(), e.req(wire.WalMoveRollback))
		done <- ans{r, err}
	}()
	time.Sleep(500 * time.Millisecond)
	close(gate)
	a := <-done
	if a.err != nil || a.r.Ended != string(walmove.RolledBack) {
		t.Fatalf("rollback: %+v %v", a.r, a.err)
	}
	if err := e.m.Start(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t); n != 2500 {
		t.Fatalf("%d rows after the rollback", n)
	}
	data, _ := e.m.DataDir(1)
	if fi, err := os.Lstat(filepath.Join(data, "pg_wal")); err != nil || !fi.IsDir() {
		t.Fatalf("pg_wal is not the original directory: %v %v", fi, err)
	}
}
