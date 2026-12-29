// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// RoleConnector is what the sign-in needs from the proxy that later opens
// connections as the signed-in role.
type RoleConnector interface {
	// Allow makes the role connectable after a successful password sign-in.
	Allow(ctx context.Context, role string) error
}

// opsHandlers are the operations of package ops.
func (s *Server) opsHandlers() map[string]handlerFunc {
	m := map[string]handlerFunc{
		"createRole":                s.createRole,
		"updateRole":                s.updateRole,
		"deleteRole":                s.deleteRole,
		"setRoleMemberships":        s.setRoleMemberships,
		"setRoleClusterRoles":       s.setRoleClusterRoles,
		"createGrant":               s.createGrant,
		"revokeGrants":              s.revokeGrants,
		"applyGrantTemplate":        s.applyGrantTemplate,
		"getNetworkAccess":          s.getNetworkAccess,
		"replaceNetworkAccess":      s.replaceNetworkAccess,
		"createDatabase":            s.createDatabase,
		"updateDatabase":            s.updateDatabase,
		"dropDatabase":              s.dropDatabase,
		"distributeTable":           s.distributeTable,
		"enableTableLedger":         s.enableTableLedger,
		"repairRestoredTableLedger": s.repairRestoredTableLedger,
		"executeQuery":              s.executeQuery,
		"cancelStatement":           s.cancelStatement,
		"cancelTask":                s.cancelTask,
		"resumeTask":                s.resumeTask,
		"restartThisServerInstance": s.restartThisServerInstance,
		"updateClusterSettings":     s.updateClusterSettings,
		"resetAutoFailoverCounter":  s.resetAutoFailoverCounter,
		"getClusterSummary":         s.getClusterSummary,
		"listLedgerDigests":         s.listLedgerDigests,
		"generateLedgerDigest":      s.generateLedgerDigest,
		"startLedgerVerification":   s.startLedgerVerification,
		"createInclusionProof":      s.createInclusionProof,
		"listLedgerVerifications":   s.listLedgerVerifications,
		"getLedgerVerification":     s.getLedgerVerification,
	}
	for id, h := range s.tableLifecycleHandlers() {
		m[id] = h
	}
	for id, h := range s.transferHandlers() {
		m[id] = h
	}
	for id, h := range s.liveInHandlers() {
		m[id] = h
	}
	for id, h := range s.liveOutHandlers() {
		m[id] = h
	}
	for id, h := range s.liveHandlers() {
		m[id] = h
	}
	for id, h := range s.cdcHandlers() {
		m[id] = h
	}
	for id, h := range s.adoptHandlers() {
		m[id] = h
	}
	return m
}

func (s *Server) needOps() (*ops.Ops, error) {
	if s.deps.Ops == nil {
		return nil, problem.New(problem.UnsupportedOp, "This server is not configured to manage a PostgreSQL instance (pg-bin-dir).")
	}
	return s.deps.Ops, nil
}

// body reads a JSON request body into dst.
func (s *Server) body(w http.ResponseWriter, r *http.Request, dst any) error {
	if p := requireJSON(r); p != nil {
		return p
	}
	if p := s.decodeJSON(w, r, dst); p != nil {
		return p
	}
	return nil
}

// bodyClosed is body for the requests the contract declares closed: a member that
// is not listed is 400 validation_failed.
func (s *Server) bodyClosed(w http.ResponseWriter, r *http.Request, dst any) error {
	if p := requireJSON(r); p != nil {
		return p
	}
	if p := s.decodeJSONMode(w, r, dst, true); p != nil {
		return p
	}
	return nil
}

