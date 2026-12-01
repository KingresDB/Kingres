// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/switcher"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// switchServer is the server of the switch-on of backup (internal/backup/switcher): the instance manager, the roles of the instances and their system identifiers.
type switchServer struct {
	*instance.Manager
	svc *cluster.Service
}

func (s switchServer) Locals() []switcher.Local {
	var out []switcher.Local
	for _, li := range s.svc.LocalInstances() {
		out = append(out, switcher.Local{ID: li.ID, Group: int(li.Role.Group), Primary: li.Role.Writable(), Unfinished: li.Unfinished})
	}
	return out
}

func (s switchServer) SystemIdentifier(ctx context.Context, id int) (string, error) {
	cd, err := s.Manager.ControlData(ctx, id)
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(cd["Database system identifier"])
	if v == "" {
		return "", errors.New("pg_controldata gives no system identifier")
	}
	return v, nil
}

// pendingSettings lists the settings of a running instance that wait for a restart; an instance that is not running has none to report (it takes the block when it starts).
func pendingSettings(svc *cluster.Service) func(ctx context.Context, id int) ([]string, error) {
	return func(ctx context.Context, id int) ([]string, error) {
		if up, err := svc.Manager().Running(ctx, id); err != nil || !up {
			return nil, err
		}
		c, err := svc.InstanceConn(ctx, id, "postgres")
		if err != nil {
			return nil, err
		}
		defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
		rows, err := c.Query(ctx, `SELECT name::text FROM pg_settings WHERE pending_restart ORDER BY name`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				return nil, err
			}
			out = append(out, n)
		}
		return out, rows.Err()
	}
}

// cancelBackupTasks cancels the unfinished backup tasks of the feature except the one given (the switch-off that asks).
func cancelBackupTasks(eng func() *task.Engine) func(ctx context.Context, except int64) (int, error) {
	return func(ctx context.Context, except int64) (int, error) {
		e := eng()
		if e == nil {
			return 0, nil
		}
		ts, err := e.List(ctx, 500)
		if err != nil {
			return 0, err
		}
		n := 0
		for _, t := range ts {
			if t.ID == except || !strings.HasPrefix(t.Kind, "backup.") || !t.State.Active() {
				continue
			}
			if err := e.Cancel(ctx, t.ID); err != nil {
				return n, err
			}
			n++
		}
		return n, nil
	}
}
