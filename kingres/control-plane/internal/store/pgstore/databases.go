// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgstore

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcsettings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transfer"
)

// databaseRow is a row of pg_database with the size and connection count.
type databaseRow struct {
	oid         uint32
	name        string
	owner       string
	encoding    string
	collate     string
	ctype       string
	connLimit   int
	sizeBytes   int64
	connections int
	// comment and ownedByService are what importdb.IsPrivate reads: a private database of a task has its marker as the comment and the service role as the owner.
	comment        string
	ownedByService bool
}

// listDatabaseRows reads pg_database; name filters to one database when
// non-empty.
func (s *Store) listDatabaseRows(ctx context.Context, name string) ([]databaseRow, error) {
	p, err := s.pool(ctx, "")
	if err != nil {
		return nil, err
	}
	rows, err := p.Query(ctx, `
SELECT d.oid, d.datname, pg_get_userbyid(d.datdba), pg_encoding_to_char(d.encoding),
       coalesce(d.datcollate, ''), coalesce(d.datctype, ''), d.datconnlimit,
       CASE WHEN has_database_privilege(d.oid, 'CONNECT') THEN pg_database_size(d.oid) ELSE 0 END,
       (SELECT count(*) FROM pg_stat_activity a WHERE a.datname = d.datname),
       coalesce(pg_catalog.shobj_description(d.oid, 'pg_database'), ''), pg_get_userbyid(d.datdba) = current_user
FROM pg_database d
WHERE NOT d.datistemplate AND d.datallowconn AND d.datname <> 'kingres_system' AND ($1 = '' OR d.datname = $1)
ORDER BY d.datname`, name)
	if err != nil {
		return nil, s.wrap("listing databases", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (databaseRow, error) {
		var d databaseRow
		err := r.Scan(&d.oid, &d.name, &d.owner, &d.encoding, &d.collate, &d.ctype, &d.connLimit, &d.sizeBytes, &d.connections, &d.comment, &d.ownedByService)
		return d, err
	})
	if err != nil {
		return nil, s.wrap("listing databases", err)
	}
	if name != "" {
		return out, nil
	}
	// The list leaves out the private databases of the cluster's own tasks (the working copy of an incoming transfer, an import, a clone or a snapshot): they are not databases of
	// the clients, and the Databases page and the selects of the Shards and Rebalance pages would offer them. One database that is asked for by its name is still answered.
	kept := out[:0]
	for _, d := range out {
		if !importdb.IsPrivate(d.name, d.comment, d.ownedByService) {
			kept = append(kept, d)
		}
	}
	return kept, nil
}

// dbProbe holds what is learned by connecting to a database.
type dbProbe struct {
	// ok is false when the database could not be probed.
	ok         bool
	tableCount int
	hasShard   bool
	hasLedger  bool
	// bucketCount is the largest colocation bucket count; nil when the
	// database has no colocation group.
	bucketCount *int
	// mode and distributeNew are the sharding mode of the database (extension 0.8); "" for an older one.
	mode          string
	distributeNew bool
	schemaCount   *int
}

func (s *Store) probeDatabase(ctx context.Context, db string) dbProbe {
	var probe dbProbe
	p, err := s.pool(ctx, db)
	if err != nil {
		return probe
	}
	err = p.QueryRow(ctx, `
SELECT (SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
        WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition
          AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'kingres', 'kingres_cp', 'kingres_snapshot')
          AND n.nspname !~ '^pg_(toast|temp)')`).Scan(&probe.tableCount)
	if err != nil {
		s.opts.Logger.Debug("cannot probe database", "database", db, "error", err)
		return dbProbe{}
	}
	probe.ok = true
	// A database whose extension schema cannot be trusted, or cannot be checked, is not readable: it is not shown as a database without sharding or ledger
	// (extguard; the monitor raises the alert).
	for _, ext := range []string{extguard.Shard, extguard.Ledger} {
		if _, err := s.extInfo(ctx, p, ext); err != nil {
			s.opts.Logger.Debug("cannot probe database: its extension schema is not usable", "database", db, "extension", ext, "error", err)
			return dbProbe{}
		}
	}
	// The relations count only when the extension is installed and its schema is trusted (extguard); the same for the sharding settings below.
	probe.hasShard, _ = s.regclassExists(ctx, p, "kingres.bucket_map")
	probe.hasLedger, _ = s.regclassExists(ctx, p, "kingres.ledger_blocks")
	if probe.hasShard {
		var n *int
		if err := p.QueryRow(ctx, "SELECT max(bucket_count) FROM kingres.colocation").Scan(&n); err == nil {
			probe.bucketCount = n
		}
		var hasMode bool
		if hasMode, _ = s.regclassExists(ctx, p, "kingres.sharding_settings"); hasMode {
			_ = p.QueryRow(ctx, "SELECT mode, distribute_new_schemas FROM kingres.sharding_settings").Scan(&probe.mode, &probe.distributeNew)
			var n int
			if err := p.QueryRow(ctx, "SELECT count(*) FROM kingres.dist_schema").Scan(&n); err == nil {
				probe.schemaCount = &n
			}
			if probe.mode == "schema" {
				probe.bucketCount = nil
			}
		}
	}
	return probe
}

// durabilityOf maps a synchronous_commit value to the API enum.
func durabilityOf(v string) string {
	switch strings.ToLower(v) {
	case "local", "off":
		return "async"
	case "remote_apply":
		return "syncApply"
	default:
		return "sync"
	}
}

// databaseDurability reads a per-database synchronous_commit setting.
func (s *Store) databaseDurability(ctx context.Context, oid uint32, fallback string) string {
	p, err := s.pool(ctx, "")
	if err != nil {
		return fallback
	}
	var v string
	err = p.QueryRow(ctx, `SELECT split_part(c, '=', 2) FROM pg_db_role_setting r, unnest(r.setconfig) c
		WHERE r.setdatabase = $1 AND r.setrole = 0 AND c LIKE 'synchronous\_commit=%'`, oid).Scan(&v)
	if err != nil {
		return fallback
	}
	return durabilityOf(v)
}

func (s *Store) buildDatabases(ctx context.Context, name string) ([]api.Database, error) {
	rows, err := s.listDatabaseRows(ctx, name)
	if err != nil {
		return nil, err
	}
	cat, err := s.loadCatalog(ctx)
	if err != nil {
		return nil, err
	}
	settings, err := s.ClusterSettings(ctx)
	if err != nil {
		return nil, err
	}
	summary, err := s.ClusterSummary(ctx)
	if err != nil {
		return nil, err
	}
	recorded, err := s.dbSettings(ctx)
	if err != nil {
		return nil, err
	}
	adopted, err := s.dbAdoptions(ctx)
	if err != nil {
		return nil, err
	}
	replicas := cat.replicaCount()
	dead := s.deadServers(ctx, cat)
	out := make([]api.Database, 0, len(rows))
	for _, r := range rows {
		probe := s.probeDatabase(ctx, r.name)
		db := newDatabase(r, probe, replicas, s.databaseDurability(ctx, r.oid, settings.DefaultDurability))
		if st, ok := recorded[r.name]; ok {
			by, at, mode := st.createdBy, st.createdAt, st.ledgerMode
			db.CreatedBy, db.CreatedAt = &by, &at
			db.Managed = true
			if a, ok := adopted[r.name]; ok {
				db.Adoption = &a
			}
			db.Ledger.Mode, db.Ledger.DigestIntervalSeconds = &mode, st.digest
			db.ApproximateAggregates = &api.DatabaseApproximate{Enabled: st.approxEnabled, CountDistinct: st.approxDistinct}
			if st.sharding && st.bucketCnt != nil && db.Sharding.BucketCount == nil {
				db.Sharding.BucketCount = st.bucketCnt
			}
		}
		if probe.hasShard {
			stats, _, err := s.bucketStats(ctx, r.name, nil)
			if err != nil {
				return nil, err
			}
			var unavailable, under int
			for g, gb := range stats {
				un, ur := groupHealthLive(cat, g, replicas, dead)
				if un {
					unavailable += gb.held()
				} else if ur {
					under += gb.held()
				}
			}
			db.Health = api.DatabaseHealth{UnderReplicatedBuckets: &under, UnavailableBuckets: &unavailable}
			// The ledger chains this server reads are those of its own shard group (see
			// ledgerStatus); the summary says so instead of implying it covers the others.
			own := int32(-1)
			if id, err := s.localNodeID(ctx); err == nil {
				for _, n := range cat.nodes {
					if n.ID == id {
						own = n.Group
					}
				}
			}
			unc := []int32{}
			for g := range stats {
				if g != own {
					unc = append(unc, g)
				}
			}
			sort.Slice(unc, func(i, j int) bool { return unc[i] < unc[j] })
			complete := len(unc) == 0
			db.LedgerSummary.Complete, db.LedgerSummary.UncoveredShardGroupIDs = &complete, unc
			db.RebalanceRequired = summary.RebalanceNeeded
		}
		if probe.hasLedger {
			s.fillLedgerSummary(ctx, r.name, &db)
		}
		out = append(out, db)
	}
	return out, nil
}

// Databases implements store.Store.
func (s *Store) Databases(ctx context.Context) ([]api.Database, error) {
	return s.buildDatabases(ctx, "")
}

// Database implements store.Store.
func (s *Store) Database(ctx context.Context, name string) (api.Database, error) {
	dbs, err := s.buildDatabases(ctx, name)
	if err != nil {
		return api.Database{}, err
	}
	if len(dbs) == 0 {
		return api.Database{}, store.ErrNotFound
	}
	return dbs[0], nil
}

// requireDatabase returns the pool of an existing, connectable database or
// store.ErrNotFound. The existence check keeps arbitrary names from creating
// connection pools.
func (s *Store) requireDatabase(ctx context.Context, name string) (*dbHandle, error) {
	rows, err := s.listDatabaseRows(ctx, name)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 || name == "" {
		return nil, store.ErrNotFound
	}
	p, err := s.pool(ctx, name)
	if err != nil {
		return nil, err
	}
	return &dbHandle{name: name, pool: p}, nil
}

// ClusterSettings implements store.Store. Nothing is persisted yet, so the
// values are derived from the catalog and PostgreSQL settings, and the
// auto-failover and rebalance values are the defaults of the contract.
func (s *Store) ClusterSettings(ctx context.Context) (api.ClusterSettings, error) {
	p, err := s.pool(ctx, "")
	if err != nil {
		return api.ClusterSettings{}, err
	}
	cat, err := s.loadCatalog(ctx)
	if err != nil {
		return api.ClusterSettings{}, err
	}
	var sc string
	if err := p.QueryRow(ctx, "SELECT current_setting('synchronous_commit')").Scan(&sc); err != nil {
		return api.ClusterSettings{}, s.wrap("reading synchronous_commit", err)
	}
	shard, err := s.regclassExists(ctx, p, "kingres.node")
	if err != nil {
		return api.ClusterSettings{}, err
	}
	ledger, err := s.regclassExists(ctx, p, "kingres.ledger_blocks")
	if err != nil {
		return api.ClusterSettings{}, err
	}
	out := api.ClusterSettings{
		DefaultReplicaCount: cat.replicaCount(),
		DefaultDurability:   durabilityOf(sc),
		AutoFailover:        api.AutoFailoverSettings{Enabled: false, TimeoutSeconds: 120, MaxCount: 1},
		Rebalance: api.RebalanceSettings{MaxConcurrentMoves: 4, Strategy: "byBucketCount", MaxMovesPerServer: 2, MaxMoveAttempts: 3,
			MaxDiskUsedFraction: 0.85, MaxStandbyLagBytes: 64 << 20, Automatic: defaultAutomatic()},
		Features:  api.FeatureFlags{Sharding: shard, Ledger: ledger},
		Restart:   api.RestartState{ServerIDs: []string{}},
		Clock:     &api.ClockSettings{MaxDifferenceMs: 1000},
		Analytics: &api.AnalyticsSettings{},
	}
	dt := transfer.DefaultSettings()
	lt := livetransfer.Defaults()
	cdc := cdcsettings.Defaults()
	out.Cdc = cdcsettings.Nest(cdc)
	out.LiveTransfer = &lt
	out.DataTransfer = dt.API()
	// Values the administrator set (kingres_cp.cluster_setting) win over the
	// defaults derived from the catalogs.
	if ok, _ := s.regclassExists(ctx, p, "kingres_cp.cluster_setting"); ok {
		rows, err := p.Query(ctx, "SELECT key, value FROM kingres_cp.cluster_setting")
		if err != nil {
			return out, s.wrap("reading kingres_cp.cluster_setting", err)
		}
		defer rows.Close()
		var liveProblems []error
		for rows.Next() {
			var k string
			var v []byte
			if err := rows.Scan(&k, &v); err != nil {
				return out, s.wrap("reading kingres_cp.cluster_setting", err)
			}
			var n int
			var str string
			var b bool
			switch k {
			case "replica.default":
				if json.Unmarshal(v, &n) == nil {
					out.DefaultReplicaCount = n
				}
			case "durability.default":
				if json.Unmarshal(v, &str) == nil {
					out.DefaultDurability = str
				}
			case "autoFailover.enabled":
				if json.Unmarshal(v, &b) == nil {
					out.AutoFailover.Enabled = b
				}
			case "autoFailover.timeoutSeconds":
				if json.Unmarshal(v, &n) == nil {
					out.AutoFailover.TimeoutSeconds = n
				}
			case "autoFailover.eventsSinceReset":
				if json.Unmarshal(v, &n) == nil {
					out.AutoFailover.EventsSinceReset = n
				}
			case "autoFailover.maxCount":
				if json.Unmarshal(v, &n) == nil {
					out.AutoFailover.MaxCount = n
				}
			case "clock.maxDifferenceMs":
				if json.Unmarshal(v, &n) == nil {
					out.Clock = &api.ClockSettings{MaxDifferenceMs: n}
				}
			case "analytics.allowNonSuperuserOwners":
				if json.Unmarshal(v, &b) == nil {
					out.Analytics = &api.AnalyticsSettings{AllowNonSuperuserOwners: b}
				}
			case "rebalance.maxConcurrentMoves":
				if json.Unmarshal(v, &n) == nil {
					out.Rebalance.MaxConcurrentMoves = n
				}
			case "rebalance.strategy":
				if json.Unmarshal(v, &str) == nil {
					out.Rebalance.Strategy = str
				}
			case "rebalance.threshold":
				var f float64
				if json.Unmarshal(v, &f) == nil && string(v) != "null" {
					out.Rebalance.Threshold = &f
				}
			case "rebalance.maxMovesPerServer":
				if json.Unmarshal(v, &n) == nil {
					out.Rebalance.MaxMovesPerServer = n
				}
			case "rebalance.maxMoveAttempts":
				if json.Unmarshal(v, &n) == nil {
					out.Rebalance.MaxMoveAttempts = n
				}
			case "rebalance.maxDiskUsedFraction":
				var f float64
				if json.Unmarshal(v, &f) == nil {
					out.Rebalance.MaxDiskUsedFraction = f
				}
			case "rebalance.automatic.enabled", "rebalance.automatic.strategy", "rebalance.automatic.threshold", "rebalance.automatic.checkIntervalSeconds",
				"rebalance.automatic.settleSeconds", "rebalance.automatic.settleAfterTopologySeconds", "rebalance.automatic.minIntervalSeconds",
				"rebalance.automatic.failoverSettleSeconds", "rebalance.automatic.window":
				applyAutomatic(out.Rebalance.Automatic, strings.TrimPrefix(k, "rebalance.automatic."), v)
			case "rebalance.maxStandbyLagBytes":
				var b int64
				if json.Unmarshal(v, &b) == nil {
					out.Rebalance.MaxStandbyLagBytes = b
				}
			default:
				dt.Apply(k, v)
				if strings.HasPrefix(k, cdcsettings.KeyPrefix) {
					_ = cdc.Apply(k, v)
				}
				if err := livetransfer.Apply(&lt, k, v); err != nil {
					liveProblems = append(liveProblems, err)
				}
			}
		}
		out.DataTransfer = dt.API()
		out.LiveTransfer = &lt
		out.Cdc = cdcsettings.Nest(cdc)
		s.logLiveRows(liveProblems)
		if err := rows.Err(); err != nil {
			return out, s.wrap("reading kingres_cp.cluster_setting", err)
		}
	}
	return out, nil
}

func modeFlag(p dbProbe) *bool {
	if p.mode == "" {
		return nil
	}
	b := p.distributeNew
	return &b
}

// newDatabase builds the response for one database. Values that no catalog
// provides are left nil, which the API reports as null ("not available"):
// the ledger mode and digest interval (not stored anywhere), the commit rate
// and the ledger verification state. A database without a shard catalog has
// no buckets, so its bucket health is a true 0.
func newDatabase(r databaseRow, probe dbProbe, replicas int, durability string) api.Database {
	zero := 0
	db := api.Database{
		Name: r.name, Status: "ready",
		General: api.DatabaseGeneral{Owner: &r.owner, Encoding: &r.encoding, LCCollate: &r.collate,
			LCCtype: &r.ctype, ConnectionLimit: &r.connLimit},
		Sharding:    api.ShardingSettings{Enabled: probe.hasShard, BucketCount: probe.bucketCount, Mode: probe.mode, DistributeNewSchemas: modeFlag(probe)},
		Replication: api.ReplicationSettings{Durability: &durability, ReplicaCount: replicas},
		Stats:       api.DatabaseStats{SizeBytes: &r.sizeBytes, ActiveConnections: &r.connections},
		Health:      api.DatabaseHealth{UnderReplicatedBuckets: &zero, UnavailableBuckets: &zero},
	}
	if probe.ok {
		tables := probe.tableCount
		db.Stats.TableCount = &tables
		db.Stats.DistributedSchemaCount = probe.schemaCount
	}
	if !probe.hasLedger {
		off := "off"
		db.Ledger.Mode = &off // no ledger catalog: the ledger is certainly off
	}
	return db
}

// encodingsNotForServers lists the client-only encodings that
// pg_encoding_to_char knows but a database cannot use.
var encodingsNotForServers = []string{"BIG5", "GBK", "GB18030", "JOHAB", "SJIS", "SHIFT_JIS_2004", "UHC"}

// DatabaseCreateOptions implements store.Store. Encodings and locales come
// from the PostgreSQL catalogs; the defaults are the encoding and locale of
// template1, which is what CREATE DATABASE uses when none is given.
func (s *Store) DatabaseCreateOptions(ctx context.Context) (api.DatabaseCreateOptions, error) {
	p, err := s.pool(ctx, "")
	if err != nil {
		return api.DatabaseCreateOptions{}, err
	}
	out := api.DatabaseCreateOptions{
		Encodings: []api.EncodingOption{}, Collations: []api.CollationOption{},
		BucketCount:   api.IntegerRange{Default: 128, Minimum: 1, Maximum: 4096},
		ShardingModes: []string{"row", "schema", "both"}, ShardingModeDefault: "row",
		LedgerDigestIntervalSeconds: api.IntegerRange{Default: 3600, Minimum: 60, Maximum: 86400},
	}
	var defEnc, defCollate string
	if err := p.QueryRow(ctx, `SELECT pg_encoding_to_char(encoding), coalesce(datcollate, '')
		FROM pg_database WHERE datname = 'template1'`).Scan(&defEnc, &defCollate); err != nil {
		return out, s.wrap("reading template1", err)
	}
	rows, err := p.Query(ctx, `SELECT pg_encoding_to_char(i) FROM generate_series(0, 60) i
		WHERE pg_encoding_to_char(i) <> '' AND NOT pg_encoding_to_char(i) = ANY($1) ORDER BY 1`, encodingsNotForServers)
	if err != nil {
		return out, s.wrap("listing encodings", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return out, s.wrap("listing encodings", err)
	}
	for _, n := range names {
		out.Encodings = append(out.Encodings, api.EncodingOption{Name: n, IsDefault: n == defEnc})
	}
	// libc collations; collencoding -1 means the name works with every encoding.
	crows, err := p.Query(ctx, `SELECT collname, array_agg(DISTINCT pg_encoding_to_char(collencoding)) FILTER (WHERE collencoding >= 0),
			bool_or(collencoding < 0)
		FROM pg_collation WHERE collprovider = 'c' GROUP BY collname ORDER BY collname`)
	if err != nil {
		return out, s.wrap("listing collations", err)
	}
	defer crows.Close()
	for crows.Next() {
		var name string
		var encs []string
		var all bool
		if err := crows.Scan(&name, &encs, &all); err != nil {
			return out, s.wrap("scanning collations", err)
		}
		opt := api.CollationOption{Name: name, IsDefault: name == defCollate}
		if !all {
			opt.Encodings = encs
		}
		out.Collations = append(out.Collations, opt)
	}
	if err := crows.Err(); err != nil {
		return out, s.wrap("listing collations", err)
	}
	// pg_collation also holds aliases (en_US for en_US.utf8) that CREATE DATABASE cannot use, because the operating system has no locale of that name:
	// the dialog must not offer a name that the create request refuses. Each name is tried the way the create request tries it (newlocale() through CREATE
	// COLLATION in a rolled-back savepoint); the default of template1 stays whatever the probe says.
	if usable, err := s.usableLibcLocales(ctx, p, out.Collations); err != nil {
		return out, err
	} else {
		out.Collations = usable
	}
	// template1's locale may be a name that pg_collation does not list.
	found := false
	for _, c := range out.Collations {
		if c.IsDefault {
			found = true
		}
	}
	if !found && defCollate != "" {
		out.Collations = append(out.Collations, api.CollationOption{Name: defCollate, IsDefault: true})
	}
	settings, err := s.ClusterSettings(ctx)
	if err != nil {
		return out, err
	}
	out.ReplicaCount = settings.DefaultReplicaCount
	out.DefaultDurability = settings.DefaultDurability
	return out, nil
}

// usableLibcLocales keeps the collations that the instance can use as the locale of a database. A probe that fails for another reason than a missing
// locale (SQLSTATE 22023) is an error, so that a broken connection does not empty the list. The answer for a name is kept for the run of the instance (the operating
// system's locales do not change under a running postmaster; a restart or another PostgreSQL version has another key), so the page that lists the options does not run one
// CREATE COLLATION for each row of pg_collation at every request.
func (s *Store) usableLibcLocales(ctx context.Context, p *pgxpool.Pool, in []api.CollationOption) ([]api.CollationOption, error) {
	cc := p.Config().ConnConfig
	var started time.Time
	var version string
	if err := p.QueryRow(ctx, `SELECT pg_postmaster_start_time(), current_setting('server_version')`).Scan(&started, &version); err != nil {
		return nil, s.wrap("probing the locales", err)
	}
	key := fmt.Sprintf("%s:%d|%s|%d", cc.Host, cc.Port, version, started.UnixNano())
	var tx pgx.Tx
	defer func() {
		if tx != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
	}()
	return s.locales.filter(key, in, func(name string) (bool, error) {
		if tx == nil {
			var err error
			if tx, err = p.Begin(ctx); err != nil {
				return false, s.wrap("probing the locales", err)
			}
		}
		sp, err := tx.Begin(ctx)
		if err != nil {
			return false, s.wrap("probing the locales", err)
		}
		usable, err := probeLocale(ctx, sp, name)
		_ = sp.Rollback(context.WithoutCancel(ctx))
		if err != nil {
			return false, s.wrap("probing the locales", err)
		}
		return usable, nil
	})
}

// localeProbeSQL tries the locale named by the setting kingres_probe.locale and leaves yes or no in kingres_probe.usable. The error of a missing locale is caught in the
// block, so PostgreSQL does not write "could not create locale" to its log for every alias of pg_collation (each server did, after every start).
const localeProbeSQL = `DO $probe$
BEGIN
	EXECUTE pg_catalog.format('CREATE COLLATION pg_temp.kingres_locale_probe (provider = libc, locale = %L)', pg_catalog.current_setting('kingres_probe.locale'));
	PERFORM pg_catalog.set_config('kingres_probe.usable', 'yes', true);
EXCEPTION WHEN invalid_parameter_value THEN
	PERFORM pg_catalog.set_config('kingres_probe.usable', 'no', true);
END
$probe$`

// probeLocale says whether the operating system of the instance has the locale. The caller rolls the transaction back, which removes the collation and the settings.
func probeLocale(ctx context.Context, tx pgx.Tx, name string) (bool, error) {
	if _, err := tx.Exec(ctx, "SELECT pg_catalog.set_config('kingres_probe.locale', $1, true)", name); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, localeProbeSQL); err != nil {
		return false, err
	}
	var usable string
	err := tx.QueryRow(ctx, "SELECT pg_catalog.current_setting('kingres_probe.usable')").Scan(&usable)
	return usable == "yes", err
}

// localeCache remembers which locale names an instance could use, for one run of that instance (its key).
type localeCache struct {
	mu   sync.Mutex
	key  string
	know map[string]bool
}

// filter keeps the collations that are the default or that probe says are usable; a name that the cache knows for key is not probed again, an error is not remembered.
func (c *localeCache) filter(key string, in []api.CollationOption, probe func(name string) (bool, error)) ([]api.CollationOption, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.key != key || c.know == nil {
		c.key, c.know = key, map[string]bool{}
	}
	out := make([]api.CollationOption, 0, len(in))
	for _, col := range in {
		if col.IsDefault {
			out = append(out, col)
			continue
		}
		ok, known := c.know[col.Name]
		if !known {
			var err error
			if ok, err = probe(col.Name); err != nil {
				return nil, err
			}
			c.know[col.Name] = ok
		}
		if ok {
			out = append(out, col)
		}
	}
	return out, nil
}

// ledgerSummaryTimeout bounds the ledger status read of one database for the database list.
const ledgerSummaryTimeout = 4 * time.Second

// fillLedgerSummary fills Database.ledgerSummary from the source GET /databases/{name}/ledger
// reads (ledgerStatus), so the two answers agree: the verification state, the highest verified
// block height (the minimum over the chains read; null when a chain has no verified height)
// and the coverage (complete, uncoveredShardGroupIds). When the status cannot be read the
// summary keeps what it had (null: not available).
func (s *Store) fillLedgerSummary(ctx context.Context, name string, db *api.Database) {
	// One database that does not answer must not hold up the list of all of them.
	ctx, cancel := context.WithTimeout(ctx, ledgerSummaryTimeout)
	defer cancel()
	p, err := s.pool(ctx, name)
	if err != nil {
		return
	}
	st, err := s.ledgerStatus(ctx, &dbHandle{name: name, pool: p})
	if err != nil {
		s.opts.Logger.Debug("cannot read the ledger status for the database summary", "database", name, "error", err)
		return
	}
	applyLedgerStatus(db, st)
}

// applyLedgerStatus copies the summary fields of a ledger status into the database.
func applyLedgerStatus(db *api.Database, st api.LedgerStatus) {
	db.LedgerSummary.VerificationState = st.VerificationState
	db.LedgerSummary.LastVerifiedBlockHeight = minVerifiedHeight(st.Chains)
	complete := st.Complete
	db.LedgerSummary.Complete, db.LedgerSummary.UncoveredShardGroupIDs = &complete, st.UncoveredShardGroupIDs
}

// minVerifiedHeight is the lowest lastVerifiedBlockHeight over the chains; nil when there is no chain
// or any chain has none (the summary then cannot claim a height for the whole database).
func minVerifiedHeight(chains []api.LedgerChainStatus) *int64 {
	var out *int64
	for _, c := range chains {
		if c.LastVerifiedBlockHeight == nil {
			return nil
		}
		if out == nil || *c.LastVerifiedBlockHeight < *out {
			v := *c.LastVerifiedBlockHeight
			out = &v
		}
	}
	return out
}