// bodyWith is body or bodyClosed for a request whose contract schema lists required members: a member that is missing or null is 400 validation_failed with the member
// named, because a Go value that was never sent is the zero value, and for these requests the zero value is a valid and often destructive answer (an empty list of
// memberships, TLS not required, no retention). closed is the contract's additionalProperties: false.
func (s *Server) bodyWith(w http.ResponseWriter, r *http.Request, dst any, closed bool, required ...string) error {
	if p := requireJSON(r); p != nil {
		return p
	}
	raw, rerr := io.ReadAll(http.MaxBytesReader(w, r.Body, s.deps.MaxBodyBytes))
	if rerr != nil {
		var tooBig *http.MaxBytesError
		if errors.As(rerr, &tooBig) {
			return problem.New(problem.BadRequest, fmt.Sprintf("The request body exceeds %d bytes.", tooBig.Limit))
		}
		return problem.New(problem.BadRequest, "The request body could not be read.")
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	if p := s.decodeJSONMode(w, r, dst, closed); p != nil {
		return p
	}
	var members map[string]json.RawMessage
	_ = json.Unmarshal(raw, &members) // the decoding above has accepted raw as the document of a struct
	var errs []problem.FieldError
	for _, name := range required {
		if v, ok := members[name]; !ok || string(bytes.TrimSpace(v)) == "null" {
			errs = append(errs, problem.FieldError{Field: "/" + name, Message: "is required", Code: "required"})
		}
	}
	if len(errs) > 0 {
		return problem.Validation("The request is missing members that it must have.", errs...)
	}
	return nil
}

// uniqueItems refuses a list that the contract declares with uniqueItems when it holds a value twice; the field names the second place.
func uniqueItems(field string, items []string) error {
	seen := make(map[string]bool, len(items))
	for i, v := range items {
		if seen[v] {
			return problem.Validation("The request is invalid.", problem.FieldError{Field: field + "/" + strconv.Itoa(i), Message: "must not repeat a value", Code: "unique"})
		}
		seen[v] = true
	}
	return nil
}

func (s *Server) createRole(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	var req api.RoleCreateRequest
	if err := s.body(w, r, &req); err != nil {
		return err
	}
	if err := o.CreateRole(r.Context(), c.session.Username, req); err != nil {
		return err
	}
	role, err := s.deps.Store.Role(r.Context(), req.Name)
	if err != nil {
		return s.storeProblem(r, err, "Role does not exist.")
	}
	w.Header().Set("Location", "/api/v1/roles/"+req.Name)
	s.writeJSON(w, r, http.StatusCreated, role)
	return nil
}

func (s *Server) roleAfter(w http.ResponseWriter, r *http.Request, name string) error {
	role, err := s.deps.Store.Role(r.Context(), name)
	if err != nil {
		return s.storeProblem(r, err, "Role \""+name+"\" does not exist.")
	}
	s.writeJSON(w, r, http.StatusOK, role)
	return nil
}

func (s *Server) updateRole(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	name := pp.pathName("roleName")
	if p := pp.err(); p != nil {
		return p
	}
	var req api.RoleUpdateRequest
	if err := s.body(w, r, &req); err != nil {
		return err
	}
	if req.Password == nil && req.PasswordVerifier == nil && req.CanLogin == nil && req.CanCreateDatabase == nil && req.CanCreateRole == nil &&
		req.ConnectionLimit == nil && !req.ValidUntil.Set {
		return problem.Validation("The role update is empty.", problem.FieldError{Field: "/", Message: "at least one property is required", Code: "required"})
	}
	if err := o.UpdateRole(r.Context(), c.session.Username, name, req); err != nil {
		return err
	}
	return s.roleAfter(w, r, name)
}

func (s *Server) deleteRole(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	name := pp.pathName("roleName")
	if p := pp.err(); p != nil {
		return p
	}
	ctx, notes := ops.WithAuditNotes(r.Context())
	err = o.DeleteRole(ctx, c.session.Username, name)
	if d := notes.Details(); len(d) > 0 {
		c.addDetails(d)
	}
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) setRoleMemberships(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	name := pp.pathName("roleName")
	if p := pp.err(); p != nil {
		return p
	}
	var req api.RoleMembershipsRequest
	if err := s.bodyWith(w, r, &req, false, "memberOf"); err != nil {
		return err
	}
	if err := uniqueItems("/memberOf", req.MemberOf); err != nil {
		return err
	}
	if err := o.SetMemberships(r.Context(), c.session.Username, name, req.MemberOf); err != nil {
		return err
	}
	return s.roleAfter(w, r, name)
}

func (s *Server) setRoleClusterRoles(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	name := pp.pathName("roleName")
	if p := pp.err(); p != nil {
		return p
	}
	var req api.RoleClusterRolesRequest
	if err := s.bodyWith(w, r, &req, false, "clusterRoles"); err != nil {
		return err
	}
	if err := uniqueItems("/clusterRoles", req.ClusterRoles); err != nil {
		return err
	}
	if err := o.SetClusterRoles(r.Context(), c.session.Username, name, req.ClusterRoles); err != nil {
		return err
	}
	return s.roleAfter(w, r, name)
}

func (s *Server) createGrant(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	var req api.GrantRequest
	if err := s.body(w, r, &req); err != nil {
		return err
	}
	if err := o.Grant(r.Context(), c.session.Username, req); err != nil {
		return err
	}
	page, err := s.deps.Store.Grants(r.Context(), store.GrantFilter{Grantee: req.Grantee, Database: req.Database,
		Level: req.Level, Schema: req.Schema, Table: req.Table}, store.Page{Limit: 10})
	if err != nil {
		return s.storeProblem(r, err, "")
	}
	for _, g := range page.Items {
		if g.Grantee == req.Grantee && g.Level == req.Level {
			s.writeJSON(w, r, http.StatusOK, g)
			return nil
		}
	}
	// PostgreSQL accepted the grant but the catalog shows no entry (for
	// example the grantee already had no such privilege): an empty entry.
	var sch, tbl *string
	if req.Schema != "" {
		sch = &req.Schema
	}
	if req.Table != "" {
		tbl = &req.Table
	}
	s.writeJSON(w, r, http.StatusOK, api.Grant{Grantee: req.Grantee, Level: req.Level, Database: req.Database,
		Schema: sch, Table: tbl, Privileges: []string{}})
	return nil
}

func (s *Server) revokeGrants(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	var req api.GrantRequest
	if err := s.body(w, r, &req); err != nil {
		return err
	}
	if err := o.Revoke(r.Context(), c.session.Username, req); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) applyGrantTemplate(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	var req api.GrantTemplateRequest
	if err := s.body(w, r, &req); err != nil {
		return err
	}
	if err := o.ApplyTemplate(r.Context(), c.session.Username, req); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) getNetworkAccess(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	out, err := o.GetNetworkAccess(r.Context())
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

// accepted writes the 202 response of a started task.
func (s *Server) accepted(w http.ResponseWriter, r *http.Request, t task.Task) {
	w.Header().Set("Location", "/api/v1/tasks/"+itoa64(t.ID))
	s.writeJSON(w, r, http.StatusAccepted, taskToAPI(t))
}

// taskProblem maps engine errors.
func (s *Server) taskProblem(r *http.Request, err error) error {
	switch {
	case errors.Is(err, task.ErrSubjectBusy):
		return problem.New(problem.OperationInProgress, "Another operation on this object is still running.")
	case errors.As(err, new(*task.ExcludedError)):
		var x *task.ExcludedError
		errors.As(err, &x)
		return x.Problem()
	case errors.Is(err, instance.ErrWalMoveInProgress):
		return problem.New(problem.WalMoveInProgress, "The WAL of the instance is being moved; the operation waits for the end of the move.")
	case errors.Is(err, task.ErrNotFound):
		return problem.New(problem.NotFound, "No such task.")
	case errors.Is(err, task.ErrNotCancellable):
		return problem.New(problem.TaskNotCancellable, "The task has finished and cannot be canceled.")
	case errors.Is(err, task.ErrStateChanged):
		// A cancel that lost every one of its tries to a task that changed state each time (paused, resumed, paused ...): nothing was recorded.
		return problem.New(problem.OperationInProgress, "The state of the task changed while the cancel was being recorded, so nothing was changed. Read the task and try again.")
	}
	var p *problem.Problem
	if errors.As(err, &p) {
		return p
	}
	s.log.Error("task engine", "request_id", stateOf(r).id, "error", err)
	return problem.New(problem.InternalError, "An unexpected error occurred.")
}

func (s *Server) replaceNetworkAccess(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	dry := r.URL.Query().Get("dryRun")
	if dry != "" && dry != "true" && dry != "false" {
		return problem.Validation("The query is invalid.", problem.FieldError{Field: "dryRun", Message: "must be true or false", Code: "invalid"})
	}
	var req api.NetworkAccessUpdateRequest
	if err := s.bodyWith(w, r, &req, false, "revision", "rules"); err != nil {
		return err
	}
	in, err := o.PrepareReplaceNetworkAccess(r.Context(), c.session.Username, c.ip, req)
	if err != nil {
		return err
	}
	if dry == "true" {
		// Checked as for a real change, nothing done and nothing audited.
		c.audit = false
		s.writeJSON(w, r, http.StatusOK, api.NetworkAccessCheck{Valid: true, Revision: req.Revision})
		return nil
	}
	t, err := o.StartTask(r.Context(), ops.KindNetworkApply, "networkAccess", "network-access", in, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	s.accepted(w, r, t)
	return nil
}

func (s *Server) createDatabase(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	var req api.DatabaseCreateRequest
	if err := s.body(w, r, &req); err != nil {
		return err
	}
	c.resourceType, c.resourceID = "database", req.Name
	in, err := o.PrepareCreateDatabase(r.Context(), c.session.Username, req)
	if err != nil {
		return err
	}
	t, err := o.StartTask(r.Context(), ops.KindDatabaseCreate, "database", req.Name, in, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	s.accepted(w, r, t)
	return nil
}

func (s *Server) updateDatabase(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	name := pp.pathName("databaseName")
	if p := pp.err(); p != nil {
		return p
	}
	var req api.DatabaseUpdateRequest
	if err := s.body(w, r, &req); err != nil {
		return err
	}
	if req.General == nil && req.Sharding == nil && req.Replication == nil && req.Ledger == nil {
		return problem.Validation("The update is empty.", problem.FieldError{Field: "/", Message: "at least one property is required", Code: "required"})
	}
	if err := o.UpdateDatabase(r.Context(), c.session.Username, name, req); err != nil {
		return err
	}
	db, err := s.deps.Store.Database(r.Context(), name)
	if err != nil {
		return s.storeProblem(r, err, "Database \""+name+"\" does not exist.")
	}
	if sh := req.Sharding; sh != nil && sh.Enabled != nil && *sh.Enabled && !db.Sharding.Enabled {
		// the update was applied but the database does not show it: never answer 200 for a change that is not visible
		return problem.New(problem.InternalError, "Sharding was requested but the database does not report it as enabled.")
	}
	s.writeJSON(w, r, http.StatusOK, db)
	return nil
}

func (s *Server) dropDatabase(c *call, w http.ResponseWriter, r *http.Request) error {
	pp := newParams(r)
	name := pp.pathName("databaseName")
	// The type-the-name confirmation of the contract: required, and equal to the name in the path.
	if confirm := pp.q.Get("confirm"); confirm == "" {
		pp.fail("confirm", "is required: repeat the name of the database", "required")
	} else if confirm != name {
		pp.fail("confirm", "must equal the name of the database", "confirmation")
	}
	if p := pp.err(); p != nil {
		return p
	}
	o, err := s.needOps()
	if err != nil {
		return err
	}
	in, err := o.PrepareDropDatabase(r.Context(), name)
	if err != nil {
		return err
	}
	t, err := o.StartTask(r.Context(), ops.KindDatabaseDrop, "database", name, in, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	s.accepted(w, r, t)
	return nil
}

func (s *Server) distributeTable(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db, schema, table := pp.pathName("databaseName"), pp.pathName("schemaName"), pp.pathName("tableName")
	if p := pp.err(); p != nil {
		return p
	}
	var req api.DistributeTableRequest
	if err := s.body(w, r, &req); err != nil {
		return err
	}
	in, err := o.PrepareDistribute(r.Context(), db, schema, table, req)
	if err != nil {
		return err
	}
	t, err := o.StartTask(ops.WithDeleteSnapshots(r.Context(), req.DeleteSnapshots), ops.KindTableDistribute, "table", db+"/"+schema+"."+table, in, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	s.accepted(w, r, t)
	return nil
}

func (s *Server) enableTableLedger(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db, schema, table := pp.pathName("databaseName"), pp.pathName("schemaName"), pp.pathName("tableName")
	if p := pp.err(); p != nil {
		return p
	}
	var req api.EnableTableLedgerRequest
	if err := s.body(w, r, &req); err != nil {
		return err
	}
	if err := o.EnableLedger(r.Context(), db, schema, table, req); err != nil {
		return err
	}
	t, err := s.deps.Store.Table(r.Context(), db, schema, table)
	if err != nil {
		return s.storeProblem(r, err, "Table does not exist.")
	}
	s.writeJSON(w, r, http.StatusOK, t.Table)
	return nil
}

func (s *Server) executeQuery(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	var req api.QueryRequest
	if err := s.body(w, r, &req); err != nil {
		return err
	}
	// The audit record carries the length and a hash of the statement, never
	// its text.
	n, h := ops.StatementFingerprint(req.SQL)
	c.details = map[string]any{"database": req.Database, "sqlLength": n, "sqlHash": h}
	if req.StatementID != "" {
		c.details["statementId"] = req.StatementID
	}
	ctx, stop := queryContext(w, r, req)
	defer stop()
	res, err := o.ExecuteQuery(ctx, c.session.Username, req)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, res)
	return nil
}

// queryContext gives a workbench statement the time its own timeoutMs asks for.
// The request context ends at RequestTimeout (30 s by default), which would end
// every statement with a longer timeoutMs as a service failure before its own
// statement_timeout (CP2-12); the statement runs under a context that follows
// the client (a disconnect cancels it) but not that deadline, and the response
// may be written until the statement's time plus a grace period has passed.
func queryContext(w http.ResponseWriter, r *http.Request, req api.QueryRequest) (context.Context, context.CancelFunc) {
	timeout := 30000
	if req.TimeoutMs != nil && *req.TimeoutMs > 0 && *req.TimeoutMs <= 300000 {
		timeout = *req.TimeoutMs
	}
	budget := time.Duration(timeout)*time.Millisecond + queryGrace
	// Best effort: a writer that cannot change its deadline keeps the server's.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(budget + 10*time.Second))
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	stopWatch := context.AfterFunc(r.Context(), func() {
		if errors.Is(r.Context().Err(), context.Canceled) { // the client went away, not the deadline
			cancel()
		}
	})
	return ctx, func() { stopWatch(); cancel() }
}

// queryGrace is added to timeoutMs for the whole request: the statement is
// ended by PostgreSQL at timeoutMs, and this is what the answer may still take.
const queryGrace = 5 * time.Second

func (s *Server) cancelTask(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("taskId")
	if p := pp.err(); p != nil {
		return p
	}
	eng := o.Engine()
	if eng == nil {
		return problem.New(problem.NotFound, "No such task.")
	}
	// A run of the upgrade ends only through cancelUpgrade (typed confirmation, administrator): the state of the cluster depends on how it ends (contract 0.39.0).
	// Fail closed: a task that cannot be read is not cancelled here (a store that times out must not let a person with kingres_ops cancel an upgrade run).
	cur, gerr := s.deps.Store.Task(r.Context(), id)
	if gerr != nil {
		return s.storeProblem(r, gerr, "No such task.")
	}
	if cur.Kind == "cluster.upgrade" || cur.Kind == "cluster.upgrade.image" {
		return problem.New(problem.UseCancelUpgrade, "An upgrade is ended with cancelUpgrade, which asks for the target version to be typed.")
	}
	if err := eng.Cancel(r.Context(), id); err != nil {
		if errors.Is(err, task.ErrNotCancellable) {
			// A task that is past its point of no return is not "finished": the text says which of the two it is.
			if cur, gerr := s.deps.Store.Task(r.Context(), id); gerr == nil && (cur.State == string(task.Pending) || cur.State == string(task.Running) || cur.State == string(task.Paused)) {
				return problem.New(problem.TaskNotCancellable, "The task is past the point after which it cannot be canceled.")
			}
		}
		return s.taskProblem(r, err)
	}
	t, err := s.deps.Store.Task(r.Context(), id)
	if err != nil {
		return s.storeProblem(r, err, "No such task.")
	}
	t = withCancelGuard(t)
	s.writeJSON(w, r, http.StatusOK, t)
	return nil
}

func (s *Server) getClusterSummary(c *call, w http.ResponseWriter, r *http.Request) error {
	if gatheredOf(r) != nil {
		// Asked by another server for its part of the open-alert counts (openalerts.go).
		local, named, err := s.localOpenAlerts(r.Context())
		if err != nil {
			s.log.Warn("the open alerts of this server cannot be counted", "request_id", stateOf(r).id, "error", err)
			return problem.New(problem.ServiceUnavailable, "The open alerts of this server cannot be counted now.").WithRetryAfter(5)
		}
		s.writeJSON(w, r, http.StatusOK, gatheredOpenAlerts{OpenAlerts: &local, Alerts: named})
		return nil
	}
	// A follower answers with the leader's summary: the heartbeats and the settings that the health is judged from are the leader's (issue 126).
	silent := false
	if fw, ok := s.canAskLeader(c, r); ok {
		if _, self, err := fw.Leader(r.Context()); err != nil || !self {
			var out map[string]any
			if !s.leaderGone() && s.askLeaderRead(c, r, fw, "getClusterSummary", nil, &out) {
				s.writeJSON(w, r, http.StatusOK, out)
				return nil
			}
			silent = true
		}
	}
	sum, err := s.deps.Store.ClusterSummary(r.Context())
	if err != nil {
		return s.storeProblem(r, err, "")
	}
	snap := s.deps.Setup.Snapshot()
	servers := sum.Servers.Total
	alerts := s.clusterOpenAlerts(c, r)
	health, reasons := judgeHealth(sum, alerts, silent)
	out := map[string]any{
		"clusterId": optStr(snap.ClusterID), "name": optStr(snap.ClusterName), "health": health, "healthReasons": reasons,
		"serverCount": servers, "databaseCount": sum.DatabaseCount, "openAlerts": alerts.Critical + alerts.Warning + alerts.Info,
	}
	if alerts.Partial {
		out["openAlertsPartial"] = true
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) listLedgerDigests(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	page := pp.page()
	if p := pp.err(); p != nil {
		return p
	}
	out, err := o.ListDigests(r.Context(), db, page)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) generateLedgerDigest(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	if p := pp.err(); p != nil {
		return p
	}
	d, err := o.GenerateDigest(r.Context(), db, c.session.Username)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusCreated, d)
	return nil
}

func (s *Server) startLedgerVerification(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	if p := pp.err(); p != nil {
		return p
	}
	var req api.LedgerVerifyRequest
	if hasBody(r) {
		if err := s.body(w, r, &req); err != nil {
			return err
		}
	}
	in, err := o.PrepareVerification(r.Context(), db, req)
	if err != nil {
		return err
	}
	// The verification record has no id until the run ends, so the task's
	// subject is the database (a deviation from the contract table; see the
	// README).
	t, err := o.StartTask(r.Context(), ops.KindLedgerVerify, "ledgerVerification", db, in, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	s.accepted(w, r, t)
	return nil
}

// restartThisServerInstance restarts the local instance as a task (start and
// stop are in handlers_instance.go). A stopped instance answers 409
// instance_already_stopped; the only up-to-date copy of a shard group needs force.
func (s *Server) restartThisServerInstance(c *call, w http.ResponseWriter, r *http.Request) error {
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
		return s.runOneInstance(c, w, r, o, ops.OtherRestart, ref, force)
	}
	if st, serr := o.InstanceState(r.Context()); serr == nil && (st == ops.StateStopped || st == ops.StateStopping) {
		return problem.New(problem.InstanceAlreadyStopped, "The instance is stopped; use startThisServerInstance.")
	}
	if err := s.checkReplicas(r, id, force); err != nil {
		return err
	}
	t, err := o.RestartInstance(r.Context(), id, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	s.accepted(w, r, t)
	return nil
}

func (s *Server) updateClusterSettings(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	var req api.ClusterSettingsUpdateRequest
	if err := s.body(w, r, &req); err != nil {
		return err
	}
	// The audit event of a change of the data transfer setting names the old and the new values (never data).
	var oldDT *api.DataTransferSettings
	if req.DataTransfer != nil {
		if cur, err := s.deps.Store.ClusterSettings(r.Context()); err == nil {
			oldDT = cur.DataTransfer
		}
	}
	// The audit event of a change of the live transfer setting names the old and the new values too (never data; none is secret).
	var oldLT *api.LiveTransferSettings
	if req.LiveTransfer != nil {
		if cur, err := s.deps.Store.ClusterSettings(r.Context()); err == nil {
			oldLT = cur.LiveTransfer
		}
	}
	// The audit event of a change of an analytics setting names the old and the new values (role names and booleans only); the names that were asked for are kept when the call
	// is refused.
	ctx, notes := ops.WithAuditNotes(r.Context())
	if a := req.Analytics; a != nil && a.TrustedOwners != nil {
		c.addDetails(map[string]any{"analytics": map[string]any{"trustedOwners": map[string]any{"requestedAdd": a.TrustedOwners.Add, "requestedRemove": a.TrustedOwners.Remove}}})
	}
	started, err := o.UpdateClusterSettings(ctx, c.session.Username, req)
	if d := notes.Details(); len(d) > 0 {
		c.addDetails(d)
	}
	if err != nil {
		return err
	}
	if req.DataTransfer != nil {
		d := map[string]any{"old": oldDT}
		if cur, err := s.deps.Store.ClusterSettings(r.Context()); err == nil {
			d["new"] = cur.DataTransfer
		}
		c.addDetails(map[string]any{"dataTransfer": d})
	}
	if req.LiveTransfer != nil {
		d := map[string]any{"old": oldLT}
		if cur, err := s.deps.Store.ClusterSettings(r.Context()); err == nil {
			d["new"] = cur.LiveTransfer
		}
		c.addDetails(map[string]any{"liveTransfer": d})
	}
	// An update that started a task (a new replica count starts standby.reconcile) answers 202
	// with the Task and a Location, as every operation that starts a task does, to a client that
	// asked for it with "Prefer: respond-async". A client that did not keeps getting 200 and the
	// settings, as in 0.8.0 (it finds the task in the list of tasks).
	if started != nil && prefersAsync(r) {
		w.Header().Set("Preference-Applied", "respond-async")
		c.addDetails(map[string]any{"taskId": started.ID})
		s.accepted(w, r, *started)
		return nil
	}
	out, err := s.deps.Store.ClusterSettings(r.Context())
	if err != nil {
		return s.storeProblem(r, err, "")
	}
	s.showMaxAtomic(&out)
	s.showTrustedOwners(r.Context(), &out)
	if w, ok := notes.Details()["trustedOwnersWarnings"].([]string); ok && out.Analytics != nil {
		out.Analytics.TrustedOwnersWarnings = w
	}
	s.addSettingsWarnings(r, &out)
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

// showTrustedOwners adds the list of trusted table owners and what is true of each listed role to the analytics settings (always present; the list is empty by default).
func (s *Server) showTrustedOwners(ctx context.Context, v *api.ClusterSettings) {
	a := api.AnalyticsSettings{}
	if v.Analytics != nil {
		a = *v.Analytics
	}
	a.TrustedOwners = []string{}
	if s.deps.Ops != nil {
		if names, info, err := s.deps.Ops.TrustedOwnersView(ctx); err == nil {
			a.TrustedOwners, a.TrustedOwnersInfo = names, info
		}
	}
	v.Analytics = &a
}

// showMaxAtomic adds the cap of one import of this server to the data transfer settings (read only, not stored).
func (s *Server) showMaxAtomic(v *api.ClusterSettings) {
	if v.DataTransfer != nil && s.deps.Ops != nil {
		dt := *v.DataTransfer
		dt.MaxAtomicBytes = s.deps.Ops.MaxAtomicBytes()
		v.DataTransfer = &dt
	}
}

// cancelStatement ends the caller's own running workbench statement (contract
// 0.7.0). The statement is found among the ones this server tracks; no process
// id ever comes from the client.
func (s *Server) cancelStatement(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	id := r.PathValue("statementId")
	c.details = map[string]any{"statementId": id}
	if err := o.CancelStatement(r.Context(), c.session.Username, id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// prefersAsync tells whether the request carries "Prefer: respond-async" (RFC 7240).
func prefersAsync(r *http.Request) bool {
	for _, v := range r.Header.Values("Prefer") {
		for _, tok := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(strings.SplitN(tok, ";", 2)[0]), "respond-async") {
				return true
			}
		}
	}
	return false
}

// resetAutoFailoverCounter sets the counter of automatic failovers to 0 and answers the settings after the reset (design 4.4).
func (s *Server) resetAutoFailoverCounter(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	if err := o.ResetAutoFailoverCounter(r.Context()); err != nil {
		return err
	}
	out, err := s.deps.Store.ClusterSettings(r.Context())
	if err != nil {
		return s.storeProblem(r, err, "")
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

// resumeTask is resumeTask (contract 0.37.0): a paused change of the preload list goes on.
func (s *Server) resumeTask(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("taskId")
	if p := pp.err(); p != nil {
		return p
	}
	if _, err := o.ResumeTask(r.Context(), id); err != nil {
		return s.taskProblem(r, err)
	}
	t, err := s.deps.Store.Task(r.Context(), id)
	if err != nil {
		return s.storeProblem(r, err, "No such task.")
	}
	s.writeJSON(w, r, http.StatusOK, withCancelGuard(t))
	return nil
}

// repairRestoredTableLedger puts a table of a restored database, whose ledger triggers have no registration, under a new ledger chain (issue 105).
func (s *Server) repairRestoredTableLedger(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db, schema, table := pp.pathName("databaseName"), pp.pathName("schemaName"), pp.pathName("tableName")
	if p := pp.err(); p != nil {
		return p
	}
	var req api.RepairRestoredTableLedgerRequest
	if err := s.body(w, r, &req); err != nil {
		return err
	}
	if err := o.RepairRestoredLedger(r.Context(), db, schema, table, req); err != nil {
		return err
	}
	t, err := s.deps.Store.Table(r.Context(), db, schema, table)
	if err != nil {
		return s.storeProblem(r, err, "Table does not exist.")
	}
	s.writeJSON(w, r, http.StatusOK, t.Table)
	return nil
}
