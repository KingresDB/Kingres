// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clock"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// Reason is one reason for a refusal or a block (the shape of the contract's AtomicVisibilityReason).
type Reason = api.AtomicVisibilityReason

func reason(code, object, format string, a ...any) Reason {
	return Reason{Code: code, Object: object, Message: fmt.Sprintf(format, a...)}
}

// Config configures a Service.
type Config struct {
	// Ext is the extension (the real one, or Fake); Topology lists the nodes; Store keeps the state.
	Ext      Ext
	Topology Topology
	Store    Store
	// Clock is the clock of this server. Every wait and every age that decides something uses Mono (the wall clock is for audit only).
	Clock clock.Clock
	// Settings returns the effective settings of the feature (nil: Defaults).
	Settings func(ctx context.Context) (Settings, error)
	// StartTask starts a task of the engine (the signature of the other services: kind, subject type and id, input, actor); TaskOf returns the unfinished
	// mode task of a database. A Service without StartTask cannot change a mode.
	StartTask func(ctx context.Context, kind, subjectType, subjectID string, input any, actor string) (task.Task, error)
	TaskOf    func(ctx context.Context, db string) (id int64, running bool, err error)
	// Audit records an event that is not an operation of the REST API (the keeper's and the hook's); nil records nothing.
	Audit func(ctx context.Context, e audit.Event)
	Log   *slog.Logger
	// Sleep waits d or until ctx ends (default: a timer); tests advance a fake clock instead.
	Sleep func(ctx context.Context, d time.Duration) error
	// Poll is the pause of the wait loops (1 s); AckTimeout bounds the wait for the nodes to acknowledge a push (30 s); QuietTimeout the wait for a window
	// without an overrun before enforce (10 min); ReadyTimeout the wait for the prepared transactions older than a gap to end (5 min); NodeTimeout one call
	// to one node (10 s).
	Poll, AckTimeout, QuietTimeout, ReadyTimeout, NodeTimeout time.Duration
	// PrePromoteTimeout bounds the wait for the acknowledgements before a promotion (10 s): the failover must not wait long for a push.
	PrePromoteTimeout time.Duration
	// InstanceDB is the database in which the instance-level state (the kill switch) is read when no database has a state row (default: the system database).
	InstanceDB string
}

// Service is the control-plane side of atomic visibility.
type Service struct {
	cfg Config
	log *slog.Logger

	mu       sync.Mutex
	locks    map[string]*sync.Mutex
	gapStart map[gapKey]time.Duration // (database, gap number) -> Mono at which the gap ended on this server
	last     map[string]*sample       // database -> the latest reading of the keeper (alerts, metrics deltas)
}

// New returns a Service; it fills the defaults.
func New(cfg Config) *Service {
	if cfg.Clock == nil {
		cfg.Clock = clock.NewReal()
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Poll <= 0 {
		cfg.Poll = time.Second
	}
	if cfg.AckTimeout <= 0 {
		cfg.AckTimeout = 30 * time.Second
	}
	if cfg.QuietTimeout <= 0 {
		cfg.QuietTimeout = 10 * time.Minute
	}
	if cfg.ReadyTimeout <= 0 {
		cfg.ReadyTimeout = 5 * time.Minute
	}
	if cfg.PrePromoteTimeout <= 0 {
		cfg.PrePromoteTimeout = 10 * time.Second
	}
	if cfg.InstanceDB == "" {
		cfg.InstanceDB = "kingres_system"
	}
	if cfg.NodeTimeout <= 0 {
		cfg.NodeTimeout = 10 * time.Second
	}
	if cfg.Sleep == nil {
		cfg.Sleep = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		}
	}
	return &Service{cfg: cfg, log: cfg.Log, locks: map[string]*sync.Mutex{}, gapStart: map[gapKey]time.Duration{}, last: map[string]*sample{}}
}

func (s *Service) now() time.Duration { return s.cfg.Clock.Mono() }

