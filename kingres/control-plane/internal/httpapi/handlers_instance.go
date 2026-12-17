// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The operations on this server's instance and settings (README "Starting and
// stopping the instance", "Local settings"). They are local: never forwarded.

const (
	opStartInstance = "startThisServerInstance"
	opLogin         = "login"
	opGetSession    = "getSession"
	opListInstances = "listThisServerInstances"
	// fallbackInstanceID is the instance id used when the catalog cannot say
	// (the system database is down and nothing was learned yet): the id of the
	// first instance of a server.
	fallbackInstanceID = 1
	// DefaultStaleRolesMaxAge bounds how old the last successful role check may
	// be when startThisServerInstance is authorized from memory.
	DefaultStaleRolesMaxAge = time.Hour
)

// worksWhileStopped are the authenticated operations that still work while the
// instance that hosts the system database is stopped: they need nothing from
// PostgreSQL but the roles of the session, which come from the last successful
// check (sessionRoles). A reloaded panel needs them to learn its CSRF token and
// which instance to start. Nothing else is added without a reason (CP2-19).
var worksWhileStopped = map[string]bool{opStartInstance: true, opGetSession: true, opListInstances: true}

// instanceState is the part of the Server that belongs to these operations.
type instanceState struct {
	// id is the catalog id of this server's instance, learned while the catalog
	// could be read (it is needed while the system database is down).
	id atomic.Int32
	// last is the instance list of the last successful read of the catalog; while
	// the system database is stopped it is what listThisServerInstances answers
	// (with the state of the instance taken from the instance manager).
	last atomic.Pointer[[]api.Instance]
}

func (s *Server) instanceHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"startThisServerInstance":  s.startThisServerInstance,
		"stopThisServerInstance":   s.stopThisServerInstance,
		"getThisServerSettings":    s.getThisServerSettings,
		"updateThisServerSettings": s.updateThisServerSettings,
	}
}

// instancesFromMemory answers the instance list while the system database is
// stopped: the list of the last successful read with the state of the process
// as the instance manager knows it, and no measurements. When this process never
// read it there is nothing to say and the documented 503 is the answer.
func (s *Server) instancesFromMemory(r *http.Request) ([]api.Instance, error) {
	last := s.inst.last.Load()
	if last == nil {
		return nil, s.stoppedProblem()
	}
	state, err := s.deps.Ops.InstanceState(r.Context())
	if err != nil {
		return nil, s.stoppedProblem()
	}
	out := make([]api.Instance, len(*last))
	for i, in := range *last {
		in.State, in.SizeBytes, in.ReplicationLagBytes, in.ReplicationLagSeconds = state, nil, nil, nil
		out[i] = in
	}
	return out, nil
}

// localInstanceID resolves the id of this server's instance: from the catalog
// while it can be read (and remembered), else the remembered one.
func (s *Server) localInstanceID(ctx context.Context) int32 {
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if sid, err := s.deps.Store.LocalServerID(cctx); err == nil {
		if srv, err := s.deps.Store.Server(cctx, sid); err == nil && len(srv.Instances) > 0 {
			s.inst.id.Store(srv.Instances[0].ID)
			return srv.Instances[0].ID
		}
	}
	if id := s.inst.id.Load(); id != 0 {
		return id
	}
	return fallbackInstanceID
}

// instanceRef is the instance a start, stop or restart acts on.
type instanceRef struct {
	// id is the catalog id, as a task subject.
	id string
	// other is true for an instance of this server that is not the first one and does not host the system database: the operation then acts on its directory alone
	// (ops.RunOne), and dir is that directory.
	other bool
	dir   int
}

