// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"errors"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
)

// Peers is what the tasks need of the cluster: which servers there are, where the primary of each group runs, and the three things a server does for a task.
type Peers interface {
	// Servers lists the active servers of the cluster.
	Servers(ctx context.Context) ([]string, error)
	// Primaries says which server runs the primary of each group.
	Primaries(ctx context.Context) (map[int]string, error)
	// Probe asks a server to probe the repository.
	Probe(ctx context.Context, server string, req ProbeRequest) (engine.ProbeResult, error)
	// Start asks a server to take a backup of the primary of a group (it answers the running job when the key is known).
	Start(ctx context.Context, server string, req RunRequest) (RunStatus, error)
	// Status reads (and, with Cancel, ends) a job on a server.
	Status(ctx context.Context, server string, req StatusRequest) (RunStatus, error)
}

// Topology reads the servers and the primaries of the groups from the catalogue.
type Topology interface {
	Servers(ctx context.Context) ([]string, error)
	Primaries(ctx context.Context) (map[int]string, error)
}

// Caller is the client of the internal API (peerclient.Client.Do).
type Caller func(ctx context.Context, server, method, path string, in, out any) error

// Dispatcher is the Peers of a server: a call for this server goes straight to its Worker, a call for another one goes over the internal API.
type Dispatcher struct {
	Self     string
	Worker   *Worker
	Call     Caller
	Topology Topology
}

var _ Peers = (*Dispatcher)(nil)

// Servers implements Peers.
func (d *Dispatcher) Servers(ctx context.Context) ([]string, error) { return d.Topology.Servers(ctx) }

// Primaries implements Peers.
func (d *Dispatcher) Primaries(ctx context.Context) (map[int]string, error) {
	return d.Topology.Primaries(ctx)
}

func (d *Dispatcher) remote(server string) error {
	if d.Call == nil {
		return errors.New("this server has no connection to " + server)
	}
	return nil
}

// Probe implements Peers.
func (d *Dispatcher) Probe(ctx context.Context, server string, req ProbeRequest) (engine.ProbeResult, error) {
	if server == d.Self {
		return d.Worker.Probe(ctx, req)
	}
	var out engine.ProbeResult
	if err := d.remote(server); err != nil {
		return out, err
	}
	err := d.Call(ctx, server, "POST", PathProbe, req, &out)
	return out, err
}

// Start implements Peers.
func (d *Dispatcher) Start(ctx context.Context, server string, req RunRequest) (RunStatus, error) {
	if server == d.Self {
		return d.Worker.Start(ctx, req)
	}
	var out RunStatus
	if err := d.remote(server); err != nil {
		return out, err
	}
	err := d.Call(ctx, server, "POST", PathRun, req, &out)
	return out, err
}

// Status implements Peers.
func (d *Dispatcher) Status(ctx context.Context, server string, req StatusRequest) (RunStatus, error) {
	if server == d.Self {
		return d.Worker.Status(req), nil
	}
	var out RunStatus
	if err := d.remote(server); err != nil {
		return out, err
	}
	err := d.Call(ctx, server, "POST", PathStatus, req, &out)
	return out, err
}
