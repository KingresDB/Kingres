// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

// The live world (design section 27.12, W1 to W5): the placement of the tables on the groups, the structure and the source adapter that a push runs against. It reads
// the cluster and changes nothing.

// liveCluster is what the world reads of the cluster for a database: the tables of the transfer, the groups with the addresses of their instances, and the facts that
// the preflight reports.
type liveCluster struct {
	Tables     []livetransfer.Table
	Groups     []livetransfer.GroupPlan
	MapGroup   int
	Publishing []int
	// Hosts are the servers that the subscriptions connect to (the binding of the role's secret), sorted.
	Hosts    []string
	Ledger   []string
	Columnar []string
}

// clusterWorld implements liveWorld over the topology, the table catalog and the export machinery.
type clusterWorld struct {
	// tables lists every table of a database (all pages).
	tables func(ctx context.Context, db string) ([]api.Table, error)
	// topology is the replication topology (groups, primaries, standbys).
	topology func(ctx context.Context) (api.ReplicationTopology, error)
	// major reads server_version_num of the primary of a group.
	major func(ctx context.Context, group int, db string) (int, error)
	// structure is the normalised pre-data and post-data of a database.
	structure func(ctx context.Context, db string) (pre, post string, err error)
	// rootPEM is the root certificate of the cluster.
	rootPEM func() ([]byte, error)
	dial    func(ctx context.Context, group int, database string) (liveSQL, error)
	// oids are the recorded OIDs of the subscriptions of a transfer.
	oids func(ctx context.Context, id int64) ([]uint32, error)
}

var _ liveWorld = clusterWorld{}

func unsupported(msg string) error { return problem.New(problem.UnsupportedOp, msg) }

// Cluster reads the tables and the groups of a database.
func (w clusterWorld) Cluster(ctx context.Context, db string) (liveCluster, error) {
	var c liveCluster
	topo, err := w.topology(ctx)
	if err != nil {
		return c, err
	}
	hosts := map[string]bool{}
	for _, g := range topo.Groups {
		if g.Primary == nil {
			return c, unsupported(fmt.Sprintf("Group %d has no primary now; a transfer is not started on a cluster that is missing one.", g.ID))
		}
		maj, err := w.major(ctx, int(g.ID), db)
		if err != nil {
			return c, err
		}
		gp := livetransfer.GroupPlan{Group: int(g.ID), Major: maj / 10000}
		members := append([]api.ReplicationMember{*g.Primary}, nil...)
		for _, s := range g.Standbys {
			if s.State == "running" {
				members = append(members, s)
			}
		}
		for _, m := range members {
			gp.Endpoints = append(gp.Endpoints, livetransfer.Endpoint{Host: m.ServerID, Port: m.Port})
			hosts[m.ServerID] = true
		}
		c.Groups = append(c.Groups, gp)
		if g.IsMapGroup {
			c.MapGroup = int(g.ID)
		}
	}
	sort.Slice(c.Groups, func(i, j int) bool { return c.Groups[i].Group < c.Groups[j].Group })
	if len(c.Groups) == 0 {
		return c, unsupported("The cluster reports no group.")
	}
	for h := range hosts {
		c.Hosts = append(c.Hosts, h)
	}
	sort.Strings(c.Hosts)
	all, err := w.tables(ctx, db)
	if err != nil {
		return c, err
	}
	for _, t := range all {
		name := t.Schema + "." + t.Name
		lt := livetransfer.Table{Schema: t.Schema, Name: t.Name}
		switch {
		case t.Distribution != nil && t.Distribution.Method == "hash":
			lt.Kind = livetransfer.KindHash
		case t.Distribution != nil && t.Distribution.Method == "reference":
			lt.Kind = livetransfer.KindReference
		case t.Distribution != nil:
			return c, unsupported("The table " + name + " is distributed in a way that a push does not carry yet.")
		case len(c.Groups) > 1:
			return c, unsupported("The table " + name + " is a plain table of a cluster with several groups; the group that holds it is not read yet, so a push does not carry it.")
		default:
			lt.Kind, lt.Group = livetransfer.KindLocal, c.Groups[0].Group
		}
		c.Tables = append(c.Tables, lt)
		for _, cl := range t.Classes {
			if cl == "ledger" {
				c.Ledger = append(c.Ledger, name)
			}
		}
		if t.Storage != nil && ((t.Storage.AccessMethod != nil && *t.Storage.AccessMethod == "columnar") || t.Storage.Columnar != nil) {
			c.Columnar = append(c.Columnar, name)
		}
	}
	gids := make([]int, len(c.Groups))
	for i, g := range c.Groups {
		gids[i] = g.Group
	}
	placed, err := livetransfer.PlacePublications(c.Tables, gids, c.MapGroup)
	if err != nil {
		return c, unsupported("The tables cannot be placed on the groups.")
	}
	for _, g := range gids {
		if len(placed[g]) > 0 {
			c.Publishing = append(c.Publishing, g)
		}
	}
	return c, nil
}

