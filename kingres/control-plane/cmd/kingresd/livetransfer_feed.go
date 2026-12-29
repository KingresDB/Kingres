// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

// The preflight feed of the start service (design section 27.12): it reads the cluster and the target and builds the livetransfer.OutInput that PreflightOut
// judges. It changes nothing on either side, writes no time of use of the login (Service.Peek) and never copies a text of another server.

// liveFeedWorld is the part of the world that the feed needs.
type liveFeedWorld interface {
	Cluster(ctx context.Context, db string) (liveCluster, error)
	// Carried says, per table "schema.name", whether the structure that a push gives the target has a primary key or a replica identity for it.
	Carried(ctx context.Context, db string, tables []livetransfer.Table) (map[string]bool, error)
	// Support says what the tables need besides themselves: the objects the push would make and the ones that adopted tables need on the target.
	Support(ctx context.Context, db string, tables []livetransfer.Table, adopt map[string]bool) (livetransfer.Support, error)
}

// liveFeed builds the input of the preflight of a push.
type liveFeed struct {
	world    liveFeedWorld
	conns    liveConnUse
	guard    *transferconn.Guard
	dial     func(ctx context.Context, group int, database string) (liveSQL, error)
	settings func(ctx context.Context) (api.LiveTransferSettings, error)
	// target makes the adapter of the other server; nil makes transferconn.Target.
	target func(c transferconn.Connection, s transferconn.Secrets, timeout time.Duration) liveTargetCloser
	// probe tests the login (nil: Guard.Probe).
	probe func(ctx context.Context, c transferconn.Connection, s transferconn.Secrets, timeout time.Duration) transferconn.ProbeResult
	// container says that the cluster was formed by the Kubernetes chart or operator.
	container func() bool
	rebalance func(ctx context.Context) (bool, error)
	// turnedAway says which of the target addresses of a request the access rules of the servers would not admit the role of a transfer from (nil: none is checked).
	turnedAway func(ctx context.Context, database string, addrs []string) ([]string, error)
}

// ErrTargetNotReady is returned when the login of the connection cannot be used at all (no address, no TLS, no login, no database, no right to make tables): the
// preflight has nothing to judge then. Code is the code of the connection test.
type ErrTargetNotReady struct{ Code string }

func (e *ErrTargetNotReady) Error() string { return "target_not_ready: " + e.Code }

// Input reads everything the report depends on.
func (f liveFeed) Input(ctx context.Context, req livetransfer.StartRequest) (livetransfer.OutInput, error) {
	var in livetransfer.OutInput
	in.Database = req.Database
	in.AdoptTables = append([]string(nil), req.AdoptTables...)
	in.TargetAddresses = append([]string(nil), req.TargetAddresses...)
	set, err := f.settings(ctx)
	if err != nil {
		return in, err
	}
	if len(in.TargetAddresses) > 0 && f.turnedAway != nil {
		if in.TargetTurnedAway, err = f.turnedAway(ctx, req.Database, in.TargetAddresses); err != nil {
			return in, err
		}
	}
	in.MaxRetainedWALBytes, in.WALFreeMinPercent = set.MaxRetainedWalBytes, set.WalFreeMinPercent
	if f.container != nil {
		in.Container = f.container()
	}
	if f.rebalance != nil {
		if in.Rebalance, err = f.rebalance(ctx); err != nil {
			return in, err
		}
	}
	c, err := f.world.Cluster(ctx, req.Database)
	if err != nil {
		return in, err
	}
	in.Tables, in.MapGroup, in.LedgerTables, in.Columnar = c.Tables, c.MapGroup, c.Ledger, c.Columnar
	gids := make([]int, len(c.Groups))
	for i, g := range c.Groups {
		gids[i] = g.Group
	}
	placed, err := livetransfer.PlacePublications(c.Tables, gids, c.MapGroup)
	if err != nil {
		return in, err
	}
	for _, g := range c.Groups {
		gf, leaves, lo, deps, err := f.readGroup(ctx, req.Database, g, placed[g.Group])
		if err != nil {
			return in, err
		}
		in.Groups = append(in.Groups, gf)
		in.Leaves = append(in.Leaves, leaves...)
		in.LargeObjects += lo
		in.Dependencies = append(in.Dependencies, deps...)
	}
	carried, err := f.world.Carried(ctx, req.Database, c.Tables)
	if err != nil {
		return in, err
	}
	for i := range in.Leaves {
		in.Leaves[i].NotCarried = !carried[in.Leaves[i].Root]
	}
	adopt := map[string]bool{}
	for _, a := range req.AdoptTables {
		adopt[a] = true
	}
	sup, err := f.world.Support(ctx, req.Database, c.Tables, adopt)
	if err != nil {
		return in, err
	}
	conn, secrets, err := f.conns.Peek(ctx, req.ConnectionID)
	if err != nil {
		return in, err
	}
	if in.Target, err = f.readTarget(ctx, conn, secrets, time.Duration(set.ConnectTimeoutSeconds)*time.Second, c, req.Database, sup); err != nil {
		return in, err
	}
	return in, nil
}

