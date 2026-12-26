// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"errors"
	"net"
	"net/http"
	"regexp"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/setup"
)

// handlers maps operation ids to their implementations. Operations missing
// here are answered by notImplemented. The set is checked against the
// contract in New, so a handler for an unknown operation cannot exist.
func (s *Server) handlers() map[string]handlerFunc {
	m := s.opsHandlers()
	for k, v := range s.memberHandlers() {
		m[k] = v
	}
	for k, v := range s.monitorHandlers() {
		m[k] = v
	}
	for k, v := range s.serverGroupHandlers() {
		m[k] = v
	}
	for k, v := range s.serverHandlers() {
		m[k] = v
	}
	for k, v := range s.instanceHandlers() {
		m[k] = v
	}
	for k, v := range s.configHandlers() {
		m[k] = v
	}
	for k, v := range s.rebalanceHandlers() {
		m[k] = v
	}
	for k, v := range s.schemaHandlers() {
		m[k] = v
	}
	for k, v := range s.recoveryHandlers() {
		m[k] = v
	}
	for k, v := range s.failoverHandlers() {
		m[k] = v
	}
	for k, v := range s.extensionHandlers() {
		m[k] = v
	}
	for k, v := range s.referenceHandlers() {
		m[k] = v
	}
	for k, v := range s.backupHandlers() {
		m[k] = v
	}
	for k, v := range s.warmupHandlers() {
		m[k] = v
	}
	for k, v := range s.ldapSecretHandlers() {
		m[k] = v
	}
	for k, v := range s.credStoreHandlers() {
		m[k] = v
	}
	for k, v := range s.upgradeHandlers() {
		m[k] = v
	}
	for k, v := range s.analyticsHandlers() {
		m[k] = v
	}
	for k, v := range s.cloneSnapshotHandlers() {
		m[k] = v
	}
	for k, v := range s.atomicVisibilityHandlers() {
		m[k] = v
	}
	for k, v := range s.ledgerSigningHandlers() {
		m[k] = v
	}
	for k, v := range s.ledgerWitnessHandlers() {
		m[k] = v
	}
	for k, v := range s.ledgerNotaryHandlers() {
		m[k] = v
	}
	for k, v := range s.ledgerAnchorHandlers() {
		m[k] = v
	}
	for k, v := range s.ledgerBundleHandlers() {
		m[k] = v
	}
	for k, v := range s.ledgerClientHandlers() {
		m[k] = v
	}
	for k, v := range s.ledgerPublicationHandlers() {
		m[k] = v
	}
	for k, v := range s.ledgerCheckHandlers() {
		m[k] = v
	}
	for k, v := range s.coreHandlers() {
		m[k] = v
	}
	return m
}

func (s *Server) coreHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"getHealth":    s.getHealth,
		"getReadiness": s.getReadiness,

		"login":      s.login,
		"logout":     s.logout,
		"getSession": s.getSession,

		"getNodeState": s.getNodeState,

		"getCluster":             s.getCluster,
		"listServers":            s.listServers,
		"getServer":              s.getServer,
		"listServerGroups":       s.listServerGroups,
		"getClusterSettings":     s.getClusterSettings,
		"listClusterRoles":       s.listClusterRoles,
		"getReplicationTopology": s.getReplicationTopology,

		"listThisServerInstances": s.listThisServerInstances,
		"getThisServerInstance":   s.getThisServerInstance,

		"listDatabases":         s.listDatabases,
		"getDatabase":           s.getDatabase,
		"listTables":            s.listTables,
		"getTable":              s.getTable,
		"listColocationGroups":  s.listColocationGroups,
		"listBuckets":           s.listBuckets,
		"getBucketDistribution": s.getBucketDistribution,

		"listTasks": s.listTasks,
		"getTask":   s.getTask,

		"checkSetupToken":          s.checkSetupTokenOp,
		"initCluster":              s.initCluster,
		"getDatabaseCreateOptions": s.getDatabaseCreateOptions,

		"listLedgerStatus": s.listLedgerStatus,
		"getLedgerStatus":  s.getLedgerStatus,
		"listLedgerBlocks": s.listLedgerBlocks,

		"listRoles":  s.listRoles,
		"getRole":    s.getRole,
		"listGrants": s.listGrants,

		"listAuditEvents": s.listAuditEvents,
	}
}

func (s *Server) getHealth(_ *call, w http.ResponseWriter, r *http.Request) error {
	s.writeJSON(w, r, http.StatusOK, api.HealthStatus{Status: "ok"})
	return nil
}

