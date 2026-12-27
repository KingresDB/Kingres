// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// Cluster-wide operations (design control-plane-3.md, D4: "operations that
// act on every primary of the cluster really run on every server, as one task
// with one step per server; a server that is down makes the task wait and
// report which server it is waiting for, it does not skip it").
//
// Creating and dropping databases and replacing the network rules are tasks
// of the contract with one step per other server. Role and grant changes are
// synchronous operations of the contract: they run on this server as the
// signed-in role as before, then on every other server at once; a server that
// cannot be reached then gets a task (kind replicate.apply, not in the
// contract's list of task kinds and so hidden from the task API) that waits
// for it and never gives up.

// OtherServer is another server of the cluster.
type OtherServer struct {
	ID     string
	PGPort int
}

// Fanout reaches the other servers; nil means this server is alone.
type Fanout interface {
	// Others returns the other active servers.
	Others(ctx context.Context) ([]OtherServer, error)
	// Apply runs a cluster-wide operation on a server. A server that cannot be
	// reached gives an error wrapping peerclient.ErrUnreachable.
	Apply(ctx context.Context, server, kind string, params any) error
	// Register registers a server in a sharded database with kingres.add_node.
	Register(ctx context.Context, db string, s OtherServer) error
}

// Kinds of ApplyLocal.
const (
	ApplyDatabaseCreate = "database.create"
	ApplyDatabaseDrop   = "database.drop"
	ApplyNetwork        = "network.apply"
	// ApplyTransferAccess brings the access rules of the outgoing live transfers (phase 24) to a server.
	ApplyTransferAccess = "transfer.access"
	ApplyRoleSync       = "role.sync"
	ApplyRoleDrop       = "role.drop"
	ApplyGrant          = "grant"
	// ApplyRoleChanged tells a server that a role changed: it ends the role's
	// sessions and forgets cached role checks (no database change).
	ApplyRoleChanged = "role.changed"
)

// KindReplicate is the hidden task kind that brings servers up to date.
const KindReplicate = "replicate.apply"

type networkApply struct {
	Rules       []api.NetworkAccessRule `json:"rules"`
	TLSRequired bool                    `json:"tlsRequired"`
}

// transferAccessApply is the set of transfer rules with the network rules that the server writes beside them (the file is one text).
type transferAccessApply struct {
	Transfer    instance.TransferRules  `json:"transfer"`
	Rules       []api.NetworkAccessRule `json:"rules"`
	TLSRequired bool                    `json:"tlsRequired"`
}

type roleSync struct {
	Roles []wire.RoleSpec `json:"roles"`
}

type roleDrop struct {
	Name string `json:"name"`
}

// grantOp is a grant change as applied on another server.
type grantOp struct {
	Op       string                    `json:"op"` // grant, revoke, template
	Grant    *api.GrantRequest         `json:"grant,omitempty"`
	Template *api.GrantTemplateRequest `json:"template,omitempty"`
}

