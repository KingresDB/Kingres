// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package walserver is the server side of the internal calls of the WAL root (phase 20, design sections 8 and 17): the checks of the root on this
// machine, and the phases of the move of the WAL of one of its instances. It owns nothing the move decides: the state file and its phases are
// internal/walmove, the files and the stop of an instance are internal/instance, the roles and the switches are the leader's.
package walserver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walmove"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// Error is a refusal with the code the leader turns into the words of the task or of the problem.
type Error struct {
	Reason string
	Msg    string
}

func (e *Error) Error() string { return e.Msg }

// Code is the code of the refusal (wal_link_unknown, wal_device_too_small, wal_move_in_progress, ...).
func (e *Error) Code() string { return e.Reason }

func refuse(code, format string, a ...any) error {
	return &Error{Reason: code, Msg: fmt.Sprintf(format, a...)}
}

// Server answers the calls of the WAL root.
type Server struct {
	Local walcheck.Local
	// Manager is the manager of the instances of this server (nil: the server has none).
	Manager func() *instance.Manager
	// ServerID is the id this server has in the cluster.
	ServerID string
	Log      *slog.Logger
	// Fault is called at the points of the move and of the recovery (tests).
	Fault walmove.Fault
	// Now is the clock (tests).
	Now func() time.Time
	// Root replaces the fixed WAL root (tests only); it must be the root of the manager too.
	Root string
	// Conn opens a service connection to the instance with this directory id (the checks of the phase started); nil: the checks are not made.
	Conn func(ctx context.Context, id int) (*pgx.Conn, error)
	// VerifyWait is how long the checks of the phase started wait for connections and for a standby to stream (default 2 minutes).
	VerifyWait time.Duration

	mu   sync.Mutex
	runs map[int]*run
}

type run struct {
	done   chan struct{}
	err    error
	task   int64
	cancel context.CancelFunc
}

func (s *Server) root() string {
	if s.Root != "" {
		return s.Root
	}
	return walcheck.Root
}

func (s *Server) mgr() *instance.Manager {
	if s.Manager == nil {
		return nil
	}
	return s.Manager()
}

func (s *Server) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.New(slog.DiscardHandler)
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// WalCheck is POST /wal/check.
func (s *Server) WalCheck(_ context.Context, req wire.WalCheckRequest) wire.WalCheckResponse {
	r := s.Local.Check(walcheck.Options{Path: req.Directory, ClusterID: req.ClusterID, ServerID: req.ServerID, NeedBytes: req.NeededBytes})
	return walcheck.ResponseOf(r, req.NeededBytes)
}

// WalPrepare is POST /wal/prepare: the checks again on this server's own handle and the root marker.
func (s *Server) WalPrepare(_ context.Context, req wire.WalPrepareRequest) (wire.WalPrepareResponse, error) {
	r, err := s.Local.Prepare(walcheck.Options{Path: req.Directory, ClusterID: req.ClusterID, ServerID: req.ServerID, NeedBytes: req.NeededBytes})
	out := wire.WalPrepareResponse{WalCheckResponse: walcheck.ResponseOf(r, req.NeededBytes)}
	if err != nil {
		return out, err
	}
	if out.OK {
		out.RootMarker = walcheck.MarkerText(req.ClusterID, req.ServerID)
	}
	return out, nil
}

// Expect is the reader of the expected token of an instance under a move (instance.SetWalMoveHook): while a state file exists it is the token of the
// target for a link into the target, and the previous token for a link into the source (a rollback).
func (s *Server) Expect(id int, linkTarget string) (string, bool) {
	m := s.mgr()
	if m == nil {
		return "", false
	}
	st, ok, err := m.MoveState(id)
	if err != nil || !ok {
		return "", false
	}
	switch filepath.Clean(linkTarget) {
	case filepath.Join(st.Target, "pg_wal"):
		return st.Token, true
	case filepath.Clean(st.Source):
		return st.PreviousToken, true
	}
	return "", false
}

// host is the instance as the move sees it.
type host struct {
	s  *Server
	m  *instance.Manager
	id int
	st walmove.State
}

