// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// ErrNoStore is 422 unsupported_operation: this server has no shared credential store (it cannot write the keys of a repository).
var ErrNoStore = fmt.Errorf("%w: the store of the credentials is not available on this server", ErrUnsupported)

func (s *Service) needStore() error {
	if s.Creds == nil || s.Source == nil {
		return ErrNoStore
	}
	return nil
}

// storeProblem turns what the shared store answers into what this package's callers know: a server that did not take the keys is a repository that is not ready.
func storeProblem(err error) error {
	var se *credsvc.ServersError
	switch {
	case errors.As(err, &se):
		named := make([]string, 0, len(se.Servers))
		for _, sv := range se.Servers {
			if r := se.Reason(sv); r != "" {
				sv += " " + r
			}
			named = append(named, sv)
		}
		return fmt.Errorf("%w: the keys did not reach every server (%v): the store sends them again every minute", ErrUnreachable, named)
	case errors.Is(err, credsvc.ErrKindUnavailable):
		return ErrNoStore
	}
	return err
}

// A server that has just restarted may refuse or not answer the push of a key for a few seconds (its control plane is not level with the leader yet); a repository that is
// being made is dropped when its key does not reach every server, so the push is tried again a few times before the repository is refused.
const (
	keyPushAttempts = 4
	keyPushWait     = 8 * time.Second
)

// retryServers runs f again, up to attempts times in all and wait apart, while it fails because servers did not take what it pushed (*credsvc.ServersError); any other
// result, and the end of ctx, stop it.
func retryServers(ctx context.Context, attempts int, wait time.Duration, f func() error) error {
	var err error
	for i := 0; i < attempts; i++ {
		if err = f(); err == nil {
			return nil
		}
		var se *credsvc.ServersError
		if !errors.As(err, &se) || i == attempts-1 {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
	}
	return err
}

// OwnerProvider is what the shared store asks of the backup repositories (credsvc.OwnerProvider): the binding that a repository's record carries for each of its
// secrets, and the references that make a secret undeletable while its repository exists.
func (s *Service) OwnerProvider() credsvc.OwnerProvider { return ownerProvider{s} }

type ownerProvider struct{ s *Service }

func (o ownerProvider) Binding(ctx context.Context, ownerID string, kind secretstore.Kind) (secretstore.Binding, error) {
	id, err := strconv.ParseInt(ownerID, 10, 64)
	if err != nil {
		return nil, credsvc.ErrNotFound
	}
	var row catalog.Repository
	if err := o.s.Sys(ctx, func(c *pgx.Conn) error {
		var e error
		row, e = catalog.GetRepository(ctx, c, id)
		return e
	}); err != nil {
		return nil, err
	}
	switch kind {
	case secretstore.KindBackupS3:
		spec, err := jobs.SpecOf(row, o.s.ClusterID())
		if err != nil || spec.S3 == nil {
			return nil, credsvc.ErrOwnerBinding
		}
		return repocreds.S3Binding(repocreds.PlaceOf(spec.S3.Endpoint, spec.S3.Region, spec.S3.Bucket, spec.S3.PathStyle, spec.S3.CAPEM))
	case secretstore.KindBackupRepoKey:
		mode := modeOf(row)
		if mode == "none" {
			return nil, credsvc.ErrOwnerBinding
		}
		return repocreds.KeyBinding(id, mode), nil
	}
	return nil, credsvc.ErrOwnerBinding
}

func (o ownerProvider) References(ctx context.Context, secretID string) ([]credsvc.OwnerRef, error) {
	var out []credsvc.OwnerRef
	err := o.s.Sys(ctx, func(c *pgx.Conn) error {
		rows, err := catalog.ListRepositories(ctx, c)
		for _, r := range rows {
			if r.S3SecretID == secretID || r.KeySecretID == secretID {
				out = append(out, credsvc.OwnerRef{Kind: repocreds.OwnerKind, ID: strconv.FormatInt(r.ID, 10)})
			}
		}
		return err
	})
	return out, err
}
