// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/clusterhooks"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/seqmargin"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The cluster side of the restore of a cluster (design 13.2 steps 3, 4, 10, 11, 13 and 16): the hold of the clients over the quiesce call of the failover, the sequences of
// each primary over the internal call of the restore, the restart of every kingresd, the reconciliation of the restored system database and the first restore point. The
// logic that can be tested without a cluster is in internal/backup/clusterhooks; what is here connects it to this process.

// restoreCluster is the clusterhooks.Cluster of this process, and the restarter of the managers.
type restoreCluster struct {
	self  string
	topo  jobs.Topology
	peers *foPeers
	disp  *jobs.Dispatcher
	// exitSelf makes this kingresd exit so that the unit starts it again (a variable for the tests).
	exitSelf func()
	// exitWait is how long RestartSelf waits for the exit before it says that it did not happen (default 30 seconds).
	exitWait time.Duration
}

var (
	_ clusterhooks.Cluster  = (*restoreCluster)(nil)
	_ jobs.ManagerRestarter = (*restoreCluster)(nil)
)

func (c *restoreCluster) Primaries(ctx context.Context) (map[int]string, error) {
	return c.topo.Primaries(ctx)
}

// Quiesce holds the group on the server that runs its primary. The call carries no term (-1: the caller does not know it); the fence of the task run is in the context.
func (c *restoreCluster) Quiesce(ctx context.Context, server string, group int) (int, error) {
	a, err := c.peers.Quiesce(ctx, server, failover.QuiesceRequest{Group: int32(group), ExpectedTerm: -1}) //nolint:gosec // a group is small
	if err != nil {
		return 0, err
	}
	if a.Quiesced {
		return 0, nil
	}
	if a.Remaining < 1 {
		return 1, nil // not held and no count: the sessions are asked again
	}
	return a.Remaining, nil
}

func (c *restoreCluster) Unquiesce(ctx context.Context, server string, group int) error {
	return c.peers.Unquiesce(ctx, server, failover.QuiesceRequest{Group: int32(group), ExpectedTerm: -1}) //nolint:gosec // a group is small
}

func (c *restoreCluster) ReadSequences(ctx context.Context, server string, group int) ([]clusterhooks.Sequence, error) {
	return c.disp.ReadSequences(ctx, server, group)
}

func (c *restoreCluster) RaiseSequences(ctx context.Context, server string, group int, to []clusterhooks.Sequence) error {
	return c.disp.RaiseSequences(ctx, server, group, to)
}

// RestartOthers asks the kingresd of every other server to exit; each answers first and exits a moment later.
func (c *restoreCluster) RestartOthers(ctx context.Context) error {
	servers, err := c.topo.Servers(ctx)
	if err != nil {
		return fmt.Errorf("reading the servers of the cluster: %w", err)
	}
	var errs []error
	for _, s := range servers {
		if s == c.self {
			continue
		}
		if err := c.disp.ExitManager(ctx, s); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", s, err))
		}
	}
	return errors.Join(errs...)
}

// RestartSelf exits this kingresd. When it works the process is gone before the call returns; a process that is still here after the wait did not exit.
func (c *restoreCluster) RestartSelf(ctx context.Context) error {
	c.exitSelf()
	wait := c.exitWait
	if wait <= 0 {
		wait = 30 * time.Second
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(wait):
		return errors.New("this kingresd did not exit")
	}
}

// signalSelf is the exit of the manager only: SIGTERM ends kingresd cleanly, the instances keep running and the unit starts it again (design 13.2 step 10).
func signalSelf() {
	if p, err := os.FindProcess(os.Getpid()); err == nil {
		_ = p.Signal(syscall.SIGTERM)
	}
}

// exitSoon is what a server does when the leader asks it to exit: it answers first, then exits.
func exitSoon() { time.AfterFunc(2*time.Second, signalSelf) }

// seqHost reads and raises the sequences of the primary of a group that runs on this server.
type seqHost struct{ svc *cluster.Service }

var _ jobs.SequenceHost = seqHost{}

func (h seqHost) dial(group int) (clusterhooks.Dial, error) {
	li, ok := h.svc.PrimaryOf(int32(group)) //nolint:gosec // a group is small
	if !ok {
		return nil, fmt.Errorf("this server runs no primary of group %d", group)
	}
	return func(ctx context.Context, db string) (*pgx.Conn, error) { return h.svc.InstanceConn(ctx, li.ID, db) }, nil
}

func (h seqHost) Read(ctx context.Context, group int) ([]clusterhooks.Sequence, error) {
	d, err := h.dial(group)
	if err != nil {
		return nil, err
	}
	return clusterhooks.ReadSequences(ctx, d)
}

func (h seqHost) Raise(ctx context.Context, group int, to []clusterhooks.Sequence) error {
	d, err := h.dial(group)
	if err != nil {
		return err
	}
	return clusterhooks.RaiseSequences(ctx, d, to)
}

// wireCluster gives the restore of a cluster what it needs of this process: the hooks of the cluster, the host of the sequences and the exit of the manager. peers is the
// client of the failover calls (the quiesce), self the name of this server.
func (p *backupParts) wireCluster(svc *cluster.Service, peers *foPeers, self string) {
	rc := &restoreCluster{self: self, topo: p.topology, peers: peers, disp: p.dispatcher, exitSelf: signalSelf}
	p.worker.Sequences, p.worker.Exit = seqHost{svc: svc}, exitSoon
	if h, ok := p.tasks.Hooks.(*restoreHooks); ok {
		h.cluster, h.hooks = rc, &clusterhooks.Hooks{C: rc}
	}
}

