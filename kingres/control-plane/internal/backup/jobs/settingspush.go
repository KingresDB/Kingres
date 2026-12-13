// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"log/slog"
	"sync"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/enable"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
)

// The settings that the helper of the archive reads reach every server through the file of the server (design 9.2 and 7): the leader writes it again when a setting changes,
// and a server that was down at that moment, or joined later, takes it when the leader next tries (the tick of the schedules, about once a minute). Per-server overrides
// (design 7) are laid over the cluster value for each server separately.

// SettingsPeers is what the push needs of the servers.
type SettingsPeers interface {
	StatePutPeers
	Servers(ctx context.Context) ([]string, error)
}

// SettingsPusher sends the file of the archive to every server, and again to the servers that did not take it. The zero value is not usable; fill the fields.
type SettingsPusher struct {
	Peers   SettingsPeers
	DataDir string
	// Load reads whether backup is on, the settings of the cluster and the overrides of the servers.
	Load func(ctx context.Context) (on bool, st settings.Settings, over map[string]settings.ServerOverride, err error)
	Log  *slog.Logger

	mu sync.Mutex
	// pushed holds the servers that took the file since the last change of the settings (and since this leader started).
	pushed map[string]bool
}

func (p *SettingsPusher) log() *slog.Logger {
	if p.Log != nil {
		return p.Log
	}
	return slog.Default()
}

// ServerFile is the file of the archive of one server: the file of this server with the settings of the cluster laid over it and the override of the server over those.
func ServerFile(base enable.ServerConfig, st settings.Settings, o settings.ServerOverride) (enable.ServerConfig, error) {
	eff, err := o.Apply(st)
	if err != nil {
		return base, err
	}
	cfg := base
	if c := st.Archive.Compression; c == settings.CompressionGzip || c == settings.CompressionNone {
		cfg.Compression = c
	}
	cfg.CompressionLvl, cfg.DeadlineSeconds, cfg.Tunables = st.Archive.CompressionLevel, st.Archive.HelperDeadlineSecs, enable.TunablesOf(eff)
	cfg.TimeoutSeconds = eff.Archive.TimeoutSeconds // archive_timeout (issue 72); the switcher applies it to the instances
	return cfg, nil
}

// Changed is called after the settings or an override changed: every server gets the file again, now.
func (p *SettingsPusher) Changed(ctx context.Context) {
	p.mu.Lock()
	p.pushed = map[string]bool{}
	p.mu.Unlock()
	p.Sync(ctx)
}

// Sync sends the file to the servers that did not take it since the last change (all of them after the leader started); a server that cannot be reached is tried again at the
// next call. Nothing happens while backup is off or this server has no file of its own.
func (p *SettingsPusher) Sync(ctx context.Context) {
	servers, err := p.Peers.Servers(ctx)
	if err != nil {
		p.log().Warn("the settings of the archive could not be sent: the servers could not be listed", "error", err)
		return
	}
	p.mu.Lock()
	if p.pushed == nil {
		p.pushed = map[string]bool{}
	}
	var todo []string
	for _, s := range servers {
		if !p.pushed[s] {
			todo = append(todo, s)
		}
	}
	p.mu.Unlock()
	if len(todo) == 0 {
		return
	}
	on, st, over, err := p.Load(ctx)
	if err != nil || !on {
		return
	}
	base, err := enable.ReadServerConfig(p.DataDir)
	if err != nil {
		return
	}
	for _, s := range todo {
		cfg, err := ServerFile(base, st, over[s])
		if err != nil {
			// not tried again until a setting changes: a retry would fail the same way, once a minute
			p.log().Warn("the override of a server does not validate against the settings of the cluster; the server was left as it is", "server", s, "error", err)
			p.mu.Lock()
			p.pushed[s] = true
			p.mu.Unlock()
			continue
		}
		if err := p.Peers.PutState(ctx, s, cfg); err != nil {
			p.log().Warn("a server did not take the settings of the archive; it is tried again", "server", s, "error", err)
			continue
		}
		p.mu.Lock()
		p.pushed[s] = true
		p.mu.Unlock()
	}
}