// Report is Input and the judgement. A digest that the request carries and that is not the digest of the input now is livetransfer.ErrStale; the report is returned
// with it so that the person sees what changed.
func (f liveFeed) Report(ctx context.Context, req livetransfer.StartRequest) (livetransfer.Report, error) {
	in, err := f.Input(ctx, req)
	if err != nil {
		return livetransfer.Report{}, err
	}
	rep := livetransfer.PreflightOut(in, req.Acknowledge)
	if req.Digest != "" && req.Digest != rep.Digest {
		return rep, livetransfer.ErrStale
	}
	return rep, nil
}

const groupFactsSQL = `SELECT current_setting('wal_level'), current_setting('max_replication_slots'), (SELECT count(*) FROM pg_catalog.pg_replication_slots)::text,
	current_setting('max_wal_senders'), (SELECT count(*) FROM pg_catalog.pg_stat_replication)::text, (SELECT count(*) FROM pg_catalog.pg_largeobject_metadata)::text`

// leavesSQL lists the leaves of one published table on a group with what the replica identity needs: the setting, whether there is a primary key that PostgreSQL identifies rows by (immediate and valid), and whether the
// chosen index is unique, immediate, valid and over NOT NULL columns. pg_partition_tree gives no row for a table that is neither partitioned nor a partition, so a plain table (a
// reference table for one) is its own leaf here.
const leavesSQL = `SELECT n.nspname::text, c.relname::text, c.relreplident::text,
	EXISTS (SELECT 1 FROM pg_catalog.pg_index i WHERE i.indrelid = c.oid AND i.indisprimary AND i.indimmediate AND i.indisvalid)::text,
	EXISTS (SELECT 1 FROM pg_catalog.pg_index i WHERE i.indrelid = c.oid AND i.indisreplident AND i.indisunique AND i.indimmediate AND i.indisvalid
		AND NOT EXISTS (SELECT 1 FROM unnest(i.indkey) k JOIN pg_catalog.pg_attribute a ON a.attrelid = c.oid AND a.attnum = k WHERE NOT a.attnotnull))::text
	FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
	WHERE (c.oid = $1::text::regclass AND c.relkind = 'r') OR c.oid IN (SELECT pt.relid FROM pg_catalog.pg_partition_tree($1::text::regclass) pt WHERE pt.isleaf) ORDER BY 1, 2`

func (f liveFeed) readGroup(ctx context.Context, db string, g livetransfer.GroupPlan, tables []livetransfer.Table) (livetransfer.GroupFacts, []livetransfer.LeafFacts, int, []livetransfer.TableDependency, error) {
	gf := livetransfer.GroupFacts{Group: g.Group, Major: g.Major}
	var leaves []livetransfer.LeafFacts
	var lo int
	var deps []livetransfer.TableDependency
	q, err := f.dial(ctx, g.Group, db)
	if err != nil {
		return gf, nil, 0, nil, liveSourceError(g.Group, err)
	}
	defer q.Close(ctx)
	rows, err := q.Rows(ctx, groupFactsSQL)
	if err != nil || len(rows) != 1 || len(rows[0]) != 6 {
		return gf, nil, 0, nil, liveSourceError(g.Group, errors.Join(err, errors.New("no facts")))
	}
	r := rows[0]
	gf.WALLevel = r[0]
	nums := make([]int, 5)
	for i, idx := range []int{1, 2, 3, 4, 5} {
		n, err := strconv.Atoi(r[idx])
		if err != nil {
			return gf, nil, 0, nil, liveSourceError(g.Group, errors.New("a number is not a number"))
		}
		nums[i] = n
	}
	gf.MaxSlots, gf.UsedSlots, gf.MaxWALSenders, gf.UsedWALSenders, lo = nums[0], nums[1], nums[2], nums[3], nums[4]
	for _, t := range tables {
		qn, err := sqlx.QualifiedIdent(t.Schema, t.Name)
		if err != nil {
			return gf, nil, 0, nil, err
		}
		drows, err := q.Rows(ctx, dependsSQL, qn.String())
		if err != nil {
			return gf, nil, 0, nil, liveSourceError(g.Group, err)
		}
		for _, dr := range drows {
			if len(dr) == 2 {
				deps = append(deps, livetransfer.TableDependency{Table: t.Schema + "." + t.Name, Reason: dr[0], Carried: dr[1] == "true"})
			}
		}
		lrows, err := q.Rows(ctx, leavesSQL, qn.String())
		if err != nil {
			return gf, nil, 0, nil, liveSourceError(g.Group, err)
		}
		for _, lr := range lrows {
			if len(lr) != 5 || len(lr[2]) != 1 {
				return gf, nil, 0, nil, liveSourceError(g.Group, errors.New("a leaf row is short"))
			}
			leaves = append(leaves, livetransfer.LeafFacts{Group: g.Group, Schema: lr[0], Name: lr[1], Root: t.Schema + "." + t.Name,
				Identity: lr[2][0], HasPrimary: lr[3] == "true", IndexUsable: lr[4] == "true"})
		}
	}
	return gf, leaves, lo, deps, nil
}