// getReadiness answers 503 while the server is starting or stopping. An
// uninitialized node is ready even when PostgreSQL is not running yet (it
// serves the setup wizard); for other states a failing local PostgreSQL makes
// the node not ready.
func (s *Server) getReadiness(_ *call, w http.ResponseWriter, r *http.Request) error {
	if !s.ready.Load() {
		return problem.New(problem.ServiceUnavailable, "The server is starting or shutting down.").WithRetryAfter(5)
	}
	state := s.deps.Setup.State()
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	check := api.ReadinessCheck{Name: "localPostgres", OK: true}
	if err := s.deps.Store.Ping(ctx); err != nil {
		s.log.Warn("readiness: local PostgreSQL check failed", "request_id", stateOf(r).id, "error", err)
		check.OK, check.Detail = false, "the local PostgreSQL instance is not reachable"
	}
	if !check.OK && s.deps.Ops != nil && s.deps.Ops.LocalInstanceDown() {
		// Stopped on purpose (stopThisServerInstance): this process still serves the
		// start of the instance and answers the probes, so it stays ready.
		check.Detail = "the instance was stopped with stopThisServerInstance"
	} else if !check.OK && state != setup.Uninitialized {
		msg := "The local PostgreSQL instance is not reachable."
		// The reason names servers, and this call needs no session: it is in the log.
		if s.deps.HeldBack != nil && s.deps.HeldBack() != "" {
			msg += " A primary is held back because the cluster has not confirmed that this server still holds it; the log of kingresd says why."
		}
		return problem.New(problem.ServiceUnavailable, msg).WithRetryAfter(5)
	}
	s.writeJSON(w, r, http.StatusOK, api.ReadinessStatus{
		Status: "ready", NodeState: string(state), Checks: []api.ReadinessCheck{check},
	})
	return nil
}

// commitRE is what a build commit must look like to be reported: the panel makes a link from it.
var commitRE = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

