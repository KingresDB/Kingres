// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ha"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/standby"
)

// The readers of the keeper of the live transfer (phase 24). What a service already says is not read again: the slots, the primaries and the standbys come
// from the replication topology of the store (the same reading as the Replication page) and from the registry of the standbys; only what no service
// reads (the free slots and senders of a primary, the lag of one slot, the drop of one slot) opens a connection to the primary of a group.

// The least that a primary must have free for a standby build and a bucket move to start (rule R18): one slot and one sender each.
const (
	headroomNeedSlots   = 2
	headroomNeedSenders = 2
)

// liveReaders implements livetransfer.GroupReader, ClusterNeeds and ServerReader.
type liveReaders struct {
	topology func(ctx context.Context) (api.ReplicationTopology, error)
	standbys func(ctx context.Context) ([]ha.Standby, error)
	// dial opens a connection to the active primary of a group, as the service role (pgstore.Store.ConnectGroupPrimary).
	dial func(ctx context.Context, group int32, database string) (*pgx.Conn, error)
	// unsealed lists the servers that cannot hold a secret of this feature.
	unsealed func(ctx context.Context) ([]string, error)
	// baselines reads the baseline of a transfer and of the cluster now (nil: the structure and the instances are not measured).
	baselines *baselineReader
}

var (
	_ livetransfer.GroupReader  = (*liveReaders)(nil)
	_ livetransfer.ClusterNeeds = (*liveReaders)(nil)
	_ livetransfer.ServerReader = (*liveReaders)(nil)
)

// Slots lists the slots of every group primary from the topology.
func (r *liveReaders) Slots(ctx context.Context) ([]livetransfer.SlotInfo, error) {
	topo, err := r.topology(ctx)
	if err != nil {
		return nil, err
	}
	var out []livetransfer.SlotInfo
	for _, g := range topo.Groups {
		if g.Primary == nil {
			continue
		}
		for _, s := range g.Slots {
			out = append(out, livetransfer.SlotInfo{Server: g.Primary.ServerID, Name: s.Name, Group: int(g.ID), Logical: s.Type == "logical", Active: s.Active, RetainedBytes: s.RetainedWalBytes})
		}
	}
	return out, nil
}

// RequiredSlots names the physical slot of every standby that runs or streams, on the server of the primary of its group. A standby that is being created
// has no slot to be missed yet.
func (r *liveReaders) RequiredSlots(ctx context.Context) ([]livetransfer.SlotRef, error) {
	topo, err := r.topology(ctx)
	if err != nil {
		return nil, err
	}
	list, err := r.standbys(ctx)
	if err != nil {
		return nil, err
	}
	primary := map[int32]string{}
	for _, g := range topo.Groups {
		if g.Primary != nil {
			primary[g.ID] = g.Primary.ServerID
		}
	}
	var out []livetransfer.SlotRef
	for _, sb := range list {
		srv, ok := primary[sb.Group]
		if !ok || !(sb.Streaming || sb.State == "running") {
			continue
		}
		out = append(out, livetransfer.SlotRef{Server: srv, Name: standby.SlotName(sb.ID)})
	}
	return out, nil
}

// UnsealedServers implements ServerReader.
func (r *liveReaders) UnsealedServers(ctx context.Context) ([]string, error) {
	if r.unsealed == nil {
		return nil, nil
	}
	return r.unsealed(ctx)
}

// groupOfSlot finds the group whose primary holds a slot, on a server: a server that was promoted may be the primary of several groups, and the slot is the
// one in the list of that group.
func groupOfSlot(topo api.ReplicationTopology, server, slot string) (int32, bool) {
	for _, g := range topo.Groups {
		if g.Primary == nil || g.Primary.ServerID != server {
			continue
		}
		for _, s := range g.Slots {
			if s.Name == slot {
				return g.ID, true
			}
		}
	}
	return 0, false
}

// DropSlot ends the walsender of a slot and drops it, on the primary that holds it. A slot that is not in the topology is not dropped (the keeper only
// drops what it has just seen).
func (r *liveReaders) DropSlot(ctx context.Context, server, name string) error {
	topo, err := r.topology(ctx)
	if err != nil {
		return err
	}
	g, ok := groupOfSlot(topo, server, name)
	if !ok {
		return fmt.Errorf("the slot %s is not on a primary of server %s", name, server)
	}
	conn, err := r.dial(ctx, g, "")
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	for _, st := range livetransfer.DropSlot(name) {
		if _, err := conn.Exec(ctx, st.SQL, st.Args...); err != nil {
			return err
		}
	}
	return nil
}

