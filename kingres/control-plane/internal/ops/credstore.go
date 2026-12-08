// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The shared credential store (0.4.0, ADR 0067): the REST surface and the task of the root key. The store itself is internal/credsvc (the leader's side) and
// internal/secretstore (the sealed files of one server). The owners of the secrets (phase 22, 24, 16) call Creds; they are not wired here.

// CredReconcileFenceTask is the number under which the reconcile loop of the leader is fenced (the fence names a task and an epoch; the loop has no task, its epoch is the
// term of the scheduler). The task ids of the engine count up from 1 and never reach it.
const CredReconcileFenceTask int64 = credsvc.ReconcileFenceTask

// KindSecretRekey is the task that moves the secrets of one server to a new root key (design 5.3).
const KindSecretRekey = "secret.rekey"

// SubjectSecretStore is the subject type of that task: one rekey per server at a time.
const SubjectSecretStore = "secretStore"

type secretRekeyInput struct {
	ServerID string `json:"serverId"`
	Actor    string `json:"actor"`
}

func (o *Ops) credService() (*credsvc.Service, error) {
	if o.Creds == nil {
		return nil, problem.New(problem.UnsupportedOp, "This server does not run the shared credential store.")
	}
	return o.Creds, nil
}

func storedSecretView(v credsvc.View) api.StoredSecret {
	r := v.Record
	out := api.StoredSecret{SecretID: r.ID, Kind: string(r.Kind), Audience: string(r.Audience), Owner: api.StoredSecretOwner{Kind: r.OwnerKind, ID: r.OwnerID},
		ActiveGeneration: r.ActiveGen, StagedGeneration: r.StagedGen, Version: r.ActiveToken, UpdatedAt: r.UpdatedAt, UpdatedBy: r.UpdatedBy,
		Servers: []api.StoredSecretServerState{}, PendingReminders: v.Reminders}
	if r.ActiveGen == 0 {
		out.Version = r.StagedToken
	}
	if !r.LastUsedAt.IsZero() {
		t := r.LastUsedAt
		out.LastUsedAt = &t
	}
	for _, s := range v.Servers {
		out.Servers = append(out.Servers, api.StoredSecretServerState{ServerID: s.ServerID, State: s.State, ActiveGeneration: s.ActiveGen, StagedGeneration: s.StagedGen})
	}
	return out
}

// credProblem maps what the service answers to a problem. The texts are fixed; no value is in any of them.
func credProblem(err error) error {
	var se *credsvc.ServersError
	var re *credsvc.ReferencedError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &se):
		return problem.New(problem.SecretServersUnavailable, fmt.Sprintf("The call needs these servers, which did not answer or are not level: %v.", se.Servers))
	case errors.As(err, &re):
		return problem.New(problem.SecretInUse, "The secret is still referenced by another record of the cluster.")
	case errors.Is(err, credsvc.ErrNotFound):
		return problem.New(problem.NotFound, "No secret has this id.")
	case errors.Is(err, credsvc.ErrNothingStaged), errors.Is(err, credsvc.ErrNothingToActivate):
		return problem.New(problem.SecretGenerationMismatch, "No such generation is staged.")
	case errors.Is(err, credsvc.ErrKindUnavailable):
		return problem.New(problem.UnsupportedOp, "This kind of secret is not available in this release.")
	}
	var p *problem.Problem
	if errors.As(err, &p) {
		return p
	}
	return wrap(err)
}

// ListSecrets is listSecrets.
func (o *Ops) ListSecrets(ctx context.Context) (api.StoredSecretList, error) {
	out := api.StoredSecretList{Items: []api.StoredSecret{}}
	svc, err := o.credService()
	if err != nil {
		return out, err
	}
	vs, err := svc.List(ctx)
	if err != nil {
		return out, credProblem(err)
	}
	for _, v := range vs {
		out.Items = append(out.Items, storedSecretView(v))
	}
	return out, nil
}

// GetSecret is getSecret.
func (o *Ops) GetSecret(ctx context.Context, id string) (api.StoredSecret, error) {
	svc, err := o.credService()
	if err != nil {
		return api.StoredSecret{}, err
	}
	v, err := svc.Get(ctx, id)
	if err != nil {
		return api.StoredSecret{}, credProblem(err)
	}
	return storedSecretView(v), nil
}

// DiscardStagedSecret is discardStagedSecret.
func (o *Ops) DiscardStagedSecret(ctx context.Context, actor, id string, gen int64) (api.StoredSecret, error) {
	svc, err := o.credService()
	if err != nil {
		return api.StoredSecret{}, err
	}
	if _, err := svc.Discard(ctx, actor, id, gen); err != nil {
		return api.StoredSecret{}, credProblem(err)
	}
	return o.GetSecret(ctx, id)
}

