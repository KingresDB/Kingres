// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The credentials of a repository (design 8.5 and 17, and ADR 0067): the access keys of an S3 bucket and the key of an encrypted repository are two secrets of the shared
// credential store (kinds backup.s3 and backup.repokey). The leader writes them to every server through the store (stage, check, activate), so this package has no call
// that carries a secret and no secret in the input of a task: the task below only asks the store which servers hold the active generation and records the answer.

// The task kind and its subject.
const (
	KindCredentials    = "backup.repository.credentials"
	SubjectCredentials = "repository-credentials"
)

// CredentialsInput is the input of backup.repository.credentials: the repository and the number of its key change that is to be on every server, never a key.
type CredentialsInput struct {
	RepositoryID int64 `json:"repositoryId"`
	Generation   int64 `json:"generation"`
}

// CredentialServer is what the task found on one server; state is ok, missing, older or unreachable.
type CredentialServer struct {
	ServerID   string `json:"serverId"`
	State      string `json:"state"`
	Generation int64  `json:"generation,omitempty"`
	Error      string `json:"error,omitempty"`
}

// SecretServers says which servers of the audience of a secret hold its active generation, from the reports of the servers (credsvc.Service.Get): the states are those of
// the store (ok, behind, missing, unreadable, bindingMismatch, unreachable, staged).
type SecretServers func(ctx context.Context, secretID string) ([]CredentialServer, error)

func (t *Tasks) credentialsDefinition() task.Definition {
	return task.Definition{Kind: KindCredentials, Steps: []task.Step{{Name: "Check that every server holds the credentials", Interruptible: true, Run: t.credentialsStep}}}
}

func (t *Tasks) credentialsStep(ctx context.Context, env *task.Env) error {
	var in CredentialsInput
	if err := decode(env, &in); err != nil {
		return err
	}
	if t.SecretServers == nil {
		return fail("unsupported_operation", "this server cannot check the credentials of a repository")
	}
	row, _, err := t.loadRepository(ctx, in.RepositoryID)
	if err != nil {
		return err
	}
	ids := []string{}
	for _, id := range []string{row.S3SecretID, row.KeySecretID} {
		if id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return fail("credentials_missing", "the repository has no credentials: set them")
	}
	merged := map[string]CredentialServer{}
	for _, id := range ids {
		states, err := t.SecretServers(ctx, id)
		if err != nil {
			return fail("credentials_missing", "the state of the credentials of the repository cannot be read: set them again")
		}
		for _, s := range states {
			cur, seen := merged[s.ServerID]
			if !seen || (cur.State == "ok" && s.State != "ok") {
				if s.State == "behind" {
					s.State = "older"
				}
				merged[s.ServerID] = s
			}
		}
	}
	servers := make([]CredentialServer, 0, len(merged))
	for _, s := range merged {
		servers = append(servers, s)
	}
	sort.Slice(servers, func(i, j int) bool { return servers[i].ServerID < servers[j].ServerID })
	if err := t.Sys(ctx, func(c *pgx.Conn) error { return catalog.RecordCredentialServers(ctx, c, in.RepositoryID, servers) }); err != nil {
		return fmt.Errorf("recording which servers hold the credentials: %w", err)
	}
	var bad []string
	for _, s := range servers {
		if s.State != "ok" {
			bad = append(bad, s.ServerID+" ("+s.State+")")
		}
	}
	if len(bad) > 0 {
		_ = env.SetDetail(ctx, fmt.Sprintf("the credentials are not on every server: %v", bad))
		return fail("credentials_missing", "the credentials did not reach %v: the store pushes them again every minute; look at the stored secrets of the console", bad)
	}
	_ = env.SetDetail(ctx, fmt.Sprintf("the credentials are on %d servers", len(servers)))
	return nil
}
