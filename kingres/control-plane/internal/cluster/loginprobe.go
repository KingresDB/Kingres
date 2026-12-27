// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"context"
	"errors"
	"fmt"
	"os/user"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// RunningInstances lists the instances of this server whose PostgreSQL runs. An instance that holds no rules of its own (a standby) is given the current ones
// first, so that its files say what the rules say, whether it runs or not.
func (s *Service) RunningInstances(ctx context.Context) ([]int, error) {
	u, err := user.Current()
	if err != nil {
		return nil, err
	}
	writable := map[int]bool{}
	for _, id := range s.WritableIDs() {
		writable[id] = true
	}
	var out []int
	for _, li := range s.LocalInstances() {
		if li.Unfinished {
			// the directory of a standby whose copy is being made holds no database cluster yet, which pg_ctl reports as an error: nothing runs there, and the copy
			// replaces its files
			up, err := s.mgr.RunningOrUnfinishedCopy(ctx, li.ID)
			if err != nil {
				return nil, err
			}
			if !up {
				continue
			}
		}
		if !writable[li.ID] {
			if _, err := s.mgr.SyncAccess(ctx, s.AccessSourceID(), li.ID, u.Username); err != nil {
				return nil, fmt.Errorf("cluster: the access rules of instance %d: %w", li.ID, err)
			}
		}
		up, err := s.mgr.Running(ctx, li.ID)
		if err != nil {
			return nil, err
		}
		if up {
			out = append(out, li.ID)
		}
	}
	return out, nil
}

// ReloadInstance makes an instance of this server read its configuration files again.
func (s *Service) ReloadInstance(ctx context.Context, id int) error { return s.mgr.Reload(ctx, id) }

// LoginRefused tries to log the role in to the database over the socket of the instance and says whether pg_hba.conf rejected it: proof that the postmaster of
// the instance has read a reject rule that covers it. A login that fails in any other way is not such a proof.
func (s *Service) LoginRefused(ctx context.Context, id int, db, role string) (bool, error) {
	sock, err := s.mgr.SocketDir(id)
	if err != nil {
		return false, err
	}
	cfg, err := pgx.ParseConfig("")
	if err != nil {
		return false, err
	}
	cfg.Host, cfg.Port, cfg.Database, cfg.User = filepath.ToSlash(sock), uint16(s.portOf(id)), db, role //nolint:gosec // port validated by the configuration
	cfg.Password, cfg.TLSConfig, cfg.Fallbacks = "", nil, nil
	cfg.ConnectTimeout = 10 * time.Second
	c, err := pgx.ConnectConfig(ctx, cfg)
	if err == nil {
		_ = c.Close(context.WithoutCancel(ctx))
		return false, nil
	}
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		return false, fmt.Errorf("cluster: trying a login on instance %d: %w", id, err)
	}
	// a rejecting line is reported by ClientAuthentication itself; a method that fails is reported by auth_failed, whatever the language of the message
	return pe.Code == "28000" && pe.Routine == "ClientAuthentication", nil
}
