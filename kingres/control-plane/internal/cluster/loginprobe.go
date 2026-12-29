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

// DoorCheckRole is the user name of the logins that prove a private database shut. No role of the name is needed: the rules refuse the login before the role is
// looked up. The refusal is written into the PostgreSQL log of the instance, and the name says there that it is this check and not somebody who tried to get in.
const DoorCheckRole = "kingres_shut_check"

type doorKey struct {
	id int
	db string
}

// LoginRefused tries to log in to the database over the socket of the instance, as DoorCheckRole, and says whether pg_hba.conf rejected it: proof that the
// postmaster of the instance has read a reject rule that covers it. A login that fails in any other way is not such a proof.
//
// Every step and every pass of an incoming transfer asks for the proof, a failing stream every few seconds. A proof that was made is not made again while the
// postmaster and the pg_hba.conf of the instance are the same (instance.Manager.DoorStamp), so the log of the instance does not fill with refusals.
func (s *Service) LoginRefused(ctx context.Context, id int, db string) (bool, error) {
	key := doorKey{id: id, db: db}
	stamp, stamped := s.mgr.DoorStamp(id, db)
	if had, ok := s.doorProved.Load(key); stamped && ok && had == stamp {
		return true, nil
	}
	s.doorProved.Delete(key)
	sock, err := s.mgr.SocketDir(id)
	if err != nil {
		return false, err
	}
	cfg, err := pgx.ParseConfig("")
	if err != nil {
		return false, err
	}
	cfg.Host, cfg.Port, cfg.Database, cfg.User = filepath.ToSlash(sock), uint16(s.portOf(id)), db, DoorCheckRole //nolint:gosec // port validated by the configuration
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
	refused := pe.Code == "28000" && pe.Routine == "ClientAuthentication"
	// kept only when nothing moved while the login was tried
	if after, ok := s.mgr.DoorStamp(id, db); refused && stamped && ok && after == stamp {
		s.doorProved.Store(key, stamp)
	}
	return refused, nil
}
