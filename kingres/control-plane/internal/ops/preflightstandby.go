// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
)

// The bounds of the preflight of the host of a standby (variables so that tests can shorten them).
var (
	standbyPreflightBound = time.Minute      // the whole preflight
	standbyCallBound      = 10 * time.Second // one read of one server
	standbyNotReadyBound  = 5 * time.Second  // how long one read repeats against a server that answers "not ready"
)

// PreflightStandbyHost is PreflightServer for the host of a standby that is about to be created (added or resumed). It does not wait for a server: a
// standby is created also while a server waits for its group lease, and that server may be waiting for exactly this standby (the old primary of the
// map group is started again only once the standbys of the group follow the new one), or for a rebuild that the same task runs after its creations.
// The wait of a task step for a server that answers "not ready" (peerclient.NotReadyBound, per call) would be spent once for every database. The whole preflight is bounded instead, and a server that could not be read is not asked again in the same
// run. What was not read is logged and is not refused; a server that answers is read and checked as by PreflightServer.
//
// A server that is added to the cluster is checked by PreflightServer, which keeps the wait: a server that is starting must still be checked there.
func (o *Ops) PreflightStandbyHost(ctx context.Context, server string) error {
	bounded, cancel := context.WithTimeout(fence.WithNotReadyBound(ctx, standbyNotReadyBound), standbyPreflightBound)
	defer cancel()
	return o.preflight(ctx, context.WithValue(bounded, unreadKey{}, &unreadServers{}), server)
}

// unreadServers are the servers that a run of the preflight of a standby host could not read.
type unreadServers struct {
	mu   sync.Mutex
	list []string
}

type unreadKey struct{}

func unreadOf(ctx context.Context) *unreadServers {
	u, _ := ctx.Value(unreadKey{}).(*unreadServers)
	return u
}

func (u *unreadServers) has(server string) bool {
	if u == nil {
		return false
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Contains(u.list, server)
}

// note remembers a server that does not answer or is not ready. An error that a server itself answers with says nothing about its other reads.
func (u *unreadServers) note(server string, err error) {
	if u == nil || !(errors.Is(err, peerclient.ErrNotReady) || errors.Is(err, peerclient.ErrUnreachable) || errors.Is(err, context.DeadlineExceeded)) {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if !slices.Contains(u.list, server) {
		u.list = append(u.list, server)
	}
}

func (u *unreadServers) names() []string {
	if u == nil {
		return nil
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.list)
}

// callContext is the context of one read of one server: in the preflight of a standby host it has its own bound, so that one server that hangs does
// not use up the time of the whole preflight.
func callContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if unreadOf(ctx) == nil {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, standbyCallBound)
}