var errNoClusterHooks = errors.New("this server cannot hold the clients, read the sequences or restart the managers of a cluster restore")

func (h *restoreHooks) Hold(ctx context.Context) error {
	if h.hooks == nil {
		return errNoClusterHooks
	}
	return h.hooks.Hold(ctx)
}

func (h *restoreHooks) Release(ctx context.Context) error {
	if h.hooks == nil {
		return errNoClusterHooks
	}
	return h.hooks.Release(ctx)
}

func (h *restoreHooks) Sequences(ctx context.Context) (seqmargin.Reading, error) {
	if h.hooks == nil {
		return nil, errNoClusterHooks
	}
	return h.hooks.Sequences(ctx)
}

func (h *restoreHooks) RaiseSequences(ctx context.Context, raises []seqmargin.Raise) error {
	if h.hooks == nil {
		return errNoClusterHooks
	}
	return h.hooks.RaiseSequences(ctx, raises)
}

func (h *restoreHooks) RestartOthers(ctx context.Context) error {
	if h.cluster == nil {
		return errNoClusterHooks
	}
	return h.cluster.RestartOthers(ctx)
}

func (h *restoreHooks) RestartSelf(ctx context.Context) error {
	if h.cluster == nil {
		return errNoClusterHooks
	}
	return h.cluster.RestartSelf(ctx)
}

func (h *restoreHooks) StoreNetwork(ctx context.Context, n *restorestate.NetworkSnapshot) error {
	if n == nil {
		return nil
	}
	c, err := mapSession(ctx, h.svc)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	return clusterhooks.StoreNetwork(ctx, c, n)
}

// restoreInput reads the input of the cluster restore that this server is the executor of, from its journal (the system database it would be read from is the one that was
// replaced).
func (h *restoreHooks) restoreInput(restoreID int64) (jobs.RestoreClusterInput, error) {
	var in jobs.RestoreClusterInput
	j, ok, err := restorestate.ReadJournal(h.parts.tasks.DataDir)
	if err != nil {
		return in, err
	}
	if !ok || (restoreID > 0 && j.RestoreID != restoreID) {
		return in, errors.New("this server holds no journal of the restore")
	}
	if err := json.Unmarshal(j.Input, &in); err != nil {
		return in, fmt.Errorf("the journal of the restore cannot be read: %w", err)
	}
	return in, nil
}

// Reconcile makes the restored system database fit the new reality (design 13.2 step 11): the tasks of the past are ended, the schedules go to the future and the restore is
// recorded under the id that was announced at its start, and so is the restore's own task (the restored system database was written before the task existed).
func (h *restoreHooks) Reconcile(ctx context.Context, restoreID int64, own *clusterhooks.OwnTask) error {
	in, err := h.restoreInput(restoreID)
	if err != nil {
		return err
	}
	j, _, err := restorestate.ReadJournal(h.parts.tasks.DataDir)
	if err != nil {
		return err
	}
	c, err := h.svc.SystemConn(ctx)
	if err != nil {
		return fmt.Errorf("connecting to the restored system database: %w", err)
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	target, _ := json.Marshal(in.Plan.Request)
	plan, _ := json.Marshal(in.Plan)
	_, err = clusterhooks.Reconcile(ctx, c, clusterhooks.ReconcileInput{RestoreID: restoreID, Kind: "cluster", Target: target, Plan: plan, Digest: in.Plan.Digest, Actor: in.Role, Own: own, Network: j.Network})
	return err
}

// FirstPoint takes a restore point inline, as a step of the restore and not as a task of the backup kinds (design 13.2 step 16b).
func (h *restoreHooks) FirstPoint(ctx context.Context) (string, error) {
	in, err := h.restoreInput(0)
	if err != nil {
		return "", err
	}
	if h.parts.tasks.Points == nil {
		return "", errors.New("this server cannot take a restore point")
	}
	p, err := h.parts.tasks.Points.Take(ctx, in.RepositoryID, "afterRestore", 0)
	if err != nil {
		return "", err
	}
	return p.Name, nil
}

var (
	_ jobs.ClusterHooks     = (*restoreHooks)(nil)
	_ jobs.ManagerRestarter = (*restoreHooks)(nil)
)

// The first line of the fence of a restore on this server (design 13.3): the marker in the data directory forbids, where the task engine takes a task and where it runs it, the
// kinds that the exclusion rows of the system database refuse (that database is the one a restore replaces, so the rows are the second line).

// restoreSubmitGuard refuses a task that the marker of this server forbids, as the 409 restore_in_progress of an exclusion.
func restoreSubmitGuard(dataDir string) func(kind string, input json.RawMessage) error {
	return func(kind string, input json.RawMessage) error {
		if r := restorestate.ForbidsTask(dataDir, kind, input); r.Refused {
			return &task.ExcludedError{Kind: kind, Other: r.Other}
		}
		return nil
	}
}

// restoreTaskGate keeps a task that the marker forbids from running here, whatever its row says (a task that was claimed before the marker was written, a task that the
// poll loop finds).
func restoreTaskGate(dataDir string) func(task.Task) bool {
	return func(t task.Task) bool { return !restorestate.ForbidsTask(dataDir, t.Kind, t.Input).Refused }
}

// restoreHolds refuses the start of a failover of the map group (the election of a new manager leader) while a restore holds the map group.
func (m *mapFailover) restoreHolds() error {
	if m.dataDir != "" && restorestate.HoldsGroup(m.dataDir, 0) {
		return problem.New(problem.RestoreInProgress, "A restore is under way and holds the map group: no server takes the manager role until it has finished.")
	}
	return nil
}