func (f liveFeed) readTarget(ctx context.Context, conn transferconn.Connection, secrets transferconn.Secrets, timeout time.Duration, c liveCluster, db string, sup livetransfer.Support) (livetransfer.TargetFacts, error) {
	var tf livetransfer.TargetFacts
	probe := f.probe
	if probe == nil {
		probe = f.guard.Probe
	}
	res := probe(ctx, conn, secrets, timeout)
	if res.Code != transferconn.CodeOK && res.Code != transferconn.CodeVersionUnsupported {
		return tf, &ErrTargetNotReady{Code: res.Code}
	}
	tf.Major, tf.Superuser, tf.Logging = res.Version/10000, res.Superuser, res.Logging
	if res.Code == transferconn.CodeVersionUnsupported {
		return tf, nil // the report says so; nothing else of this target is read
	}
	var tgt liveTargetCloser
	if f.target != nil {
		tgt = f.target(conn, secrets, timeout)
	} else {
		tgt = &transferconn.Target{Guard: f.guard, Conn: conn, Secrets: secrets, Timeout: timeout}
	}
	defer tgt.Close(ctx)
	_, _, workers, err := readTargetFacts(ctx, tgt)
	if err != nil {
		return tf, err
	}
	tf.SyncWorkers = workers
	enc, err := tgt.QueryText(ctx, livetransfer.Stmt{SQL: "SELECT pg_catalog.pg_encoding_to_char(encoding) FROM pg_catalog.pg_database WHERE datname = current_database()"})
	if err != nil {
		return tf, err
	}
	mine, err := f.clusterEncoding(ctx, c.MapGroup, db)
	if err != nil {
		return tf, err
	}
	tf.EncodingMatch = enc != "" && enc == mine
	for _, t := range c.Tables {
		qn, err := sqlx.QualifiedIdent(t.Schema, t.Name)
		if err != nil {
			return tf, err
		}
		found, _, err := tgt.Exists(ctx, livetransfer.KindTable, qn.String())
		if err != nil {
			return tf, err
		}
		if !found {
			continue
		}
		// A table that cannot be read is not empty: nothing is ever written into data that may be there.
		empty, err := tgt.QueryText(ctx, livetransfer.Stmt{SQL: "SELECT (NOT EXISTS (SELECT 1 FROM " + qn.String() + "))::text"})
		tf.Existing = append(tf.Existing, livetransfer.TargetTable{Schema: t.Schema, Name: t.Name, Empty: err == nil && strings.TrimSpace(empty) == "true"})
	}
	for _, o := range sup.Objects {
		found, _, err := tgt.Exists(ctx, o.Kind, o.Name)
		if err != nil {
			return tf, err
		}
		if found {
			tf.SupportExists = append(tf.SupportExists, o.Kind+" "+o.Name)
		}
	}
	for _, n := range sup.Needed {
		found, _, err := tgt.Exists(ctx, n.Kind, n.Name)
		if err != nil {
			return tf, err
		}
		if !found {
			tf.SupportMissing = append(tf.SupportMissing, n.Kind+" "+n.Name)
		}
	}
	return tf, nil
}

func (f liveFeed) clusterEncoding(ctx context.Context, group int, db string) (string, error) {
	q, err := f.dial(ctx, group, db)
	if err != nil {
		return "", liveSourceError(group, err)
	}
	defer q.Close(ctx)
	rows, err := q.Rows(ctx, "SELECT pg_catalog.pg_encoding_to_char(encoding) FROM pg_catalog.pg_database WHERE datname = current_database()")
	if err != nil || len(rows) != 1 {
		return "", liveSourceError(group, fmt.Errorf("no encoding"))
	}
	return rows[0][0], nil
}

