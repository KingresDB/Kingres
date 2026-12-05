// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native

import (
	"context"
	"io"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// Sweep implements engine.Engine (design 10.2): the objects of a backup that never got its complete marker are removed, once nothing has written to them since olderThan.
// A backup that failed in this process removed its own objects at once; this is for what a crash, a lost job or a leader that changed left behind.
func (e *Engine) Sweep(ctx context.Context, r engine.Repository, olderThan time.Time) ([]engine.Swept, error) {
	st, err := e.Store(r)
	if err != nil {
		return nil, err
	}
	lins, err := repo.Lineages(ctx, st)
	if err != nil {
		return nil, err
	}
	var out []engine.Swept
	for _, l := range lins {
		gone, _, err := repo.SweepIncompleteBefore(ctx, st, l, nil, olderThan)
		for _, g := range gone {
			out = append(out, engine.Swept{GroupID: l.GroupID, SystemIdentifier: l.SystemIdentifier, Label: g})
		}
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// WriteObject implements engine.Engine.
func (e *Engine) WriteObject(ctx context.Context, r engine.Repository, key string, body io.Reader) error {
	st, err := e.Store(r)
	if err != nil {
		return err
	}
	_, err = st.Put(ctx, key, body, repo.PutOptions{})
	return err
}

// OpenStore implements engine.Engine.
func (e *Engine) OpenStore(r engine.Repository) (repo.Store, error) { return e.Store(r) }

// SwitchWAL implements engine.Engine: the error is the answer of the instance (a standby cannot switch, and says so).
func (e *Engine) SwitchWAL(ctx context.Context, inst engine.InstanceRef) error {
	c, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	conn, err := e.connect(c, inst)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	_, err = conn.Exec(c, `SELECT pg_switch_wal()`)
	return err
}