// ConfirmSecretRotated is confirmSecretRotated: the reminder of a removed server is cleared once the secret was changed at the external system.
func (o *Ops) ConfirmSecretRotated(ctx context.Context, id, server string) (api.StoredSecretRotationConfirmationResult, error) {
	out := api.StoredSecretRotationConfirmationResult{Cleared: []string{}}
	svc, err := o.credService()
	if err != nil {
		return out, err
	}
	cleared, err := svc.ConfirmRotated(ctx, id, server)
	if err != nil {
		return out, wrap(err)
	}
	if server != "" && len(cleared) == 0 {
		return out, problem.New(problem.NotFound, "No reminder is open for this secret and server.")
	}
	out.Cleared = append(out.Cleared, cleared...)
	return out, nil
}

// RekeyServerStore is rekeyServerStore: it starts the task secret.rekey for one server.
func (o *Ops) RekeyServerStore(ctx context.Context, actor, server string) (task.Task, error) {
	if _, err := o.credService(); err != nil {
		return task.Task{}, err
	}
	if o.CredRekey == nil {
		return task.Task{}, problem.New(problem.UnsupportedOp, "This server cannot ask the other servers to move their secrets to a new key.")
	}
	known := server == o.ServerHost
	for _, s := range o.others(ctx) {
		known = known || s.ID == server
	}
	if !known {
		return task.Task{}, problem.New(problem.NotFound, "No server has this id.")
	}
	return o.StartTaskHeld(ctx, KindSecretRekey, SubjectSecretStore, server, secretRekeyInput{ServerID: server, Actor: actor}, actor)
}

func (o *Ops) credDefinitions() []task.Definition {
	return []task.Definition{{
		Kind: KindSecretRekey,
		Steps: []task.Step{{Name: "Move the secrets of the server to a new root key", Run: func(ctx context.Context, env *task.Env) error {
			in, err := inputOf[secretRekeyInput](env.Task)
			if err != nil {
				return err
			}
			if err := o.CredRekey(ctx, in.ServerID); err != nil {
				if o.Creds != nil {
					o.Creds.AuditEvent(ctx, credsvc.Event{Action: credsvc.ActionRekey, Servers: []string{in.ServerID}, Actor: in.Actor, Result: "failed"})
				}
				return fmt.Errorf("the secrets of server %s were not all moved to the new key: %w", in.ServerID, err)
			}
			if o.Creds != nil {
				o.Creds.AuditEvent(ctx, credsvc.Event{Action: credsvc.ActionRekey, Servers: []string{in.ServerID}, Actor: in.Actor, Result: "ok"})
			}
			return nil
		}}},
	}}
}

// CredNoteServerGone is the part of NoteServerGone for the shared store: the removed server is told to wipe its store when it can be reached, and a reminder to
// rotate is raised for every secret it held (design 8.2). The server was removed, so it may have held the secrets of the map group.
func (o *Ops) CredNoteServerGone(ctx context.Context, server string) {
	if o.Creds == nil {
		return
	}
	if _, err := o.Creds.ServerRemoved(ctx, "system", server, true); err != nil && o.Log != nil {
		o.Log.Warn("the reminders of the secrets of a removed server could not all be raised", "server", server)
	}
}

// CredReconcile is the pass of the manager leader that brings the servers level and raises the alerts (every minute, and at the start of a leader).
func (o *Ops) CredReconcile(ctx context.Context, term int64) error {
	if o.Creds == nil {
		return nil
	}
	// The pass carries the term of the leader as the fence of every call it makes: a server refuses the calls of a leader whose term was overtaken (M1 of the review).
	_, err := o.Creds.Reconcile(fence.With(ctx, fence.Token{Task: CredReconcileFenceTask, Epoch: term}))
	return err
}

// CredCheckRoles is the hourly check of the database roles that can read the files of the store.
func (o *Ops) CredCheckRoles(ctx context.Context) error {
	if o.Creds == nil {
		return nil
	}
	return o.Creds.CheckRoles(ctx)
}

// CredAudit writes an event of the store to the audit log: the id, the kind, the owner, the generation, the servers, the actor and a result code. Nothing else
// is in it: never a value, a derived number or a host name beyond the saved names.
func (o *Ops) CredAudit(ctx context.Context, e credsvc.Event) {
	if o.Audit == nil {
		return
	}
	details := map[string]any{"result": e.Result}
	if e.Kind != "" {
		details["kind"] = string(e.Kind)
	}
	if e.Owner.ID != "" {
		details["owner"] = e.Owner.Kind + ":" + e.Owner.ID
	}
	if e.Gen != 0 {
		details["generation"] = e.Gen
	}
	if len(e.Servers) > 0 {
		details["servers"] = e.Servers
	}
	if e.TaskID != 0 {
		details["taskId"] = e.TaskID
	}
	if len(e.IDs) > 0 {
		details["secretIds"] = e.IDs
	}
	if e.Detail != "" {
		details["detail"] = e.Detail
	}
	actor, source := e.Actor, "rest"
	if actor == "" || actor == "system" {
		actor, source = "system", "system"
	}
	outcome := audit.OutcomeSuccess
	switch e.Result {
	case "ok", "server_removed_ok", "server_removed_not_reached":
	default:
		outcome = audit.OutcomeFailure
	}
	o.Audit(ctx, audit.Event{Actor: actor, Source: source, Action: e.Action, ResourceType: "secret", ResourceID: e.ID, Outcome: outcome, Details: details})
}