// validate refuses a feed that lacks a part that the preflight needs: a missing container check, rebalance check or probe would read as "nothing to report",
// which is a start on facts that were never looked at (review L6). The probe may be nil only when the guard makes it.
func (f liveFeed) validate() error {
	switch {
	case f.world == nil, f.conns == nil, f.dial == nil, f.settings == nil:
		return errors.New("the preflight feed lacks the world, the connections, the dial or the settings")
	case f.container == nil:
		return errors.New("the preflight feed has no check whether the cluster runs in containers")
	case f.rebalance == nil:
		return errors.New("the preflight feed has no check whether a rebalance runs")
	case f.probe == nil && f.guard == nil:
		return errors.New("the preflight feed has neither a probe nor a guard to make one")
	}
	return nil
}

// dependsSQL lists, for one table, what its structure needs besides itself, each with whether a push carries it (design section 27.16). Not carried (a blocker): a column of
// a type that is not built in and is not an enum or a domain over a built-in type or a carried enum (a composite, a range, an extension's type, an enum or a domain that
// an extension owns), and an index that uses an operator class that is not built in. Carried (the sequence note of the report, not a blocker): a default that takes its
// value from a sequence (one the catalogue follows: nextval of a regclass; nextval of text has no dependency on a sequence, so the target cannot be found out and it is a blocker, review F13; the dependency of the default on its own table does not count, and only a dependency on a sequence (relkind S) counts: a default that mixes nextval of text with a reference to another relation through a regclass is a blocker)
// and an identity column. Second column: "true" when carried.
const dependsSQL = `/* kingres_depends */
SELECT 'column ' || a.attname || ' has the type ' || format_type(a.atttypid, NULL), 'false'
FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_type t ON t.oid = a.atttypid
JOIN pg_catalog.pg_type bt ON bt.oid = CASE WHEN t.typcategory = 'A' THEN t.typelem ELSE t.oid END
JOIN pg_catalog.pg_namespace n ON n.oid = bt.typnamespace
WHERE a.attrelid = $1::text::regclass AND a.attnum > 0 AND NOT a.attisdropped AND n.nspname NOT IN ('pg_catalog', 'information_schema')
  AND NOT (bt.typtype IN ('e', 'd')
	AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.pg_type'::regclass AND d.objid = bt.oid AND d.deptype = 'e')
	AND (bt.typtype = 'e' OR EXISTS (SELECT 1 FROM pg_catalog.pg_type bb JOIN pg_catalog.pg_namespace bn ON bn.oid = bb.typnamespace
		WHERE bb.oid = bt.typbasetype AND (bn.nspname = 'pg_catalog' OR (bb.typtype = 'e'
			AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d2 WHERE d2.classid = 'pg_catalog.pg_type'::regclass AND d2.objid = bb.oid AND d2.deptype = 'e'))))))
UNION ALL
SELECT 'column ' || a.attname || CASE WHEN EXISTS (SELECT 1 FROM pg_catalog.pg_depend dd WHERE dd.classid = 'pg_catalog.pg_attrdef'::regclass AND dd.objid = d.oid
	AND dd.refclassid = 'pg_catalog.pg_class'::regclass AND dd.refobjid <> d.adrelid AND dd.refobjid IN (SELECT sc.oid FROM pg_catalog.pg_class sc WHERE sc.relkind = 'S')) THEN ' takes its default from a sequence' ELSE ' calls nextval on a name that the catalogue does not follow (nextval of text)' END,
	EXISTS (SELECT 1 FROM pg_catalog.pg_depend dd WHERE dd.classid = 'pg_catalog.pg_attrdef'::regclass AND dd.objid = d.oid AND dd.refclassid = 'pg_catalog.pg_class'::regclass AND dd.refobjid <> d.adrelid AND dd.refobjid IN (SELECT sc.oid FROM pg_catalog.pg_class sc WHERE sc.relkind = 'S'))::text
FROM pg_catalog.pg_attrdef d JOIN pg_catalog.pg_attribute a ON a.attrelid = d.adrelid AND a.attnum = d.adnum
WHERE d.adrelid = $1::text::regclass AND pg_catalog.pg_get_expr(d.adbin, d.adrelid) LIKE '%nextval(%'
UNION ALL
SELECT 'column ' || a.attname || ' is an identity column', 'true'
FROM pg_catalog.pg_attribute a WHERE a.attrelid = $1::text::regclass AND a.attnum > 0 AND NOT a.attisdropped AND a.attidentity <> ''
UNION ALL
SELECT 'index ' || ic.relname || ' uses the operator class ' || oc.opcname, 'false'
FROM pg_catalog.pg_index i JOIN pg_catalog.pg_class ic ON ic.oid = i.indexrelid JOIN pg_catalog.pg_opclass oc ON oc.oid = ANY (i.indclass::oid[])
JOIN pg_catalog.pg_namespace n ON n.oid = oc.opcnamespace
WHERE i.indrelid = $1::text::regclass AND n.nspname <> 'pg_catalog'
ORDER BY 1`