// instanceTarget validates the {instanceId} of the path and checks that it is an
// instance of this server (404 otherwise). The first instance of the server is the
// one the older operations act on (every primary of the server, and the state of
// the system database); another instance of the server is addressed alone.
func (s *Server) instanceTarget(r *http.Request) (instanceRef, error) {
	pp := newParams(r)
	id := pp.pathInt32("instanceId")
	if p := pp.err(); p != nil {
		return instanceRef{}, p
	}
	if id == s.localInstanceID(r.Context()) {
		return instanceRef{id: ops.InstanceIDString(id)}, nil
	}
	if o, err := s.needOps(); err == nil {
		if items, lerr := s.localInstances(r); lerr == nil {
			for _, in := range items {
				if in.ID != id {
					continue
				}
				if t, ok := o.LocalTargetOfPort(in.Port); ok && t.Alone {
					return instanceRef{id: ops.InstanceIDString(id), other: true, dir: t.Dir}, nil
				}
			}
		}
	}
	return instanceRef{}, problem.New(problem.NotFound, "Instance "+r.PathValue("instanceId")+" does not run on this server.")
}

// forceOf reads the optional body {force} of stop and restart.
func (s *Server) forceOf(w http.ResponseWriter, r *http.Request) (bool, error) {
	if r.Body == nil || r.Body == http.NoBody {
		return false, nil
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return false, problem.New(problem.BadRequest, "The request body could not be read.")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return false, nil
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	var req api.InstanceActionRequest
	if err := s.body(w, r, &req); err != nil {
		return false, err
	}
	return req.Force, nil
}

// checkReplicas refuses (409 no_replica_available) to take down the only
// up-to-date copy of a shard group while replicas exist that are not caught up.
// force overrides this and only this. A topology that cannot be read does not
// block (the instance is local and the operator asked for it).
func (s *Server) checkReplicas(r *http.Request, id string, force bool) error {
	if force {
		return nil
	}
	topo, err := s.deps.Store.ReplicationTopology(r.Context())
	if err != nil {
		s.log.Warn("reading the topology before an instance operation", "request_id", stateOf(r).id, "error", err)
		return nil
	}
	n, _ := strconv.ParseInt(id, 10, 32)
	if ops.SoleUpToDateCopy(topo, int32(n)) {
		return problem.New(problem.NoReplicaAvailable,
			"This instance is the only up-to-date copy of a shard group and replicas exist that are not caught up. Use force to proceed.")
	}
	return nil
}

func (s *Server) stopThisServerInstance(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	ref, err := s.instanceTarget(r)
	if err != nil {
		return err
	}
	id := ref.id
	force, err := s.forceOf(w, r)
	if err != nil {
		return err
	}
	if ref.other {
		return s.runOneInstance(c, w, r, o, ops.OtherStop, ref, force)
	}
	// The state conflicts come before the replica check: a stopped instance is
	// stopped whatever its replicas are.
	if st, serr := o.InstanceState(r.Context()); serr == nil && (st == ops.StateStopped || st == ops.StateStopping) {
		return problem.New(problem.InstanceAlreadyStopped, "The instance is already stopped (or being stopped).")
	}
	if err := s.checkReplicas(r, id, force); err != nil {
		return err
	}
	t, err := o.StopInstance(r.Context(), id, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	s.accepted(w, r, t)
	return nil
}

func (s *Server) startThisServerInstance(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	ref, err := s.instanceTarget(r)
	if err != nil {
		return err
	}
	if ref.other {
		return s.runOneInstance(c, w, r, o, ops.OtherStart, ref, false)
	}
	id := ref.id
	t, err := o.StartInstance(r.Context(), id, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	s.accepted(w, r, t)
	return nil
}

func (s *Server) getThisServerSettings(_ *call, w http.ResponseWriter, r *http.Request) error {
	if s.deps.LocalSettings == nil {
		return problem.New(problem.UnsupportedOp, "This server is not configured to manage a PostgreSQL instance (pg-bin-dir).")
	}
	out, err := s.deps.LocalSettings.Get()
	if err != nil {
		s.log.Error("reading the local settings", "request_id", stateOf(r).id, "error", err)
		return problem.New(problem.InternalError, "The local settings could not be read.")
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) updateThisServerSettings(c *call, w http.ResponseWriter, r *http.Request) error {
	if s.deps.LocalSettings == nil {
		return problem.New(problem.UnsupportedOp, "This server is not configured to manage a PostgreSQL instance (pg-bin-dir).")
	}
	if p := requireJSON(r); p != nil {
		return p
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.deps.MaxBodyBytes))
	if err != nil {
		return problem.New(problem.BadRequest, "The request body could not be read.")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return problem.New(problem.BadRequest, "The request body is empty.")
	}
	out, err := s.deps.LocalSettings.Update(r.Context(), raw)
	if err != nil {
		var p *problem.Problem
		if errors.As(err, &p) {
			return p
		}
		s.log.Error("changing the local settings", "request_id", stateOf(r).id, "error", err)
		return problem.New(problem.InternalError, "The local settings could not be changed.")
	}
	c.details = map[string]any{"restartRequired": out.RestartRequired}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

// gateStoppedInstance answers 503 system_database_stopped for every
// authenticated operation (and login) except startThisServerInstance while the
// local instance was stopped on purpose. Health, readiness and the node state
// are not gated; neither are the setup operations.
func (s *Server) gateStoppedInstance(op contract.Operation) *problem.Problem {
	if s.deps.Ops == nil || op.Tag == contract.TagHealth || op.Tag == contract.TagSetup || worksWhileStopped[op.ID] {
		return nil
	}
	if op.ID != opLogin && !op.Accepts(contract.SchemeSessionCookie) && !op.Accepts(contract.SchemeBearer) {
		return nil
	}
	if !s.deps.Ops.LocalInstanceDown() {
		return nil
	}
	return s.stoppedProblem()
}

// stoppedProblem is the documented answer while the local instance is stopped,
// being stopped or restarted.
func (s *Server) stoppedProblem() *problem.Problem {
	id := s.inst.id.Load()
	if id == 0 {
		id = fallbackInstanceID
	}
	return problem.New(problem.SystemDatabaseStopped,
		"The instance that hosts the system database is stopped. Start it with POST /api/v1/this-server/instances/"+itoa64(int64(id))+"/start.").
		WithRetryAfter(10)
}

// sessionRoles is currentRoles for the guard, with one exception: when the
// roles cannot be asked of PostgreSQL because the local instance is stopped,
// the operations of worksWhileStopped are authorized from the cluster roles of
// the last successful check, if that is not older than the bound. A role that
// was changed (Revalidator.Changed forgets the check and ends the sessions), was
// refused by a check or was never checked by this process gets nothing. Every
// other operation fails closed as before (CP-02).
func (s *Server) sessionRoles(c *call, r *http.Request, sess auth.Session) ([]string, *problem.Problem) {
	roles, perr := s.currentRolesFor(r, sess.Username, c.op.ID, sess.ClusterRoles, c.op.Role)
	if perr == nil || !worksWhileStopped[c.op.ID] || perr.Status != http.StatusServiceUnavailable ||
		s.deps.Ops == nil || !s.deps.Ops.StartMayUseStaleRoles(r.Context()) {
		return roles, perr
	}
	maxAge := s.deps.StaleRolesMaxAge
	if maxAge <= 0 {
		maxAge = DefaultStaleRolesMaxAge
	}
	if last, ok := s.reval.LastGood(sess.Username, maxAge); ok {
		return last, nil
	}
	// No successful check since the process started: the roles from sign-in are
	// not used, a refusal is safer than a role that may have changed since (CP2-19).
	if s.deps.Ops.LocalInstanceDown() {
		return nil, problem.New(problem.SystemDatabaseStopped,
			"The instance is stopped and this session has no recent successful role check; start the instance on the machine.")
	}
	return nil, perr
}

// runOneInstance is the stop, start or restart of an instance of this server that is not the first one: the replica check of a stop and a restart comes first (force
// overrides it), the state conflicts and the task are the business of ops.RunOne.
func (s *Server) runOneInstance(c *call, w http.ResponseWriter, r *http.Request, o *ops.Ops, op ops.OtherOp, ref instanceRef, force bool) error {
	if op != ops.OtherStart {
		if up, err := o.InstanceRunning(r.Context(), ref.dir); err == nil && up {
			if err := s.checkReplicas(r, ref.id, force); err != nil {
				return err
			}
		}
	}
	t, err := o.RunOne(r.Context(), op, ref.id, ref.dir, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	s.accepted(w, r, t)
	return nil
}