// ApplyLocal runs one cluster-wide operation on this server (the internal
// call POST /apply, made by the leader). The kinds are a closed set and the
// parameters are structured values, never SQL or paths.
func (o *Ops) ApplyLocal(ctx context.Context, kind string, raw json.RawMessage) error {
	switch kind {
	case ApplyDatabaseCreate:
		var p createParams
		if err := strictJSON(raw, &p); err != nil {
			return err
		}
		if !dbNameRE.MatchString(p.Name) || protectedDB[p.Name] {
			return errors.New("this database name cannot be created")
		}
		if err := o.createDB(ctx, p); err != nil {
			return err
		}
		if o.noPrimaryHere() {
			return nil // a server that runs only standbys gets the extensions by replication
		}
		// kingres_shard is installed by kingres.add_node on the leader.
		return o.installExtensions(ctx, p.Name, false, p.LedgerMode != "off")
	case ApplyDatabaseDrop:
		var p dropParams
		if err := strictJSON(raw, &p); err != nil {
			return err
		}
		return o.dropDB(ctx, p)
	case ApplyNetwork:
		var p networkApply
		if err := strictJSON(raw, &p); err != nil {
			return err
		}
		if o.Local == nil {
			return errors.New("this server has no instance")
		}
		return o.Local.ApplyRules(ctx, p.Rules, p.TLSRequired)
	case ApplyTransferAccess:
		var p transferAccessApply
		if err := strictJSON(raw, &p); err != nil {
			return err
		}
		if o.Local == nil {
			return errors.New("this server has no instance")
		}
		return o.Local.ApplyTransferAccess(ctx, p.Transfer, p.Rules, p.TLSRequired)
	case ApplyRoleSync:
		var p roleSync
		if err := strictJSON(raw, &p); err != nil {
			return err
		}
		if o.Local == nil {
			return errors.New("this server has no instance")
		}
		return o.Local.ApplyRoles(ctx, p.Roles)
	case ApplyRoleChanged:
		var p roleDrop
		if err := strictJSON(raw, &p); err != nil {
			return err
		}
		if p.Name == "" || len(p.Name) > 63 {
			return errors.New("the role name is not valid")
		}
		o.endSessionsLocal(ctx, p.Name)
		return nil
	case ApplyRoleDrop:
		var p roleDrop
		if err := strictJSON(raw, &p); err != nil {
			return err
		}
		if o.Local == nil {
			return errors.New("this server has no instance")
		}
		return o.Local.DropRole(ctx, p.Name)
	case ApplyImportCreate, ApplyImportAccess, ApplyIncomingDoor, ApplyImportSequences, ApplyImportRename, ApplyImportDrop:
		_, err := o.applyImportKind(ctx, kind, raw)
		return err
	case ApplyLedgerClient:
		return o.ledgerClientApply(ctx, raw)
	case ApplyAdoptOwner, ApplyAdoptLedger, ApplyAdoptDurability:
		return o.applyAdopt(ctx, kind, raw)
	case ApplyExtensionCheck, ApplyExtensionInstall, ApplyExtensionVerify, ApplyExtensionUpgrade, ApplySystemExtensions, ApplyDatabaseSettings, ApplyExtensionPackages, ApplyExtensionRequirements, ApplyExtensionReadBack,
		ApplyPreloadCheck, ApplyPreloadWrite, ApplyPreloadRollback, ApplyPreloadRestart:
		_, err := o.applyExtensionKind(ctx, kind, raw)
		return err
	case ApplyGrant:
		var p grantOp
		if err := strictJSON(raw, &p); err != nil {
			return err
		}
		return o.applyGrantLocal(ctx, p)
	}
	return fmt.Errorf("unknown operation kind %q", kind)
}

func strictJSON(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errors.New("the parameters are not valid for this operation")
	}
	return nil
}

func (o *Ops) applyGrantLocal(ctx context.Context, p grantOp) error {
	// The actor is empty: the change is made with the service role, the
	// signed-in role already passed PostgreSQL's checks on the leader.
	switch {
	case p.Op == "grant" && p.Grant != nil:
		return o.Grant(ctx, "", *p.Grant)
	case p.Op == "revoke" && p.Grant != nil:
		return o.Revoke(ctx, "", *p.Grant)
	case p.Op == "template" && p.Template != nil:
		return o.ApplyTemplate(ctx, "", *p.Template)
	}
	return errors.New("the grant operation is not valid")
}

// others returns the other servers, or none when this server is alone.
func (o *Ops) others(ctx context.Context) []OtherServer {
	if o.Fanout == nil {
		return nil
	}
	s, err := o.Fanout.Others(ctx)
	if err != nil {
		o.Log.Warn("reading the other servers failed", "error", err)
		return nil
	}
	return s
}

func ids(s []OtherServer) []string {
	out := make([]string, len(s))
	for i, x := range s {
		out[i] = x.ID
	}
	return out
}

// otherErrorBudget is how long onServer keeps trying a server that answers with an error that is not
// "unreachable". A server whose set of primaries has just changed (a failover promoted an instance on it, or its
// home instance became a standby) can refuse for a moment, because the instance it must reach is in recovery or
// not yet reachable with the credentials of its role file, and the next try finds it settled. Such an error is
// retried for this long and then fails the task with the last error (never silence); an unreachable server is
// waited for without a limit.
var otherErrorBudget = 10 * time.Minute

// unreachablePause is the wait between two tries on a server that cannot be reached.
var unreachablePause = 2 * time.Second

// otherErrorPause is the wait between two tries after an error that is not "unreachable".
var otherErrorPause = 2 * time.Second

