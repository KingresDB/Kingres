// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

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

// livePin is what a transfer fixes when it starts (review H2): the groups it spans, the group of the map and the tables with their placement. Every later step opens
// from it, so a table made after the start, or a group added after it, is never taken into a run, and an abandon never depends on what the cluster looks like now.
type livePin struct {
	Groups   []int                `json:"groups"`
	MapGroup int                  `json:"mapGroup"`
	Tables   []livetransfer.Table `json:"tables"`
}

// groupsOf reads the groups of the cluster with the addresses of their instances. only, when not nil, keeps the groups of a pin (a group added later is not the
// transfer's). The hosts of the binding of the role's secret are the labels of the groups ("g<id>"), which hold for as long as the transfer does: the instances of a
// group come and go (a standby restarts, a server is added) and must not break the secret (review M5).
func (w clusterWorld) groupsOf(ctx context.Context, db string, only []int) (liveCluster, error) {
	var c liveCluster
	topo, err := w.topology(ctx)
	if err != nil {
		return c, err
	}
	keep := map[int]bool{}
	for _, g := range only {
		keep[g] = true
	}
	sawMap := false
	for _, g := range topo.Groups {
		if only != nil && !keep[int(g.ID)] {
			continue
		}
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
		}
		c.Groups = append(c.Groups, gp)
		c.Hosts = append(c.Hosts, "g"+strconv.Itoa(int(g.ID)))
		if g.IsMapGroup {
			c.MapGroup, sawMap = int(g.ID), true
		}
	}
	sort.Slice(c.Groups, func(i, j int) bool { return c.Groups[i].Group < c.Groups[j].Group })
	sort.Strings(c.Hosts)
	if len(c.Groups) == 0 {
		return c, unsupported("The cluster reports no group.")
	}
	if len(only) > 0 && len(c.Groups) != len(only) {
		return c, unsupported("A group of the transfer is not reported by the cluster any more.")
	}
	if !sawMap {
		return c, unsupported("The cluster reports no map group, so the group of the reference tables cannot be told.")
	}
	return c, nil
}

// publishing says which groups publish something.
func (c *liveCluster) place() error {
	gids := make([]int, len(c.Groups))
	for i, g := range c.Groups {
		gids[i] = g.Group
	}
	placed, err := livetransfer.PlacePublications(c.Tables, gids, c.MapGroup)
	if err != nil {
		return unsupported("The tables cannot be placed on the groups.")
	}
	c.Publishing = nil
	for _, g := range gids {
		if len(placed[g]) > 0 {
			c.Publishing = append(c.Publishing, g)
		}
	}
	return nil
}

// Pin is what the start of a transfer records of a cluster read.
func (c liveCluster) Pin() livePin {
	p := livePin{MapGroup: c.MapGroup, Tables: c.Tables}
	for _, g := range c.Groups {
		p.Groups = append(p.Groups, g.Group)
	}
	return p
}

// Pinned reads the groups of a pin and takes its tables as they were fixed: nothing of the tables is read from the catalog.
func (w clusterWorld) Pinned(ctx context.Context, db string, p livePin) (liveCluster, error) {
	c, err := w.groupsOf(ctx, db, p.Groups)
	if err != nil {
		return c, err
	}
	c.Tables = p.Tables
	return c, c.place()
}

// Cluster reads the tables and the groups of a database as they are now.
func (w clusterWorld) Cluster(ctx context.Context, db string) (liveCluster, error) {
	c, err := w.groupsOf(ctx, db, nil)
	if err != nil {
		return c, err
	}
	all, err := w.tables(ctx, db)
	if err != nil {
		return c, err
	}
	for _, t := range all {
		name := t.Schema + "." + t.Name
		if strings.Contains(t.Schema, ".") || strings.Contains(t.Name, ".") {
			return c, unsupported("The table " + name + " has a dot in its name or its schema; a push does not carry it (the structure is matched by the dotted name).")
		}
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
	return c, c.place()
}

// Plan implements liveWorld. A record that carries a pin is opened from it; the structure is read only when a step asks for it (only the making of the tables on
// the target does), so a teardown or a rotation never runs the dump (review H2).
func (w clusterWorld) Plan(ctx context.Context, r liveRecord) (livePlan, error) {
	var c liveCluster
	var err error
	if r.Pin != nil {
		c, err = w.Pinned(ctx, r.Database, *r.Pin)
	} else {
		c, err = w.Cluster(ctx, r.Database)
	}
	if err != nil {
		return livePlan{}, err
	}
	if len(c.Tables) == 0 {
		return livePlan{}, unsupported("The database has no table to carry.")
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
	tables := c.Tables
	var once sync.Once
	var stmts func(livetransfer.Table) ([]livetransfer.Stmt, error)
	var sup livetransfer.Support
	var serr error
	// load reads the dump of the schema once for the structure and for the support (what the tables need besides themselves)
	load := func() {
		once.Do(func() {
			pre, post, err := w.structure(context.WithoutCancel(ctx), r.Database)
			if err != nil {
				serr = err
				return
			}
			if stmts, serr = livetransfer.StructureOf(pre, post, tables); serr == nil {
				sup, serr = livetransfer.SupportOf(pre, post, tables, r.Adopt)
			}
		})
	}
	structure := func(t livetransfer.Table) ([]livetransfer.Stmt, error) {
		load()
		if serr != nil {
			return nil, serr
		}
		return stmts(t)
	}
	support := func() (livetransfer.Support, error) {
		load()
		return sup, serr
	}
	return livePlan{Tables: c.Tables, Support: support, Groups: c.Groups, MapGroup: c.MapGroup, RoleHosts: c.Hosts, ClusterRoot: digest, RootCert: root, Structure: structure, Source: src}, nil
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

// Support implements liveFeedWorld: the types, domains and sequences that the tables need.
func (w clusterWorld) Support(ctx context.Context, db string, tables []livetransfer.Table, adopt map[string]bool) (livetransfer.Support, error) {
	pre, post, err := w.structure(ctx, db)
	if err != nil {
		return livetransfer.Support{}, err
	}
	return livetransfer.SupportOf(pre, post, tables, adopt)
}

// Carried implements liveFeedWorld: the identity that the structure gives each table on the target (post-data included).
func (w clusterWorld) Carried(ctx context.Context, db string, tables []livetransfer.Table) (map[string]bool, error) {
	pre, post, err := w.structure(ctx, db)
	if err != nil {
		return nil, err
	}
	return livetransfer.IdentityCarried(pre, post, tables)
}