func (s *Service) settings(ctx context.Context) (Settings, error) {
	if s.cfg.Settings == nil {
		return Defaults(), nil
	}
	return s.cfg.Settings(ctx)
}

func (s *Service) dbLock(db string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.locks[db]
	if !ok {
		l = new(sync.Mutex)
		s.locks[db] = l
	}
	return l
}

// codedError is the error of a task step with a code of the contract: the engine records the code and whether repeating can help.
type codedError struct {
	code      string
	msg       string
	retryable bool
}

func (e *codedError) Error() string       { return e.msg }
func (e *codedError) TaskCode() string    { return e.code }
func (e *codedError) TaskRetryable() bool { return e.retryable }

func coded(code, format string, a ...any) error {
	return &codedError{code: code, msg: fmt.Sprintf(format, a...), retryable: code == CodeNodeUnreachable || code == CodeAckTimeout || code == CodeOverrunRecent || code == CodePreparedTooOld}
}

// refusalOf turns the reasons of a refusal into the error of a step (the first reason's code, all the messages).
func refusalOf(rs []Reason) error {
	if len(rs) == 0 {
		return nil
	}
	return coded(rs[0].Code, "%s", joinMessages(rs))
}

func joinMessages(rs []Reason) string {
	parts := make([]string, 0, len(rs))
	for i, r := range rs {
		if i == 3 {
			parts = append(parts, fmt.Sprintf("and %d more", len(rs)-3))
			break
		}
		parts = append(parts, r.Message)
	}
	return strings.Join(parts, "; ")
}

// Refusal turns the reasons into the problem of a refused request (the code of the first reason, all of them in the reasons member).
func Refusal(rs []Reason) *problem.Problem {
	p := problem.New(problem.Code(rs[0].Code), joinMessages(rs))
	return p.WithReasons(rs)
}

// reading is what one node answered.
type reading struct {
	Node Node
	St   NodeStatus
	Err  error
}

func (r reading) ok() bool { return r.Err == nil }

// gather reads the status of the database from every node, in parallel, one call each with its own time limit; the readings are in node id order.
func (s *Service) gather(ctx context.Context, db string) ([]reading, error) {
	nodes, err := s.cfg.Topology.Nodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the nodes of the cluster: %w", err)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	out := make([]reading, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		out[i].Node = n
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, cancel := context.WithTimeout(ctx, s.cfg.NodeTimeout)
			defer cancel()
			out[i].St, out[i].Err = s.cfg.Ext.Status(c, n, db)
			if out[i].Err != nil {
				s.log.Warn("atomic visibility: a node did not answer", "node", n.ID, "error", out[i].Err)
			}
		}()
	}
	wg.Wait()
	return out, nil
}

func primaries(rs []reading) []reading {
	var out []reading
	for _, r := range rs {
		if r.Node.Primary {
			out = append(out, r)
		}
	}
	return out
}

// eachNode runs f on the nodes in parallel with the time limit of one call and returns the errors by node (nil entries for the ones that worked).
func (s *Service) eachNode(ctx context.Context, nodes []Node, f func(ctx context.Context, n Node) error) []error {
	errs := make([]error, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, cancel := context.WithTimeout(ctx, s.cfg.NodeTimeout)
			defer cancel()
			errs[i] = f(c, n)
		}()
	}
	wg.Wait()
	return errs
}