// healable says whether an error of an apply on another server can go away by itself, so that the
// step waits and tries again, or is final, so that the step fails at once.
//
// Healable: a server that is unreachable or not ready (503), a server that is not the leader or has no
// leader yet, any other 5xx, an answer that carries no SQLSTATE (a lost connection, "the statement
// failed"), and a PostgreSQL refusal of the kind that a moment fixes: class 08 (connection), 25 (a
// read-only transaction: the instance is still in recovery), 3D (the database is about to arrive),
// 40 (serialization, deadlock), 53 (resources), 55 (an object in use, a lock), 57 (the instance is
// starting or stopping) and 58 (system error).
//
// Final: a refusal of the contract or of the callee (any other 4xx), and a PostgreSQL refusal of the
// input or the state that waiting does not change: class 22 (data), 23 (integrity), 28 (authorization), 2B,
// 42 (syntax, a role or object that cannot exist) and 0A (not supported).
func healable(err error) bool {
	var ae *peerclient.APIError
	if errors.As(err, &ae) {
		switch {
		case errors.Is(err, peerclient.ErrNotReady), ae.Status >= 500:
			return true
		case ae.Code == "not_leader" || ae.Code == "leader_unavailable" || ae.Code == "service_unavailable":
			return true
		case ae.Code == "apply_failed":
			var lag *roleLagError
			if validSQLState(ae.SQLState) { // the field first; a server of 0.5.0 wrote the state into the text
				return sqlstateCodeHealable(ae.SQLState, errors.As(err, &lag))
			}
			return sqlstateHealable(ae.Message, errors.As(err, &lag))
		}
		return false
	}
	return true
}

// sqlstateRE finds the SQLSTATE in the two forms an apply failure takes: "SQLSTATE xxxxx: text" (cluster.pgReason) and
// "ERROR: text (SQLSTATE xxxxx)", the text of a raw PostgreSQL error as the database steps return it, also inside a wrapped
// error ("installing kingres_shard: ERROR: ... (SQLSTATE xxxxx)"). Before 0.5.0 only the first form was read, so a missing
// owner role (42704) of a database create was classified as a state that heals and was retried for the whole budget (issue 75).
var sqlstateRE = regexp.MustCompile(`^SQLSTATE ([0-9A-Z]{5})(?:\b|$)|\(SQLSTATE ([0-9A-Z]{5})\)\s*$`)

// roleLagError marks an error of a role or grant fan-out (the replicate.apply task, and the primaries of this server). Those changes reach a server one after the other, so
// a role or an object that the change names can arrive on that server a moment later than the change that needs it: "does not exist" (42704, 42P01) heals, within the budget.
// A database create does not carry the mark: it checks its owner on every server first (ownerOnEveryServer) and fails at once.
type roleLagError struct{ err error }

func (e *roleLagError) Error() string { return e.err.Error() }
func (e *roleLagError) Unwrap() error { return e.err }

// sqlstateHealable classifies the SQLSTATE of the message of an apply failure; text without a code is a statement that
// failed without an answer of PostgreSQL (a lost connection), which can heal. The code is read only at the start of the message or at its end, never from the middle (a
// message may quote the text of data). lag is true for a role or grant fan-out (roleLagError)...
func sqlstateHealable(msg string, lag bool) bool {
	m := sqlstateRE.FindStringSubmatch(strings.TrimSpace(msg))
	if m == nil {
		return true
	}
	return sqlstateCodeHealable(m[1]+m[2], lag)
}

// validSQLState says whether s is a state as PostgreSQL writes it (five characters, digits and capital letters): what a peer sends in its own field is read only so.
func validSQLState(s string) bool {
	if len(s) != 5 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'A' || c > 'Z') {
			return false
		}
	}
	return true
}

// sqlstatePlainRE is the state at the end of a message in the parentheses of the old carrier: "text (SQLSTATE KE001)".
var sqlstatePlainRE = regexp.MustCompile(`\s*\(SQLSTATE ([0-9A-Z]{5})\)\s*$`)

// SplitSQLState takes the state off the end of a message of the form "text (SQLSTATE xxxxx)", which is how a server of 0.5.0 carried it between servers and how a state reached
// the people who read the text. It returns the text without it and the state ("" when the message has none). The carrier of the state is the field of the answer (APIError.SQLState,
// CallError.SQLState); this is the fallback for a peer that does not send the field, and what keeps the state out of the sentence that a user reads.
func SplitSQLState(msg string) (clean, state string) {
	m := sqlstatePlainRE.FindStringSubmatchIndex(msg)
	if m == nil {
		return msg, ""
	}
	return msg[:m[0]], msg[m[2]:m[3]]
}