// Plan implements liveWorld.
func (w clusterWorld) Plan(ctx context.Context, r liveRecord) (livePlan, error) {
	c, err := w.Cluster(ctx, r.Database)
	if err != nil {
		return livePlan{}, err
	}
	if len(c.Tables) == 0 {
		return livePlan{}, unsupported("The database has no table to carry.")
	}
	pre, post, err := w.structure(ctx, r.Database)
	if err != nil {
		return livePlan{}, err
	}
	structure, err := livetransfer.StructureOf(pre, post, c.Tables)
	if err != nil {
		return livePlan{}, err
	}
	pemBytes, err := w.rootPEM()
	if err != nil {
		return livePlan{}, err
	}
	digest := transferconn.RootDigest(pemBytes)
	if digest == "" {
		return livePlan{}, unsupported("The root certificate of the cluster could not be read.")
	}
	root := r.RootCert
	if root == "" {
		root = "system"
	}
	src := &clusterSource{id: r.ID, database: r.Database, publishing: c.Publishing, mapGroup: c.MapGroup, dial: w.dial,
		oids: func(ctx context.Context) ([]uint32, error) { return w.oids(ctx, r.ID) }}
	return livePlan{Tables: c.Tables, Groups: c.Groups, MapGroup: c.MapGroup, RoleHosts: c.Hosts, ClusterRoot: digest, RootCert: root, Structure: structure, Source: src}, nil
}

// readGroupMajor is the major reader of the world over the dial of the adapter.
func readGroupMajor(dial func(ctx context.Context, group int, database string) (liveSQL, error)) func(ctx context.Context, group int, db string) (int, error) {
	return func(ctx context.Context, group int, db string) (int, error) {
		q, err := dial(ctx, group, db)
		if err != nil {
			return 0, liveSourceError(group, err)
		}
		defer q.Close(ctx)
		rows, err := q.Rows(ctx, `SHOW server_version_num`)
		if err != nil || len(rows) != 1 {
			return 0, liveSourceError(group, fmt.Errorf("no version"))
		}
		n, err := strconv.Atoi(strings.TrimSpace(rows[0][0]))
		if err != nil || n < 100000 {
			return 0, liveSourceError(group, fmt.Errorf("no version"))
		}
		return n, nil
	}
}

// allTables reads every page of the tables of a database.
func allTables(page func(ctx context.Context, db, cursor string) (api.TablePage, error)) func(ctx context.Context, db string) ([]api.Table, error) {
	return func(ctx context.Context, db string) ([]api.Table, error) {
		var out []api.Table
		cursor := ""
		for i := 0; i < 100000; i++ {
			p, err := page(ctx, db, cursor)
			if err != nil {
				return nil, err
			}
			out = append(out, p.Items...)
			if p.NextCursor == nil || *p.NextCursor == "" {
				return out, nil
			}
			cursor = *p.NextCursor
		}
		return nil, unsupported("The database has too many tables for a transfer.")
	}
}

// Carried implements liveFeedWorld: the identity that the structure gives each table on the target (post-data included).
func (w clusterWorld) Carried(ctx context.Context, db string, tables []livetransfer.Table) (map[string]bool, error) {
	pre, post, err := w.structure(ctx, db)
	if err != nil {
		return nil, err
	}
	return livetransfer.IdentityCarried(pre, post, tables)
}
