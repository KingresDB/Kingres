// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/switcher"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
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

// sharedWAL says whether the WAL of an instance is on the shared WAL device of phase 20: its recorded settings name a WAL root. An instance whose settings cannot be read is
// taken to be on it, so that the administrator is asked rather than the risk skipped.
func sharedWAL(svc *cluster.Service) func(id int) bool {
	return func(id int) bool {
		s, err := svc.Manager().Settings(id)
		return err != nil || s.WalRoot != ""
	}
}

// defaultMaxWalSize is the max_wal_size that the console writes unless an administrator changed it (1 GiB), as in the WAL move of internal/ops.
const defaultMaxWalSize = int64(1) << 30

// walSpaceOf reads the shared WAL device of this server for the instances on it: the room left, and the size of phase 20's formula for them without the allowance of
// backup (every instance writes max_wal_size, and a primary may be held back by the slot of one standby; the margin of the logical slot is in the formula) and with the term of the
// live transfer (live, ops.WalAllowanceBytes: the same figure that the WAL move, the Configuration warning and the disk alert add). The term of backup is not here: the callers add
// it from archive.walAllowanceSegments, so the two terms stay disjoint. A live term that cannot be read is an error, as the check must not pass on a figure it did not read. check is
// the check of the WAL root of this machine.
func walSpaceOf(ctx context.Context, check func(walcheck.Options) walcheck.Result, host string, slotLimit int64, live func(ctx context.Context, host string) (int64, error), onDevice []switcher.Local) (switcher.WalSpace, error) {
	r := check(walcheck.Options{Path: walcheck.Root, ServerID: host})
	if r.MountSource == "" && r.FreeBytes == 0 {
		if f, bad := r.First(); bad {
			return switcher.WalSpace{}, errors.New(f.Text)
		}
		return switcher.WalSpace{}, errors.New("the WAL root " + walcheck.Root + " cannot be read")
	}
	need := make([]walcheck.InstanceNeed, 0, len(onDevice))
	for _, l := range onDevice {
		n := walcheck.InstanceNeed{MaxWalSizeBytes: defaultMaxWalSize}
		if l.Primary {
			n.Standbys = 1
		}
		need = append(need, n)
	}
	var extra int64
	if live != nil {
		var err error
		if extra, err = live(ctx, host); err != nil {
			return switcher.WalSpace{}, fmt.Errorf("the WAL allowance of the live transfers cannot be read: %w", err)
		}
	}
	return switcher.WalSpace{Device: strings.TrimSpace(r.MountSource + " " + r.FsType), FreeBytes: r.FreeBytes, NeedBytes: walcheck.NeedBytes(need, slotLimit, nil) + extra}, nil
}

// walSpace is walSpaceOf for the WAL root of this machine.
func walSpace(host string, o *ops.Ops) func(context.Context, []switcher.Local) (switcher.WalSpace, error) {
	local := walcheck.NewLocal()
	var live func(context.Context, string) (int64, error)
	if o != nil {
		live = o.WalAllowanceBytes
	}
	return func(ctx context.Context, onDevice []switcher.Local) (switcher.WalSpace, error) {
		return walSpaceOf(ctx, local.Check, host, config.DefaultHA().SlotLimitBytes, live, onDevice)
	}
}