// SQLStateOf returns the state that a message names at its start ("SQLSTATE xxxxx: text") or at its end ("text (SQLSTATE xxxxx)"), "" when it names none.
func SQLStateOf(msg string) string {
	if m := sqlstateRE.FindStringSubmatch(strings.TrimSpace(msg)); m != nil {
		return m[1] + m[2]
	}
	return ""
}

func sqlstateCodeHealable(code string, lag bool) bool {
	if lag && (code == "42704" || code == "42P01") {
		return true
	}
	switch code[:2] {
	case "22", "23", "28", "2B", "42", "0A":
		return false
	}
	return true
}

// lastErrorText is the error of a refusal for the detail of a task: one line, cut, so that an operator sees why a server refuses
// without reading the log of the leader. PostgreSQL messages do not repeat a password or a verifier.
func lastErrorText(err error) string {
	var ae *peerclient.APIError
	msg := err.Error()
	if errors.As(err, &ae) && ae.Message != "" {
		msg = ae.Message
	}
	msg = strings.Join(strings.Fields(msg), " ")
	if r := []rune(msg); len(r) > 300 {
		msg = string(r[:300]) + "..."
	}
	return msg
}

// onServer runs f for a server, waiting while the server cannot be reached
// and saying which server the task waits for. An error that is not an unreachable
// server is tried again for otherErrorBudget and logged each time it changes.
func (o *Ops) onServer(ctx context.Context, env *task.Env, server, doing string, f func() error) error {
	return o.onServerWithin(ctx, env, server, doing, 0, f)
}

// importOnServer is onServer for the steps of a database import that can still be undone (before the commit point of its last step): the wait for a server is
// bounded by ImportServerWait, so that a server that is gone for good fails the step and the import is undone, and does not hold the task (and, by migration
// 0045, the removal of that server) for ever.
func (o *Ops) importOnServer(ctx context.Context, env *task.Env, server, doing string, f func() error) error {
	within := o.ImportServerWait
	if within <= 0 {
		within = otherErrorBudget
	}
	err := o.onServerWithin(ctx, env, server, doing, within, f)
	var wl *serverWaitError
	if errors.As(err, &wl) {
		return transfer.Errorf(transfer.CodeSessionLost, false, "server %s did not answer for %s (%s), so the import was undone. A private database that was made on that server before it was lost is left there; it does not stop the removal of that server, and it is dropped by hand if the server comes back", safeName(server), within.Round(time.Second), doing)
	}
	return err
}

// serverWaitError is the answer of onServerWithin when the time it was given is over.
type serverWaitError struct {
	server string
	err    error
}

func (e *serverWaitError) Error() string { return fmt.Sprintf("on server %s: %v", e.server, e.err) }
func (e *serverWaitError) Unwrap() error { return e.err }

// onServerWithin is onServer with a limit: when within is above zero, a call that has not succeeded within it (counted from its first failure, whatever the
// kind of failure) ends with a *serverWaitError. Zero waits for a server that cannot be reached without a limit, as onServer does.
func (o *Ops) onServerWithin(ctx context.Context, env *task.Env, server, doing string, within time.Duration, f func() error) error {
	announced := false
	var firstOther time.Time
	var began time.Time
	lastText := ""
	for {
		err := f()
		if err == nil {
			if announced {
				_ = env.SetDetail(ctx, "")
			}
			return nil
		}
		if began.IsZero() {
			began = time.Now()
		}
		if within > 0 && time.Since(began) >= within {
			return &serverWaitError{server: server, err: err}
		}
		if !errors.Is(err, peerclient.ErrUnreachable) {
			if !healable(err) {
				return fmt.Errorf("on server %s: %w", server, err)
			}
			if firstOther.IsZero() {
				firstOther = time.Now()
			}
			if time.Since(firstOther) >= otherErrorBudget {
				return fmt.Errorf("on server %s: %w", server, err)
			}
			if err.Error() != lastText {
				lastText = err.Error()
				o.Log.Warn("a server refused a change that is repeated", "server", server, "doing", doing, "error", err)
			}
			_ = env.SetDetail(ctx, fmt.Sprintf("Server %s refused (%s): %s; trying again.", server, doing, lastErrorText(err)))
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(otherErrorPause):
			}
			continue
		}
		firstOther = time.Time{}
		if !announced {
			o.Log.Warn("task waits for a server", "server", server, "doing", doing, "error", err)
			announced = true
		}
		_ = env.SetDetail(ctx, fmt.Sprintf("Waiting for server %s, which cannot be reached (%s).", server, doing))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(unreachablePause):
		}
	}
}