// Headroom reads the free replication slots and walsenders of each group primary. A primary that cannot be reached is not measured (it neither raises nor
// clears slotHeadroomLow); its own alerts say that it is down.
func (r *liveReaders) Headroom(ctx context.Context) ([]livetransfer.HeadroomFacts, error) {
	topo, err := r.topology(ctx)
	if err != nil {
		return nil, err
	}
	var out []livetransfer.HeadroomFacts
	for _, g := range topo.Groups {
		if g.Primary == nil {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		f, err := r.headroomOf(rctx, g.ID)
		cancel()
		if err != nil {
			continue
		}
		f.Server = g.Primary.ServerID
		f.NeedSlots, f.NeedSenders = headroomNeedSlots, headroomNeedSenders
		out = append(out, f)
	}
	return out, nil
}

func (r *liveReaders) headroomOf(ctx context.Context, group int32) (livetransfer.HeadroomFacts, error) {
	var f livetransfer.HeadroomFacts
	conn, err := r.dial(ctx, group, "")
	if err != nil {
		return f, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	err = conn.QueryRow(ctx, `SELECT current_setting('max_replication_slots')::int - (SELECT count(*) FROM pg_catalog.pg_replication_slots)::int,
		current_setting('max_wal_senders')::int - (SELECT count(*) FROM pg_catalog.pg_stat_replication)::int`).Scan(&f.FreeSlots, &f.FreeSenders)
	return f, err
}

// Lag reads, on each group primary that has the main slot of the transfer, the replay lag of the walsender that uses it, in seconds. A group that cannot be
// read, or whose slot has no walsender, is not measured (a negative value).
func (r *liveReaders) Lag(ctx context.Context, transferID int64) (map[int]float64, error) {
	topo, err := r.topology(ctx)
	if err != nil {
		return nil, err
	}
	out := map[int]float64{}
	for _, g := range topo.Groups {
		if g.Primary == nil {
			continue
		}
		slot, err := livetransfer.SlotName(transferID, int(g.ID))
		if err != nil {
			return nil, err
		}
		has := false
		for _, s := range g.Slots {
			has = has || s.Name == slot
		}
		if !has {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		lag, err := r.lagOf(rctx, g.ID, slot)
		cancel()
		if err != nil {
			lag = -1
		}
		out[int(g.ID)] = lag
	}
	return out, nil
}

func (r *liveReaders) lagOf(ctx context.Context, group int32, slot string) (float64, error) {
	conn, err := r.dial(ctx, group, "")
	if err != nil {
		return -1, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var lag *float64
	err = conn.QueryRow(ctx, `SELECT extract(epoch FROM r.replay_lag)::float8 FROM pg_catalog.pg_stat_replication r
		JOIN pg_catalog.pg_replication_slots s ON s.active_pid = r.pid WHERE s.slot_name = $1`, slot).Scan(&lag)
	if err == pgx.ErrNoRows || (err == nil && lag == nil) {
		return -1, nil
	}
	if err != nil {
		return -1, err
	}
	return *lag, nil
}

// StructureChanged lists the tables whose structure statements differ from the baseline that the transfer started with (a table that is in only one of the two
// is a change). A transfer without a baseline, or a reader without the world, reports nothing, which is the same as not measuring.
func (r *liveReaders) StructureChanged(ctx context.Context, id int64) ([]livetransfer.TableRef, error) {
	if r.baselines == nil {
		return nil, nil
	}
	stored, now, ok, err := r.baselines.Compare(ctx, id)
	if err != nil || !ok {
		return nil, err
	}
	var out []livetransfer.TableRef
	for _, k := range stored.changedTables(now) {
		out = append(out, splitName(k))
	}
	return out, nil
}

// HintStale says whether the instances of any group differ from those that the subscriptions were made with.
func (r *liveReaders) HintStale(ctx context.Context, id int64) (bool, error) {
	if r.baselines == nil {
		return false, nil
	}
	stored, now, ok, err := r.baselines.Compare(ctx, id)
	if err != nil || !ok {
		return false, err
	}
	return stored.endpointsStale(now), nil
}