func (s *Service) nodes(ctx context.Context, primariesOnly bool) ([]Node, error) {
	all, err := s.cfg.Topology.Nodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the nodes of the cluster: %w", err)
	}
	var out []Node
	for _, n := range all {
		if !primariesOnly || n.Primary {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// firstErr returns an error that names the first node that failed, nil when none did. The error of the driver (a socket path, a role, a database) is logged,
// never put into the error: the text reaches reasons, task messages and the audit log that readers with a low role see (the review L2).
func (s *Service) firstErr(what string, nodes []Node, errs []error) error {
	for i, e := range errs {
		if e != nil {
			return s.failedOn(what, nodes[i], e)
		}
	}
	return nil
}

// failedOn logs the error of a call to a node and returns the error that is safe to show.
func (s *Service) failedOn(what string, n Node, err error) error {
	s.log.Warn("atomic visibility: a call to a node failed", "what", what, "node", n.ID, "error", err)
	return coded(CodeNodeUnreachable, "%s failed on %s.", what, n)
}

// commonVersion is the version that every reachable node reports, "" when they differ or none answered.
func commonVersion(rs []reading) string {
	v := ""
	for _, r := range rs {
		if !r.ok() {
			continue
		}
		if v == "" {
			v = r.St.Version
		} else if v != r.St.Version {
			return ""
		}
	}
	return v
}

// expectedHash is the settings hash every node must report when the database is in mode (its recording part) with the action: version from the nodes,
// the window from the settings.
func expectedHash(version string, mode Mode, set Settings, action Action) string {
	return SettingsHash(version, mode.Recording(), set.DtxWindow, set.Slop, set.MemberRetention, action)
}

// actionFor is the action of the stable state of a mode: rollback in enforce, count below it.
func actionFor(m Mode) Action {
	if m == ModeEnforce {
		return ActionRollback
	}
	return ActionCount
}

// baseReasons are the reasons that hold whatever the stage: a settings problem, a node that did not answer, a node without the extension at the version.
// primariesOnly is true for the changes that a standby need not take part in (a down step).
func (s *Service) baseReasons(set Settings, rs []reading, primariesOnly bool) []Reason {
	var out []Reason
	for _, p := range set.Validate() {
		out = append(out, reason(CodeSettingsDiffer, "cluster", "The setting is not valid: %s.", p.Error()))
	}
	for _, r := range rs {
		if primariesOnly && !r.Node.Primary {
			continue
		}
		obj := fmt.Sprintf("node %d", r.Node.ID)
		switch {
		case !r.ok():
			out = append(out, reason(CodeNodeUnreachable, obj, "%s did not answer.", r.Node))
		case !VersionAtLeast(r.St.Version, MinVersion):
			out = append(out, reason(CodeVersionUnsupported, obj, "%s has kingres_shard %q; atomic visibility needs %s or later on every node.", r.Node, r.St.Version, MinVersion))
		}
	}
	return out
}

// checkStage evaluates what a change of the mode of the database from the stored mode to `to` needs now (design 9.2) and returns the reasons it is refused; none
// means the request is accepted. It is the same check the status shows as "switch" and the first step of the task runs again.
func (s *Service) checkStage(ctx context.Context, db string, to Mode, scope Scope) ([]Reason, error) {
	st, err := s.cfg.Store.Get(ctx, db)
	if err != nil {
		return nil, err
	}
	set, err := s.settings(ctx)
	if err != nil {
		return nil, err
	}
	rs, err := s.gather(ctx, db)
	if err != nil {
		return nil, err
	}
	return s.stageReasons(set, st, rs, to, scope), nil
}

func (s *Service) stageReasons(set Settings, st DBState, rs []reading, to Mode, scope Scope) []Reason {
	from := st.Mode
	if !to.Valid() || !scope.Valid() {
		return []Reason{reason(CodeInvalidTransition, "cluster", "The mode %q with the scope %q is not valid.", string(to), string(scope))}
	}
	if scope == ScopeStatements && to != ModeEnforce {
		return []Reason{reason(CodeInvalidTransition, "cluster", "The scope statements is for the mode enforce only.")}
	}
	if to == from && !(to == ModeEnforce && scope != st.Scope) {
		return []Reason{reason(CodeInvalidTransition, "cluster", "The database is in the mode %q already.", string(from))}
	}
	if to.Rank() > from.Rank()+1 {
		next, _ := from.Next()
		return []Reason{reason(CodeInvalidTransition, "cluster", "Go up one stage at a time: the next stage after %q is %q.", string(from), string(next))}
	}
	up := to.Rank() > from.Rank()
	// A step that lowers the mode needs the primaries only; a standby follows with its group (the mode is a database setting) and the keeper converges the
	// instance settings of the standbys that were away.
	out := s.baseReasons(set, rs, !up)
	if len(out) > 0 {
		return out
	}
	switch {
	case from == ModeRecord && to == ModeObserve:
		eff := effective(set, rs)
		out = s.readyReasons(set, st, rs, ActionCount, eff.MemberRetention+eff.Wt())
	case from == ModeObserve && to == ModeEnforce:
		out = s.readyReasons(set, st, rs, ActionCount, 0)
	case from == ModeEnforce && to == ModeEnforce:
		out = s.readyReasons(set, st, rs, ActionRollback, 0)
	}
	return out
}

// RequestSet is the check and the start of the task of setAtomicVisibility. A refusal is a *problem.Problem with the reasons; the task checks again in its first step.
func (s *Service) RequestSet(ctx context.Context, actor, db string, req api.SetAtomicVisibilityRequest) (task.Task, error) {
	to := Mode(req.Mode)
	scope := ScopeAutocommit
	var errs []problem.FieldError
	if !to.Valid() {
		errs = append(errs, problem.FieldError{Field: "/mode", Message: "must be off, record, observe or enforce", Code: "enum"})
	}
	if req.Scope != nil {
		scope = Scope(*req.Scope)
		if !scope.Valid() {
			errs = append(errs, problem.FieldError{Field: "/scope", Message: "must be autocommit or statements", Code: "enum"})
		}
	}
	if len(errs) == 0 && scope == ScopeStatements && to != ModeEnforce {
		errs = append(errs, problem.FieldError{Field: "/scope", Message: "statements is for the mode enforce only", Code: "mismatch"})
	}
	if len(errs) > 0 {
		return task.Task{}, problem.Validation("The request is not valid.", errs...)
	}
	if s.cfg.StartTask == nil {
		return task.Task{}, problem.New(problem.UnsupportedOp, "This server cannot run tasks.")
	}
	st, err := s.cfg.Store.Get(ctx, db)
	if err != nil {
		return task.Task{}, err
	}
	// A scope that the request leaves out keeps the stored one where it is allowed to stay.
	if req.Scope == nil && to == ModeEnforce && st.Mode == ModeEnforce {
		scope = st.Scope
	}
	rs, err := s.checkStage(ctx, db, to, scope)
	if err != nil {
		return task.Task{}, err
	}
	if len(rs) > 0 {
		return task.Task{}, Refusal(rs)
	}
	t, err := s.cfg.StartTask(ctx, KindSetMode, SubjectType, db, setInput{Database: db, From: st.Mode, To: to, Scope: scope, Actor: actor}, actor)
	if errors.Is(err, task.ErrSubjectBusy) {
		return t, problem.New(problem.OperationInProgress, "A change of the atomic visibility of database \""+db+"\" is running; wait for it to end.")
	}
	return t, err
}

func (s *Service) audit(ctx context.Context, actor, action, db, outcome string, details map[string]any) {
	if s.cfg.Audit == nil {
		return
	}
	if actor == "" {
		actor = "system"
	}
	rt, rid := "database", db
	if db == "" {
		rt, rid = "cluster", "atomicVisibility"
	}
	s.cfg.Audit(ctx, audit.Event{Actor: actor, Source: "system", Action: action, ResourceType: rt, ResourceID: rid, Outcome: outcome, Details: details})
}

// Audit actions of the events that are not operations (contract 0.36.0).
const (
	AuditNotReady    = "atomicVisibilityNotReady"
	AuditReady       = "atomicVisibilityReady"
	AuditModeChanged = "atomicVisibilityModeChanged"
	AuditKillApplied = "atomicVisibilityKillApplied"
	AuditPromotion   = "atomicVisibilityPromotion"
)