// perServer builds one step for each server of ids.
func (o *Ops) perServer(servers []string, name string, f func(ctx context.Context, env *task.Env, server string) error) []task.Step {
	steps := make([]task.Step, 0, len(servers))
	for _, s := range servers {
		steps = append(steps, task.Step{Name: fmt.Sprintf(name, s), Interruptible: true, Run: func(ctx context.Context, env *task.Env) error {
			return o.onServer(ctx, env, s, strings.ToLower(fmt.Sprintf(name, s)), func() error { return f(ctx, env, s) })
		}})
	}
	return steps
}

func (o *Ops) pgPortOf(ctx context.Context, server string) int {
	for _, s := range o.others(ctx) {
		if s.ID == server {
			return s.PGPort
		}
	}
	return 0
}

// --------------------------------------------- roles and grants (synchronous)

// replicateRoles brings the other servers up to date with the named roles. The
// current state is read now and sent over the internal API (password verifiers
// travel, passwords never exist here); servers that cannot be reached get a
// task that waits for them.
func (o *Ops) replicateRoles(ctx context.Context, names ...string) {
	o.replicate(ctx, replicateInput{Kind: ApplyRoleSync, Names: names})
}

func (o *Ops) replicateRoleDrop(ctx context.Context, name string) {
	o.replicate(ctx, replicateInput{Kind: ApplyRoleDrop, Names: []string{name}})
}

func (o *Ops) replicateGrant(ctx context.Context, g grantOp) {
	o.replicate(ctx, replicateInput{Kind: ApplyGrant, Grant: &g})
}

type replicateInput struct {
	Kind    string          `json:"kind"`
	Names   []string        `json:"names,omitempty"`
	Grant   *grantOp        `json:"grant,omitempty"`
	Ledger  *ledgerClientOp `json:"ledger,omitempty"`
	Servers []string        `json:"servers,omitempty"`
}

// params builds the parameters of the operation from the current state.
func (o *Ops) replicaParams(ctx context.Context, in replicateInput) (any, error) {
	switch in.Kind {
	case ApplyRoleSync:
		roles, err := o.Local.CollectRoles(ctx, in.Names...)
		if err != nil {
			return nil, err
		}
		return roleSync{Roles: roles}, nil
	case ApplyRoleDrop:
		return roleDrop{Name: in.Names[0]}, nil
	case ApplyGrant:
		return in.Grant, nil
	case ApplyLedgerClient:
		return in.Ledger, nil
	}
	return nil, fmt.Errorf("unknown replication kind %q", in.Kind)
}

func (o *Ops) replicate(ctx context.Context, in replicateInput) {
	if o.Local == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	servers := o.others(ctx)
	params, err := o.replicaParams(ctx, in)
	if err != nil {
		if len(servers) > 0 {
			o.Log.Error("reading the state to replicate failed", "kind", in.Kind, "error", err)
		}
		return
	}
	o.applyToOwnPrimaries(ctx, in.Kind, params)
	if len(servers) == 0 {
		return
	}
	var failed []string
	for _, s := range servers {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := o.Fanout.Apply(c, s.ID, in.Kind, params)
		cancel()
		if err != nil {
			o.Log.Warn("a server could not be brought up to date at once; a task will", "server", s.ID, "kind", in.Kind, "error", err)
			failed = append(failed, s.ID)
		}
	}
	if len(failed) == 0 {
		return
	}
	in.Servers = failed
	subject := fmt.Sprintf("apply:%s:%s:%d", in.Kind, strings.Join(in.Names, ","), time.Now().UnixNano())
	if _, err := o.StartTask(ctx, KindReplicate, "replication", subject, in, "system"); err != nil {
		o.Log.Error("starting the task that brings servers up to date failed", "error", err)
	}
}