func (s *Server) getNodeState(c *call, w http.ResponseWriter, r *http.Request) error {
	snap := s.deps.Setup.Snapshot()
	info := api.NodeStateInfo{
		State: string(snap.State), Version: s.deps.Version,
		SetupTokenRequired: snap.State == setup.Uninitialized,
		LocalhostOnly:      snap.State == setup.Uninitialized && s.deps.LoopbackOnly,
		SetupTask:          s.publicSetupTask(snap),
	}
	// The source commit is served in every state: the footer of the console, also on the sign-in page, links the source of the running version
	// with it (AGPL-3.0-only, section 13), and it is the only way a caller without a session can find that source.
	if commitRE.MatchString(s.deps.Commit) {
		cm := s.deps.Commit
		info.Commit = &cm
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if snap.State == setup.Uninitialized {
		// The wizard needs these before there is a session. An initialized node does not tell them to a caller without one: the address and
		// the host name map the network, the exact PostgreSQL version fingerprints the build (the signed-in roles read it from getThisServer), and the version of PostgreSQL is not even looked up for such a caller.
		pgv := "unknown"
		if v, err := s.deps.Store.PostgresVersion(ctx); err == nil {
			pgv = v
		}
		info.Address, info.Hostname, info.PostgresVersion = s.advertisedAddress(), s.deps.Hostname, pgv
		if s.setupAudience(c, r) {
			info.InternalFingerprint = s.internalFingerprint()
		}
	} else {
		info.ServerID = s.localServerID(ctx)
	}
	if snap.ClusterID != "" {
		id := snap.ClusterID
		info.ClusterID = &id
	}
	s.writeJSON(w, r, http.StatusOK, info)
	return nil
}

// setupTaskGrace is how long after it ended the steps and the text of the setup task are still served to a caller without a session: the wizard
// reads the end of the task and shows its steps. After that only the summary line (id, kind, state, progress, times) is served, which is what a
// script that waits for "done" needs.
const setupTaskGrace = 10 * time.Minute

// publicSetupTask is the setup task as an unauthenticated caller sees it.
func (s *Server) publicSetupTask(snap setup.Persisted) *api.SetupTaskSummary {
	t := snap.SetupTask
	if t == nil || snap.State == setup.Uninitialized {
		return t
	}
	switch t.State {
	case "pending", "running", "paused":
		return t
	}
	if s.now().Sub(t.UpdatedAt) < setupTaskGrace {
		return t
	}
	cp := *t
	cp.Steps, cp.Error, cp.Detail = []api.SetupTaskStep{}, nil, nil
	return &cp
}

// advertisedAddress is host:port of this server; when the server listens on
// all interfaces the host name stands in for the unspecified address.
func (s *Server) advertisedAddress() string {
	host, port, err := net.SplitHostPort(s.deps.ListenAddr)
	if err != nil {
		return s.deps.ListenAddr
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = s.deps.Hostname
	}
	return net.JoinHostPort(host, port)
}

// sessionBody builds the Session response: identity, roles, expiry, the cluster
// identity of the node (null outside a cluster) and the CSRF token of a cookie
// session (null for a bearer session).
func (s *Server) sessionBody(ctx context.Context, sess auth.Session, clientAddress string) api.Session {
	snap := s.deps.Setup.Snapshot()
	out := api.Session{
		Username: sess.Username, ClusterRoles: nonNil(sess.ClusterRoles), ExpiresAt: sess.ExpiresAt.UTC(),
		ClientAddress: clientAddress,
	}
	if s.deps.Ops != nil && s.deps.Ops.LocalInstanceDown() {
		// The catalog cannot be read: answer from this process (the node state
		// file, the session in memory) and say so.
		out.ServerID = snap.ServerID
		out.Degraded = true
		out.DegradedReason = "The system database of this server is stopped; the answer comes from the memory of this process. Roles are those of the last successful check."
	} else {
		out.ServerID = s.localServerID(ctx)
	}
	if snap.ClusterID != "" {
		out.ClusterID = &snap.ClusterID
	}
	if snap.ClusterName != "" {
		out.ClusterName = &snap.ClusterName
	}
	if sess.CSRFToken != "" {
		t := sess.CSRFToken
		out.CSRFToken = &t
	}
	return out
}

// localServerID is the id of the server this node runs on: the one recorded
// in the node state, else the host of this node in the cluster catalog; nil
// when the node is not part of a cluster or the catalog cannot be read.
func (s *Server) localServerID(ctx context.Context) *string {
	if id := s.deps.Setup.Snapshot().ServerID; id != nil {
		return id
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	id, err := s.deps.Store.LocalServerID(ctx)
	if err != nil {
		return nil
	}
	return &id
}

// checkSetupTokenOp answers 204 for a valid setup token. The guard has done the
// whole check (token, state, address, rate limit); the token is not consumed.
func (s *Server) checkSetupTokenOp(_ *call, w http.ResponseWriter, _ *http.Request) error {
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// login authenticates a PostgreSQL role. Attempts are rate limited per client
// address; failed attempts are also counted per user name, and an address that signed in as the
// role within the session lifetime is admitted while that count is exhausted. A successful login
// resets only the user's counter, so signing in to one's own account does not erase the address'
// failure history. Passwords are used for the PostgreSQL connection and then
// dropped; they are never logged or stored.
func (s *Server) login(c *call, w http.ResponseWriter, r *http.Request) error {
	c.auditSelf = true
	ev := audit.Event{Actor: "anonymous", ActorAddress: c.ip, Source: "rest", Action: "loginFailed",
		Outcome: audit.OutcomeFailure, RequestID: stateOf(r).id, ResourceType: "session"}
	// Only attempts that reach PostgreSQL are audited: malformed requests and
	// rate-limited attempts are logged but not written to the audit file, so
	// an unauthenticated client cannot grow it without bound.
	audited := false
	defer func() {
		if audited {
			s.appendAudit(r, ev, "login")
		}
	}()

	if ok, wait := s.loginIP.Allow(auth.AddressKey(c.ip)); !ok {
		s.log.Warn("login rate limited", "request_id", stateOf(r).id, "remote", c.ip)
		return rateLimited(wait)
	}
	if p := requireJSON(r); p != nil {
		return p
	}
	var req api.LoginRequest
	if p := s.decodeJSON(w, r, &req); p != nil {
		return p
	}
	var errs []problem.FieldError
	if l := len(req.Username); l < 1 || l > 63 {
		errs = append(errs, problem.FieldError{Field: "/username", Message: "must be between 1 and 63 characters", Code: "out_of_range"})
	}
	if !auth.ValidUsername(req.Username) {
		errs = append(errs, problem.FieldError{Field: "/username", Message: "must not contain control characters", Code: "pattern"})
	}
	if l := len(req.Password); l < 1 || l > 1024 {
		errs = append(errs, problem.FieldError{Field: "/password", Message: "must be between 1 and 1024 characters", Code: "out_of_range"})
	}
	if len(errs) > 0 {
		return problem.Validation("The login request is invalid.", errs...)
	}
	userKey := "user:" + req.Username
	addrKey := auth.AddressKey(c.ip)
	// The slot of the role bucket is taken here, before the password is checked, so that attempts that run in parallel cannot all pass a
	// check that none of them has recorded yet. It is given back (that very event, not the newest one) unless the attempt was a wrong password,
	// so only failed attempts fill the bucket of a role. A flood of wrong passwords can lock the role for strangers but not for an address that
	// signed in as the role within the session lifetime: that address has a bucket of its own for the role (a larger cap, loginKnownCap), not an
	// exemption, and it is still held by its own bucket (loginIP).
	lim, bucket := s.loginUser, "role"
	if s.loginKnown.Has(req.Username, addrKey) {
		lim, bucket = s.loginKnownCap, "role, known address"
	}
	slot, ok, wait := lim.AllowSlot(userKey)
	if !ok {
		s.log.Warn("login rate limited for user: the failed sign-ins of this role are exhausted", "request_id", stateOf(r).id, "remote", c.ip, "bucket", bucket)
		return rateLimited(wait)
	}
	failed := false
	defer func() {
		if !failed {
			lim.ReleaseSlot(userKey, slot)
		}
	}()
	audited = true
	ev.Actor, ev.ResourceID = req.Username, req.Username
	ev.Details = map[string]any{"issueToken": req.IssueToken}

	roles, err := s.deps.Authenticator.Authenticate(r.Context(), req.Username, req.Password)
	switch {
	case errors.Is(err, auth.ErrNoClusterRole):
		ev.Outcome = audit.OutcomeDenied
		ev.Details["reason"] = "no_cluster_role"
		return problem.New(problem.NoClusterRole, noClusterRoleText)
	case errors.Is(err, auth.ErrInvalidCredentials):
		ev.Details["reason"] = "invalid_credentials"
		failed = true
		return problem.New(problem.InvalidCredentials, "The user name or password is wrong.").
			WithHeader("WWW-Authenticate", `Bearer realm="kingresd"`)
	case err != nil:
		s.log.Error("login backend failure", "request_id", stateOf(r).id, "error", err)
		ev.Details["reason"] = "backend_unavailable"
		return problem.New(problem.ServiceUnavailable, "Sign-in is not possible right now: PostgreSQL is not available.").WithRetryAfter(5)
	case len(roles) == 0:
		ev.Outcome = audit.OutcomeDenied
		ev.Details["reason"] = "no_cluster_role"
		return problem.New(problem.NoClusterRole, noClusterRoleText)
	}

	proof := s.proofKey(r.Context(), req.Username, req.Password)
	cookieCred, sess, err := s.deps.Sessions.Create(req.Username, roles, auth.KindCookie)
	if err != nil {
		return s.sessionProblem(r, err)
	}
	s.deps.Sessions.AttachProofKey(cookieCred, proof)
	if s.deps.Proxy != nil {
		if err := s.deps.Proxy.Allow(r.Context(), req.Username); err != nil {
			s.log.Warn("enabling the role for administration", "request_id", stateOf(r).id, "error", err)
		}
	}
	out := s.sessionBody(r.Context(), sess, c.ip)
	if req.IssueToken {
		tokenCred, _, err := s.deps.Sessions.Create(req.Username, roles, auth.KindToken)
		if err != nil {
			s.deps.Sessions.Revoke(cookieCred)
			return s.sessionProblem(r, err)
		}
		s.deps.Sessions.AttachProofKey(tokenCred, proof)
		out.Token = &tokenCred
	}
	s.loginUser.Reset(userKey)
	s.loginKnownCap.Reset(userKey)
	s.loginKnown.Add(req.Username, addrKey)
	http.SetCookie(w, s.sessionCookie(cookieCred, sess.ExpiresAt, int(s.deps.SessionTTL.Seconds())))
	ev.Action, ev.Outcome = "login", audit.OutcomeSuccess
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) sessionProblem(r *http.Request, err error) *problem.Problem {
	s.log.Error("cannot create session", "request_id", stateOf(r).id, "error", err)
	if errors.Is(err, auth.ErrTooManySessions) {
		return problem.New(problem.ServiceUnavailable, "Too many active sessions; try again later.").WithRetryAfter(60)
	}
	return problem.New(problem.InternalError, "An unexpected error occurred.")
}

// logout revokes the session or token that authenticated the request and
// clears the cookie.
func (s *Server) logout(c *call, w http.ResponseWriter, _ *http.Request) error {
	s.deps.Sessions.Revoke(c.credential)
	http.SetCookie(w, s.sessionCookie("", time.Time{}, -1))
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// getSession returns the session of the request, including its CSRF token
// (the cookie is HttpOnly, so a reloaded panel gets the token here).
func (s *Server) getSession(c *call, w http.ResponseWriter, r *http.Request) error {
	out := s.sessionBody(r.Context(), *c.session, c.ip)
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

// noClusterRoleText is the sentence of 403 no_cluster_role: the password was right, so saying why the sign-in fails reveals nothing to anybody who does not know it.
const noClusterRoleText = "The password is correct, but this PostgreSQL role is not a member of any KingresDB cluster role (kingres_admin, kingres_ops, kingres_readonly or kingres_stats), so it cannot sign in to the console or the API. Ask a cluster administrator to grant it one."
