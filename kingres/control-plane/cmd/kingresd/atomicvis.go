// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/atomicvis"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/membership"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/monitor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// Atomic visibility of distributed transactions (phase 8, part 1; not released; design phase8-atomic-visibility.md, seams phase8-av-seams.md). The control-plane core is
// internal/atomicvis; this file gives it the nodes of the catalog, the connections of this server, the internal call to the other servers, the system database and the
// alert table, and wires its tasks, its keeper job and its hook after a promotion. Nothing happens in a cluster whose primaries lack the objects of atomic visibility (capability.go): the status says
// so and every stage above "off" is refused.

// avDialer opens service connections to the instances of this server.
type avDialer struct{ svc *cluster.Service }

// Dial implements atomicvis.Dialer: the instance of a node of this server. The id of a node in the catalog is not the directory of its instance (the home instance of
// every server is directory 1 and the standbys are 100 and up, whichever node ids the catalog gave), so the instance is found by the port that the catalog records for
// the node: a port is unique on a server.
func (d avDialer) Dial(ctx context.Context, n atomicvis.Node, db string) (atomicvis.Conn, error) {
	id, ok := instanceOfPort(d.svc.LocalInstances(), n.Port, n.Primary)
	if !ok {
		return nil, fmt.Errorf("this server runs no finished instance on port %d that is a %s (node %d)", n.Port, map[bool]string{true: "primary", false: "standby"}[n.Primary], n.ID)
	}
	c, err := d.svc.InstanceConn(ctx, id, db)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// instanceOfPort is the directory id of the instance that listens on port; an instance whose copy is not finished has no port to dial and is never taken, and one whose
// role is not the role that the catalog gives the node (a primary is writable, a standby is not) is not that node.
func instanceOfPort(lis []cluster.LocalInstance, port int, primary bool) (int, bool) {
	if port <= 0 {
		return 0, false
	}
	for _, li := range lis {
		if li.Port == port && !li.Unfinished && li.Role.Writable() == primary {
			return li.ID, true
		}
	}
	return 0, false
}

// avTopology reads the nodes of the cluster from the catalog in the system database.
type avTopology struct {
	sys atomicvis.SysFunc
}

// Nodes implements atomicvis.Topology.
func (t avTopology) Nodes(ctx context.Context) ([]atomicvis.Node, error) {
	var out []atomicvis.Node
	err := t.sys(ctx, func(c *pgx.Conn) error {
		rows, err := c.Query(ctx, `SELECT node_id, group_id, host, port, role = 'primary' FROM kingres.node WHERE is_active ORDER BY node_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n atomicvis.Node
			if err := rows.Scan(&n.ID, &n.GroupID, &n.Host, &n.Port, &n.Primary); err != nil {
				return err
			}
			out = append(out, n)
		}
		return rows.Err()
	})
	return out, err
}

// avParts is what main keeps of atomic visibility.
type avParts struct {
	svc *atomicvis.Service
}

// newAtomicVisibility builds the service and registers the internal call that answers for the nodes of this server. The task definitions, the job of the manager
// leader's scheduler and the failover hook are added by the caller.
func newAtomicVisibility(svc *cluster.Service, self string, log *slog.Logger, members *membership.Manager, opsSvc *ops.Ops, calls *callTable, auditEv func(context.Context, audit.Event)) *avParts {
	sys := atomicvis.SysFunc(func(ctx context.Context, f func(c *pgx.Conn) error) error {
		c, err := svc.ServiceConn(ctx, sysdb.Database)
		if err != nil {
			return err
		}
		defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
		return f(c)
	})
	local := &atomicvis.PGExt{Dialer: avDialer{svc: svc}}
	var ext atomicvis.Ext = local
	if members != nil && members.Client != nil {
		ext = &atomicvis.Remote{Self: self, Local: local, Call: members.Client.Do}
	}
	store := atomicvis.PGStore{Sys: sys}
	s := atomicvis.New(atomicvis.Config{
		Ext: ext, Topology: avTopology{sys: sys}, Store: store, InstanceDB: sysdb.Database, StartTask: opsSvc.StartTask, Audit: auditEv, Log: log.With("component", "atomic-visibility"),
		TaskOf: func(ctx context.Context, db string) (int64, bool, error) {
			var id int64
			var found bool
			err := sys(ctx, func(c *pgx.Conn) error {
				err := c.QueryRow(ctx, `SELECT id FROM kingres_cp.task WHERE kind = $1 AND subject_type = $2 AND subject_id = $3 AND state IN ('pending', 'running', 'paused') ORDER BY id DESC LIMIT 1`,
					atomicvis.KindSetMode, atomicvis.SubjectType, db).Scan(&id)
				if errors.Is(err, pgx.ErrNoRows) {
					return nil
				}
				found = err == nil
				return err
			})
			return id, found, err
		},
	})
	if calls != nil {
		agent := &atomicvis.Agent{Ext: local, Self: self}
		seen := &avSwallowed{}
		calls.Register(atomicvis.CallKey, func(ctx context.Context, _ string, body []byte) (any, error) {
			res, err := agent.Handle(ctx, body)
			switch {
			case err == nil:
				return res, nil
			case errors.Is(err, atomicvis.ErrBadCall):
				return nil, &internalapi.CallError{Status: http.StatusBadRequest, Code: "av_bad_call", Message: err.Error()}
			}
			if u, bad := extguard.IsUntrusted(err); bad {
				log.Error("atomic visibility: a call was refused, the schema of the extension cannot be trusted", "error", u)
			} else {
				// The caller only learns that the node could not be asked; the reason stays on this server, once per change of the text and again after avSwallowedEvery.
				seen.log(log, err)
			}
			return nil, &internalapi.CallError{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "The node could not be asked."}
		})
	}
	return &avParts{svc: s}
}

// promotedHook is the hook of the failover runner: a promoted group is not ready unless the failover proved that it was complete.
func (p *avParts) promotedHook(ctx context.Context, pr failover.Promoted) error {
	return p.svc.GroupPromoted(ctx, atomicvis.Promotion{
		GroupID:        pr.Group,
		NewPrimary:     atomicvis.Node{ID: pr.NodeID, GroupID: pr.Group, Host: pr.Server, Primary: true},
		ProvedComplete: pr.ProvedComplete,
	})
}

// beforePromoteHook is the step before a promotion that the failover cannot prove complete: not ready is stored and pushed first.
func (p *avParts) beforePromoteHook(ctx context.Context, pr failover.Promoted) error {
	return p.svc.BeforePromotion(ctx, atomicvis.Promotion{
		GroupID:    pr.Group,
		NewPrimary: atomicvis.Node{ID: pr.NodeID, GroupID: pr.Group, Host: pr.Server, Primary: true},
	})
}

// schedulerJob is the keeper as a job of the manager leader's scheduler; it reconciles the conditions of each pass with the alert table (scope "cluster").
func (p *avParts) schedulerJob(svc *cluster.Service) scheduler.Job {
	return p.svc.Job(10*time.Second, func(ctx context.Context, conds []monitor.Condition, ev map[string]bool) error {
		c, err := svc.ServiceConn(ctx, sysdb.Database)
		if err != nil {
			return err
		}
		defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
		return monitor.ReconcileScope(ctx, c, "cluster", conds, ev, time.Now())
	})
}

// avSwallowedEvery is how long the same class of reason of a refused call is not logged again; avSwallowedPerMinute is the most lines of this log in a minute, whatever the
// reasons; avSwallowedClasses bounds the memory.
const (
	avSwallowedEvery     = 10 * time.Minute
	avSwallowedPerMinute = 6
	avSwallowedClasses   = 64
	avSwallowedMaxRunes  = 300
)

// avSwallowed logs the reason that the handler of the internal call keeps from the caller (the answer says only that the node could not be asked). The text of an error
// of the local connection or the extension names the socket, the database and the object, never a password; the connection string is not in it. Reasons are told by their
// class (the text without its digits: a port, a node id or a timestamp does not make a new reason), one class is logged once and again after avSwallowedEvery, and the
// whole log is capped per minute, because the keeper asks every node every few seconds.
type avSwallowed struct {
	mu          sync.Mutex
	last        map[string]time.Time
	windowStart time.Time
	inWindow    int
}

// avClass is the text of an error without its digits.
func avClass(text string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return -1
		}
		return r
	}, text)
}

func (a *avSwallowed) log(log *slog.Logger, err error) {
	text := err.Error()
	if r := []rune(text); len(r) > avSwallowedMaxRunes {
		text = string(r[:avSwallowedMaxRunes])
	}
	class := avClass(text)
	now := time.Now()
	a.mu.Lock()
	if a.last == nil {
		a.last = map[string]time.Time{}
	}
	prev, seen := a.last[class]
	fresh := !seen || now.Sub(prev) >= avSwallowedEvery
	if fresh {
		if now.Sub(a.windowStart) >= time.Minute {
			a.windowStart, a.inWindow = now, 0
		}
		if a.inWindow >= avSwallowedPerMinute {
			// the line is not written, so the class keeps its old time: the reason is logged as soon as the cap allows, not avSwallowedEvery later
			fresh = false
		} else {
			a.inWindow++
			if !seen && len(a.last) >= avSwallowedClasses {
				for k, t := range a.last { // only the classes that are past their interval go
					if now.Sub(t) >= avSwallowedEvery {
						delete(a.last, k)
					}
				}
			}
			if len(a.last) < avSwallowedClasses || seen {
				a.last[class] = now
			}
		}
	}
	a.mu.Unlock()
	if fresh {
		log.Warn("atomic visibility: a call of another server could not be answered", "error", text)
	}
}