// applyToOwnPrimaries brings every primary this server runs up to date with a change that was made through one
// instance: the operation of the request runs against the home instance, and after a failover this server can run
// the primary of another group as well (a promoted standby), which is a PostgreSQL cluster with roles of its own. The
// apply is the one the other servers get, and is idempotent. It is tried for a minute, because a promoted instance
// can be reached a moment after the promotion; what cannot be applied is logged (the next change of the role
// repeats it).
func (o *Ops) applyToOwnPrimaries(ctx context.Context, kind string, params any) {
	raw, err := json.Marshal(params)
	if err != nil {
		o.Log.Error("encoding the change for this server's other primaries", "kind", kind, "error", err)
		return
	}
	deadline := time.Now().Add(time.Minute)
	for {
		err := o.ApplyLocal(ctx, kind, raw)
		if err == nil || !localHealable(err) || time.Now().After(deadline) {
			if err != nil {
				o.Log.Warn("a change could not be applied to every primary of this server", "kind", kind, "error", err)
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

func (o *Ops) replicateDefinition() task.Definition {
	return task.Definition{Kind: KindReplicate, Dynamic: func(input json.RawMessage) ([]task.Step, error) {
		var in replicateInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		return o.perServer(in.Servers, "Bring server %s up to date", func(ctx context.Context, env *task.Env, server string) error {
			cur, err := inputOf[replicateInput](env.Task)
			if err != nil {
				return err
			}
			params, err := o.replicaParams(ctx, cur)
			if err != nil {
				return err
			}
			if err := o.Fanout.Apply(ctx, server, cur.Kind, params); err != nil {
				return &roleLagError{err}
			}
			return nil
		}), nil
	}}
}

// endSessionsLocal ends the sessions of a role on this server and removes its
// acting-as entry of the proxy.
func (o *Ops) endSessionsLocal(ctx context.Context, role string) {
	if o.SessionEnder != nil {
		o.SessionEnder(role)
	}
	if o.Roles != nil {
		o.Roles.Revoke(ctx, role)
	}
}

// roleChanged ends the sessions of a changed role here and, as the leader, on
// every other server (after the change reached them). A server that cannot be
// reached is not waited for here, and the "few seconds" of auth.Revalidator
// does NOT bound it: that server asks its own PostgreSQL, which still has the
// old role until the replicate.apply task of replicate reaches it. Until then
// the role keeps working there (CP2-07). The task never gives up, and the
// monitor raises the alert replicationPending for every server it waits for
// (monitor.ReadReplication), so that an operator sees the exposure and can
// stop the server or cut it off. Only after the task applied the change does
// the revalidator end the sessions within its few seconds.
func (o *Ops) roleChanged(ctx context.Context, role string) {
	o.endSessionsLocal(ctx, role)
	if o.Fanout == nil {
		return
	}
	for _, s := range o.others(ctx) {
		if err := o.Fanout.Apply(ctx, s.ID, ApplyRoleChanged, roleDrop{Name: role}); err != nil {
			o.Log.Warn("telling a server that a role changed failed; its sessions end when the replication task reaches it", "server", s.ID, "error", err)
		}
	}
}

// localHealable classifies an error of ApplyLocal: a PostgreSQL refusal by its SQLSTATE, anything else (a lost
// connection, an instance that is not reachable yet) can heal.
func localHealable(err error) bool {
	msg := err.Error()
	if i := strings.Index(msg, "SQLSTATE "); i >= 0 {
		if i > 0 && msg[i-1] == '(' {
			i--
		}
		return sqlstateHealable(msg[i:], true) // only role and grant changes (and the ledger client) are applied to the own primaries
	}
	return true
}

// ApplyTransferRulesEverywhere writes the set of transfer rules (the outgoing allow rules and the incoming reject rules, phase 24) on this server and on every other one
// (livetransfer.RuleApplier). It is ApplyTransferAccess: one record, one kind and one revision guard serve both directions, so the two writers cannot overwrite each
// other. The set is the whole set of the cluster (livetransfer reads the rows of both kinds), so a repeat is harmless.
func (o *Ops) ApplyTransferRulesEverywhere(ctx context.Context, set instance.TransferRules) error {
	return o.ApplyTransferAccess(ctx, set)
}
