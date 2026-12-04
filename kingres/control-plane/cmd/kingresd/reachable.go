// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"path/filepath"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
)

// probeTTL is how long the result of the probes of the instance is kept: peers ask for the leader every second or so, and a probe is a connection with
// an authentication.
const probeTTL = 1500 * time.Millisecond

// anyProbeFails reports whether one of the probes fails; they run in the given order and the first failure ends the run, so a route is probed only when
// the ones before it answered. The instance counts as reachable only when it answers on every route that kingresd reads the catalog by. The service
// connection of this server goes over the unix socket, the store (the leader, the sign-in) over the TCP address of the system DSN; an instance that had
// lost its TCP address to a port that was in use (PostgreSQL only warns) passed the first and failed the second, so that the server answered "not the
// leader" (403, which the leader's tasks do not repeat) when it did not know the leader, instead of "not yet" (503).
func anyProbeFails(ctx context.Context, probes ...func(context.Context) error) bool {
	for _, p := range probes {
		if p(ctx) != nil {
			return true
		}
	}
	return false
}

// catalogRouteProbe connects to the system database by the DSN the store uses (and disconnects at once).
func catalogRouteProbe(dsn func() string) func(context.Context) error {
	return func(ctx context.Context) error {
		cfg, err := pgx.ParseConfig(dsn())
		if err != nil {
			return err
		}
		cluster.SafeSession(cfg)
		c, err := pgx.ConnectConfig(ctx, cfg)
		if err != nil {
			return err
		}
		return c.Close(context.WithoutCancel(ctx))
	}
}

// probeCache keeps the answer of f for ttl, or until the key changes (the system DSN: a promotion of the map group moves it); callers that come while it is computed wait for it and share it.
type probeCache struct {
	mu  sync.Mutex
	at  time.Time
	val bool
	key string
	ttl time.Duration
	now func() time.Time
}

func (c *probeCache) get(key string, f func() bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	if !c.at.IsZero() && c.key == key && now().Sub(c.at) < c.ttl {
		return c.val
	}
	c.val, c.key = f(), key
	c.at = now()
	return c.val
}

// availability decides whether this server cannot serve for a reason that ends by itself (internalapi.Backend.Unavailable): its instance waits for its
// group lease, is not running, or does not answer on a route the catalog is read by.
type availability struct {
	waiting func() bool
	running func(ctx context.Context) (bool, error)
	// socket and tcp are the two routes; tcp is probed only when socket answered.
	socket, tcp func(ctx context.Context) error
	// dsn is the system DSN, the key of the cache.
	dsn   func() string
	cache probeCache
}

func newAvailability(d internalDeps) *availability {
	return &availability{
		waiting: func() bool {
			return lease.Waiting(filepath.Join(d.dataDir, leaseDirName), d.svc.SystemInstance().Role.Group)
		},
		running: func(ctx context.Context) (bool, error) {
			return d.svc.Manager().Running(ctx, d.svc.SystemInstance().ID)
		},
		socket: func(ctx context.Context) error {
			c, err := d.svc.SystemConn(ctx)
			if err != nil {
				return err
			}
			return c.Close(context.WithoutCancel(ctx))
		},
		tcp:   catalogRouteProbe(d.svc.SystemDSN),
		dsn:   d.svc.SystemDSN,
		cache: probeCache{ttl: probeTTL},
	}
}

func (a *availability) unavailable() bool {
	if a.waiting() {
		return true
	}
	// The instance is not (yet) running: right after the lease was won it is starting.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if running, err := a.running(ctx); err == nil && !running {
		return true
	}
	// Running but not accepting connections yet (starting, recovering), or not on every route: the catalog cannot be read.
	key := ""
	if a.dsn != nil {
		key = a.dsn()
	}
	return a.cache.get(key, func() bool { return anyProbeFails(ctx, a.socket, a.tcp) })
}
