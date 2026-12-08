// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
)

// serverSettingsJSON is the shape of BackupServerSettings: the override of one server and what the server runs with.
func serverSettingsJSON(server string, o settings.ServerOverride, base settings.Settings) map[string]any {
	eff := base
	if e, err := o.Apply(base); err == nil {
		eff = e
	}
	return map[string]any{
		"serverId":  server,
		"overrides": o,
		"effective": map[string]int{
			"pushParallelism":             eff.Archive.PushParallelism,
			"rateLimitMegabytesPerSecond": eff.Backup.RateLimitMegabytesPerSec,
			"scratchMemoryMegabytes":      eff.Restore.ScratchMemoryMegabytes,
			"scratchReservePercent":       eff.Restore.ScratchReservePercent,
		},
	}
}

// SettingsDocument is getBackupSettings: the settings of the cluster and, for the servers that have one, the override (design 7: "with per-server overrides").
func (s *Service) SettingsDocument(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		st, err := catalog.LoadSettings(ctx, c)
		if err != nil {
			return err
		}
		all, err := catalog.LoadServerOverrides(ctx, c)
		if err != nil {
			return err
		}
		b, err := st.Marshal()
		if err != nil {
			return err
		}
		out = map[string]any{}
		if err := json.Unmarshal(b, &out); err != nil {
			return err
		}
		servers := map[string]any{}
		for id, o := range all {
			servers[id] = o
		}
		out["servers"] = servers
		return nil
	})
	return out, err
}

// ServerSettings reads the override of one server and the values it runs with.
func (s *Service) ServerSettings(ctx context.Context, server string) (map[string]any, error) {
	if err := s.knownServer(ctx, server); err != nil {
		return nil, err
	}
	var out map[string]any
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		st, err := catalog.LoadSettings(ctx, c)
		if err != nil {
			return err
		}
		all, err := catalog.LoadServerOverrides(ctx, c)
		if err != nil {
			return err
		}
		out = serverSettingsJSON(server, all[server], st)
		return nil
	})
	return out, err
}

func (s *Service) knownServer(ctx context.Context, server string) error {
	if s.Topology == nil {
		return ErrUnsupported
	}
	servers, err := s.Topology.Servers(ctx)
	if err != nil {
		return err
	}
	if !slices.Contains(servers, server) {
		return ErrNotFound
	}
	return nil
}

// SetServerSettings applies a PUT body to the override of one server (a number sets a value, null removes it) and answers the override and the values the server runs with. The
// servers are told through OnSettings, as for a change of the cluster settings; a server that cannot be reached has the value when it is back (the leader tries it again).
func (s *Service) SetServerSettings(ctx context.Context, server string, patch []byte) (map[string]any, error) {
	if err := s.knownServer(ctx, server); err != nil {
		return nil, err
	}
	var out map[string]any
	var st settings.Settings
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		tx, err := c.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		o, _, err := catalog.PatchServerOverride(ctx, tx, server, patch)
		if err != nil {
			return err
		}
		if st, err = catalog.LoadSettings(ctx, tx); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		out = serverSettingsJSON(server, o, st)
		return nil
	})
	var ve *settings.ValidationError
	if errors.As(err, &ve) || errors.Is(err, settings.ErrServerSetting) {
		return nil, &ValidationError{"settings", err.Error()}
	}
	if err == nil && s.OnSettings != nil {
		s.OnSettings(ctx, st)
	}
	return out, err
}