func (h *host) ctx(ctx context.Context) context.Context { return instance.WithMoveStep(ctx) }

func (h *host) Stop(ctx context.Context) error {
	wait := time.Duration(h.st.StopWaitMinutes) * time.Minute
	if wait <= 0 {
		wait = 30 * time.Minute
	}
	err := h.m.StopForMove(h.ctx(ctx), h.id, wait)
	if errors.Is(err, instance.ErrStopWaitExceeded) {
		return fmt.Errorf("%w: %v", walmove.ErrStopWaitExceeded, err)
	}
	return err
}

// Verify is the check of the phase started (design section 17): the instance reports its own data directory, the WAL directory lists files, and a standby
// streams again. Everything it finds wrong is returned as one sentence; the move never rolls back for it. Being back in the synchronous set is for the
// leader to see (the primary names the standbys), and the streaming of the standbys of a primary is not checked here: a primary that is moved has no ready
// standby, or is a promoted standby of its own group.
func (h *host) Verify(ctx context.Context) string {
	if h.s.Conn == nil {
		return ""
	}
	wait := h.s.VerifyWait
	if wait <= 0 {
		wait = 2 * time.Minute
	}
	deadline := time.Now().Add(wait)
	var c *pgx.Conn
	var err error
	for {
		if c, err = h.s.Conn(ctx, h.id); err == nil {
			break
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return fmt.Sprintf("the instance does not accept connections after the move (%v)", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var dd string
	if err := c.QueryRow(ctx, `SHOW data_directory`).Scan(&dd); err != nil {
		return fmt.Sprintf("the data directory of the instance cannot be read (%v)", err)
	}
	want, _ := h.m.DataDir(h.id)
	if !sameDir(dd, want) {
		return fmt.Sprintf("the instance reports the data directory %s, not %s", dd, want)
	}
	var files int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_ls_waldir()`).Scan(&files); err != nil {
		return fmt.Sprintf("the WAL directory of the instance cannot be listed (%v)", err)
	}
	if files == 0 {
		return "the WAL directory of the instance lists no file"
	}
	var standby bool
	if err := c.QueryRow(ctx, `SELECT pg_catalog.pg_is_in_recovery()`).Scan(&standby); err != nil || !standby {
		return ""
	}
	for {
		var status string
		_ = c.QueryRow(ctx, `SELECT coalesce((SELECT status FROM pg_catalog.pg_stat_wal_receiver LIMIT 1), '')`).Scan(&status)
		if status == "streaming" {
			return ""
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return fmt.Sprintf("the standby does not stream after the move (receiver state %q)", status)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func sameDir(a, b string) bool {
	if ra, err := filepath.EvalSymlinks(a); err == nil {
		a = ra
	}
	if rb, err := filepath.EvalSymlinks(b); err == nil {
		b = rb
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func (h *host) Running() bool {
	up, err := h.m.Running(context.Background(), h.id)
	return up || err != nil // an instance that cannot be asked is treated as running
}

func (h *host) Control() (walmove.Control, error) {
	cd, err := h.m.ControlData(context.Background(), h.id)
	if err != nil {
		return walmove.Control{}, err
	}
	return walmove.Control{Checkpoint: cd["Latest checkpoint location"], State: cd["Database cluster state"], LSN: cd["Latest checkpoint location"]}, nil
}

func (h *host) Start(ctx context.Context) error { return h.m.Start(h.ctx(ctx), h.id) }

func (h *host) SetWalRoot(root, token string) error {
	if err := h.m.SetWalPlacement(h.id, root, token); err != nil {
		return err
	}
	if root != "" {
		return h.m.SetWalCluster(h.id, h.st.Cluster, h.st.Server)
	}
	return nil
}

// WalMove is POST /wal/move.
func (s *Server) WalMove(ctx context.Context, req wire.WalMoveRequest) (wire.WalMoveResponse, error) {
	m := s.mgr()
	if m == nil {
		return wire.WalMoveResponse{}, refuse("not_available", "this server has no managed instance")
	}
	if !m.Exists(req.InstanceID) {
		return wire.WalMoveResponse{}, refuse("instance_unknown", "instance %d is not an instance of this server", req.InstanceID)
	}
	switch req.Phase {
	case wire.WalMovePrepare:
		return s.prepare(ctx, m, req)
	case wire.WalMoveRun, wire.WalMoveResume:
		return s.start(m, req)
	case wire.WalMoveStatus:
		return s.status(m, req.InstanceID)
	case wire.WalMoveRollback:
		return s.rollback(m, req.InstanceID)
	case wire.WalMoveInspect:
		return s.inspect(m, req.InstanceID)
	case wire.WalMoveProbe:
		return s.probe()
	}
	return wire.WalMoveResponse{}, refuse("invalid_phase", "the phase %q is not known", req.Phase)
}

// probeBytes is the size of the test file of the copy rate. It is small enough not to disturb a running server and large enough to show the device.
const probeBytes = 64 << 20

// probe measures how fast the root takes data: a test file is written, synced and removed. The rate is an estimate for the slot rule (M29), not a
// promise: the real copy reads a file that the page cache may hold, and writes the same way.
func (s *Server) probe() (wire.WalMoveResponse, error) {
	// The file has its own name (walcheck.ProbePrefix and a random suffix) and is made with O_EXCL: two probes never share a file, a check of the root does
	// not count it as content, and one that a kill left is removed by the next write probe of a check.
	var rnd [6]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return wire.WalMoveResponse{}, err
	}
	path := filepath.Join(s.root(), walcheck.ProbePrefix+".rate."+hex.EncodeToString(rnd[:]))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // a name of its own below the root
	if err != nil {
		return wire.WalMoveResponse{}, refuse("wal_root_unusable", "the WAL root cannot be written: %v", err)
	}
	defer func() { _ = os.Remove(path) }()
	buf := make([]byte, 1<<20)
	start := time.Now()
	for i := 0; i < probeBytes/len(buf); i++ {
		if _, err := f.Write(buf); err != nil {
			_ = f.Close()
			return wire.WalMoveResponse{}, refuse("wal_root_unusable", "the WAL root cannot be written: %v", err)
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return wire.WalMoveResponse{}, refuse("wal_root_unusable", "the WAL root cannot be synced: %v", err)
	}
	_ = f.Close()
	el := time.Since(start).Seconds()
	if el < 0.001 {
		el = 0.001
	}
	return wire.WalMoveResponse{Phase: "probe", State: "idle", CopyRate: int64(float64(probeBytes) / el)}, nil
}

func dirSize(root string) (int64, error) {
	var n int64
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n, err
}

func (s *Server) prepare(_ context.Context, m *instance.Manager, req wire.WalMoveRequest) (wire.WalMoveResponse, error) {
	if req.Directory != s.root() {
		return wire.WalMoveResponse{}, refuse("outside_wal_root", "only %s is accepted", s.root())
	}
	id := req.InstanceID
	p, err := m.MovePaths(id)
	if err != nil {
		return wire.WalMoveResponse{}, err
	}
	if st, ok, err := walmove.Load(p); err != nil {
		return wire.WalMoveResponse{}, refuse("wal_move_in_progress", "the state file of the move of instance %d cannot be read: %v", id, err)
	} else if ok {
		if st.Task == req.TaskID {
			if st.Ended != "" {
				return respond(st, "ended", st.Ended), nil
			}
			return respond(st, "idle", ""), nil // a prepare that is asked again
		}
		if st.Ended == "" && st.Phase != walmove.Done {
			return wire.WalMoveResponse{}, refuse("wal_move_in_progress", "instance %d is under another move", id)
		}
		// The record of a move that has ended (a rollback or a finish of the local recovery keeps the state file with its outcome) is no obstacle: the
		// new task starts from what the files are now, and the state it saves below replaces the record. Refusing it made a rolled-back instance impossible
		// to move again.
	}
	cur, err := m.Settings(id)
	if err != nil {
		return wire.WalMoveResponse{}, err
	}
	if cur.WantsWal() {
		return wire.WalMoveResponse{Phase: string(walmove.Done), State: "ended", Ended: "alreadyBelowRoot", Detail: "The WAL of this instance is already below the root."}, nil
	}
	data, _ := m.DataDir(id)
	pgwal := filepath.Join(data, "pg_wal")
	fi, err := os.Lstat(pgwal)
	switch {
	case err != nil:
		return wire.WalMoveResponse{}, refuse("wal_link_unknown", "pg_wal of instance %d cannot be read: %v", id, err)
	case fi.Mode()&os.ModeSymlink != 0:
		return wire.WalMoveResponse{}, refuse("wal_link_unknown", "pg_wal of instance %d is a link that this service did not make; move it back by the procedure of PostgreSQL first", id)
	case !fi.IsDir():
		return wire.WalMoveResponse{}, refuse("wal_link_unknown", "pg_wal of instance %d is not a directory", id)
	}
	size, err := dirSize(pgwal)
	if err != nil {
		return wire.WalMoveResponse{}, err
	}
	if facts, ok, ferr := s.Local.Host.Open(s.root()); ferr == nil && ok && facts.FreeBytes < size+size/4 {
		return wire.WalMoveResponse{}, refuse(walcheck.WalDeviceTooSmall, "the WAL root has %d bytes free and the move needs 1.25 times the %d bytes of pg_wal", facts.FreeBytes, size)
	}
	target, token, err := m.PrepareWalTarget(id, req.ClusterID, req.ServerID)
	if err != nil {
		return wire.WalMoveResponse{}, wrapWal(err)
	}
	st := walmove.State{Task: req.TaskID, Cluster: req.ClusterID, Server: req.ServerID, Instance: id, Phase: walmove.Prepared, Source: pgwal, Target: target,
		Token: token, PreviousToken: cur.WalToken, PreviousRoot: cur.WalRoot, OrphanMinutes: req.OrphanMinutes, StopWaitMinutes: req.StopWaitMinutes}
	if err := walmove.Save(p, st); err != nil {
		return wire.WalMoveResponse{}, err
	}
	return respond(st, "idle", ""), nil
}

func wrapWal(err error) error {
	if errors.Is(err, instance.ErrWalDirectoryUnrecognised) {
		return refuse("wal_directory_unrecognised", "%v", err)
	}
	return err
}

func respond(st walmove.State, state, detail string) wire.WalMoveResponse {
	return wire.WalMoveResponse{Phase: string(st.Phase), State: state, Detail: detail, Ended: st.Ended, Passed: st.Phase.PastNoReturn(), Pause: st.PauseReason, Warning: st.Warning}
}

// start runs the phases of the move in a goroutine of this server; the leader polls with status.
func (s *Server) start(m *instance.Manager, req wire.WalMoveRequest) (wire.WalMoveResponse, error) {
	id := req.InstanceID
	s.mu.Lock()
	if r, ok := s.runs[id]; ok {
		select {
		case <-r.done:
		default:
			s.mu.Unlock()
			return s.status(m, id)
		}
	}
	p, err := m.MovePaths(id)
	if err != nil {
		s.mu.Unlock()
		return wire.WalMoveResponse{}, err
	}
	st, ok, err := walmove.Load(p)
	if err != nil || !ok {
		s.mu.Unlock()
		if err == nil {
			err = refuse("wal_move_unknown", "instance %d has no move to run", id)
		}
		return wire.WalMoveResponse{}, err
	}
	if st.Ended != "" {
		s.mu.Unlock()
		return respond(st, "ended", st.Ended), nil
	}
	if st.PauseReason != "" {
		st.PauseReason = ""
		_ = walmove.Save(p, st)
	}
	rctx, cancel := context.WithCancel(context.Background())
	r := &run{done: make(chan struct{}), task: st.Task, cancel: cancel}
	if s.runs == nil {
		s.runs = map[int]*run{}
	}
	s.runs[id] = r
	s.mu.Unlock()
	h := &host{s: s, m: m, id: id, st: st}
	go func() {
		defer close(r.done)
		defer cancel()
		r.err = walmove.Run(rctx, p, &st, h, s.Fault)
		if errors.Is(r.err, walmove.ErrPaused) {
			s.log().Warn("the move of the WAL is paused", "instance", id, "phase", st.Phase, "reason", st.PauseReason)
			if st.Phase.PastNoReturn() {
				s.recordPlacement(m, id, st)
			}
			return
		}
		if r.err != nil {
			s.log().Error("the move of the WAL stopped", "instance", id, "phase", st.Phase, "error", r.err)
			return
		}
		s.recordPlacement(m, id, st)
	}()
	return respond(st, "running", ""), nil
}

// recordPlacement writes where the WAL of the instance is now (the marker WalPath and the device) once the instance runs on the new directory.
func (s *Server) recordPlacement(m *instance.Manager, id int, st walmove.State) {
	if err := m.SetMarkerWalPath(id, filepath.Join(st.Target, "pg_wal")); err != nil {
		s.log().Warn("recording the WAL path of the instance", "instance", id, "error", err)
	}
	_ = m.SetWalDevice(id, s.deviceOf())
}

// deviceOf is the mount source and file system type of the root for the report.
func (s *Server) deviceOf() string {
	r := s.Local.Check(walcheck.Options{Path: s.root()})
	if r.MountSource == "" && r.FsType == "" {
		return ""
	}
	return r.MountSource + " " + r.FsType
}

func (s *Server) status(m *instance.Manager, id int) (wire.WalMoveResponse, error) {
	p, err := m.MovePaths(id)
	if err != nil {
		return wire.WalMoveResponse{}, err
	}
	s.mu.Lock()
	r := s.runs[id]
	s.mu.Unlock()
	running := false
	var runErr error
	if r != nil {
		select {
		case <-r.done:
			runErr = r.err
		default:
			running = true
		}
	}
	st, ok, lerr := walmove.Load(p)
	switch {
	case lerr != nil:
		return wire.WalMoveResponse{State: "failed", Detail: lerr.Error()}, nil
	case !ok && running:
		return wire.WalMoveResponse{Phase: string(walmove.Done), State: "running"}, nil
	case !ok:
		return wire.WalMoveResponse{Phase: string(walmove.Done), State: "idle"}, nil // no state file: nothing under a move, or the move ended
	case running:
		return respond(st, "running", ""), nil
	case st.Ended != "":
		return respond(st, "ended", st.Ended), nil
	case st.PauseReason != "" && (runErr == nil || errors.Is(runErr, walmove.ErrPaused)):
		return respond(st, "paused", st.PauseReason), nil
	case runErr != nil:
		return respond(st, "failed", runErr.Error()), nil
	}
	return respond(st, "idle", ""), nil
}

// rollback is the local recovery of one instance, asked by the leader. A move that still runs before the point of no return is asked to stop (the leader
// does so when the slot of the standby is at risk); after it, nothing is rolled back and the call is refused.
func (s *Server) rollback(m *instance.Manager, id int) (wire.WalMoveResponse, error) {
	s.mu.Lock()
	r, ok := s.runs[id]
	running := false
	if ok {
		select {
		case <-r.done:
		default:
			running = true
		}
	}
	if running {
		p, err := m.MovePaths(id)
		if err != nil {
			s.mu.Unlock()
			return wire.WalMoveResponse{}, err
		}
		if st, ok, _ := walmove.Load(p); !ok || st.Phase.PastNoReturn() {
			s.mu.Unlock()
			return wire.WalMoveResponse{}, refuse("wal_move_in_progress", "the move of instance %d still runs and has passed the point of no return", id)
		}
		r.cancel()
	}
	s.mu.Unlock()
	if running {
		select {
		case <-r.done:
		case <-time.After(2 * time.Minute):
			return wire.WalMoveResponse{}, refuse("wal_move_in_progress", "the move of instance %d did not stop", id)
		}
	}
	out, err := s.recoverOne(context.Background(), m, id)
	p, _ := m.MovePaths(id)
	st, _, _ := walmove.Load(p)
	resp := respond(st, "ended", string(out))
	resp.Ended = string(out)
	if err != nil {
		resp.State, resp.Detail = "failed", err.Error()
	}
	return resp, nil
}

// recoverOne brings the move of one instance to a safe state by itself (no leader, no task, no system database).
func (s *Server) recoverOne(ctx context.Context, m *instance.Manager, id int) (walmove.Outcome, error) {
	p, err := m.MovePaths(id)
	if err != nil {
		return walmove.NoMove, err
	}
	st, _, _ := walmove.Load(p)
	h := &host{s: s, m: m, id: id, st: st}
	out, err := walmove.Recover(p, h, s.Fault)
	if err != nil {
		s.log().Error("the local recovery of a move of the WAL needs an operator", "instance", id, "outcome", out, "error", err)
	} else if out != walmove.NoMove && out != walmove.AlreadyEnded {
		s.log().Info("the local recovery ended a move of the WAL", "instance", id, "outcome", out)
	}
	return out, err
}

// Recovered is one local recovery, for the audit event walMoveLocalRecovery.
type Recovered struct {
	Instance int
	Task     int64
	Outcome  walmove.Outcome
	Err      error
}

// RecoverAll is the local recovery that kingresd runs at its start, before it starts any instance: every wal-move.json of its instances is brought to a
// safe state by itself. A standby is started by the standby agent, a primary by the lease manager's path (the guard lets both pass once the state is ended).
func (s *Server) RecoverAll(ctx context.Context) []Recovered {
	m := s.mgr()
	if m == nil {
		return nil
	}
	var out []Recovered
	for _, id := range m.IDs() {
		st, ok, err := m.MoveState(id)
		if err == nil && !ok {
			continue
		}
		o, rerr := s.recoverOne(ctx, m, id)
		out = append(out, Recovered{Instance: id, Task: st.Task, Outcome: o, Err: rerr})
	}
	return out
}

// Sweep is the same recovery during operation: a move whose phase has ended and for which no call of the leader has come for OrphanMinutes (the age of
// the state file) is brought to a safe state, so that a move whose leader is gone does not keep an instance down. A move that runs here is never touched.
func (s *Server) Sweep(ctx context.Context) []Recovered {
	m := s.mgr()
	if m == nil {
		return nil
	}
	var out []Recovered
	for _, id := range m.IDs() {
		st, ok, err := m.MoveState(id)
		if err != nil || !ok || st.Ended != "" || st.Phase == walmove.Done {
			continue
		}
		s.mu.Lock()
		r := s.runs[id]
		busy := false
		if r != nil {
			select {
			case <-r.done:
			default:
				busy = true
			}
		}
		s.mu.Unlock()
		if busy {
			continue
		}
		p, _ := m.MovePaths(id)
		fi, err := os.Stat(filepath.Join(p.Dir, walmove.StateFile))
		minutes := st.OrphanMinutes
		if minutes <= 0 {
			minutes = 10
		}
		if err != nil || s.now().Sub(fi.ModTime()) < time.Duration(minutes)*time.Minute {
			continue
		}
		o, rerr := s.recoverOne(ctx, m, id)
		out = append(out, Recovered{Instance: id, Task: st.Task, Outcome: o, Err: rerr})
	}
	return out
}

// inspect reads the metadata of the WAL directory of one instance (no session, no file content): where pg_wal is, what it links to, its size, and whether
// the marker beside it is this instance's own.
func (s *Server) inspect(m *instance.Manager, id int) (wire.WalMoveResponse, error) {
	data, _ := m.DataDir(id)
	pgwal := filepath.Join(data, "pg_wal")
	out := wire.WalMoveResponse{Phase: "inspect", State: "idle", WalPath: pgwal}
	if tgt, err := os.Readlink(pgwal); err == nil {
		out.LinkTarget = tgt
	}
	if n, err := dirSize(pgwal); err == nil {
		out.WalBytes = &n
	}
	cur, err := m.Settings(id)
	if err != nil || !cur.WantsWal() {
		return out, nil
	}
	out.Marker = m.WalMarkerState(id, cur)
	return out, nil
}

// Idle says that no goroutine of this server moves the WAL of the instance now (the state file, if there is one, belongs to a move that is waiting for a call
// of the leader or for the local recovery).
func (s *Server) Idle(id int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.runs[id]
	if r == nil {
		return true
	}
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}
