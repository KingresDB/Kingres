// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
)

// Phase 15, extension management: what kingresd reads of the servers and of a database. The read side is one interface (extReader) so that the catalogue,
// the plan, the feature set and the tasks are tested with fakes and, in the PostgreSQL-backed tests, with the real implementation.

// extInstalled is an extension installed in a database on one server.
type extInstalled struct {
	Version string `json:"version"`
	Schema  string `json:"schema"`
}

// extServerState is what one server says about the extensions of one database.
type extServerState struct {
	Server string
	// Reachable is false when the server could not be read; the other members are then empty.
	Reachable bool
	// Major is the PostgreSQL major version of the server.
	Major int
	// Available maps a name of pg_available_extensions to its default version.
	Available map[string]string
	// Installed maps a name of pg_extension to its version and schema.
	Installed map[string]extInstalled
	// Preload is shared_preload_libraries of the server's instance as it runs.
	Preload []string
	// PreloadConfigured is the list the configuration files of the instance say (what a restart will load) and PreloadPending says that it differs from
	// the running one.
	PreloadConfigured []string
	PreloadPending    bool
	// Digests maps a path of the registry ($extdir/...) to the SHA-256 of the file on the server, "" for a file that is not there. DigestsErr is set
	// when the files could not be read at all (the digest state is then unknown).
	Digests    map[string]string
	DigestsErr string
}

// featureUse is the use of one KingresDB feature in one database, as the catalogues say.
type featureUse struct {
	// Known is false when the use cannot be read (the catalogue is not there).
	Known   bool
	Count   int
	Objects []string
}

// extReader reads the servers and the database. The production implementation is pgExtReader.
type extReader interface {
	// ServerState reads one server (this one directly, the others through the leader's exec call); paths are the registry paths whose digests are wanted.
	ServerState(ctx context.Context, server, db string, paths []string) (extServerState, error)
	// FeatureUse reads the use of every feature in the database from the catalogues of this server.
	FeatureUse(ctx context.Context, db string) (map[string]featureUse, error)
	// Dependents lists, on this server, the objects of the database that depend on the extension; total can be above the length of the list.
	Dependents(ctx context.Context, db, ext string) (total int, items []api.ExtensionDependent, err error)
}

func (o *Ops) extReaderOrDefault() extReader {
	if o.extReaderOverride != nil {
		return o.extReaderOverride
	}
	return pgExtReader{o: o}
}

type pgExtReader struct{ o *Ops }

// pathRE is the charset of a registry path that is put into a query: the registry validates the prefix; this check keeps a quote or a backslash out.
var pathRE = regexp.MustCompile(`^\$extdir/[A-Za-z0-9._/+-]+$`)

const stateSQL = `SELECT jsonb_build_object(
 'major', current_setting('server_version_num')::int / 10000,
 'available', (SELECT coalesce(jsonb_object_agg(name, default_version), '{}'::jsonb) FROM pg_catalog.pg_available_extensions),
 'installed', (SELECT coalesce(jsonb_object_agg(e.extname, jsonb_build_object('version', e.extversion, 'schema', n.nspname)), '{}'::jsonb)
               FROM pg_catalog.pg_extension e JOIN pg_catalog.pg_namespace n ON n.oid = e.extnamespace),
 'preload', current_setting('shared_preload_libraries'),
 'configured', (SELECT setting FROM pg_catalog.pg_file_settings WHERE name = 'shared_preload_libraries' ORDER BY seqno DESC LIMIT 1),
 'pending', coalesce((SELECT pending_restart FROM pg_catalog.pg_settings WHERE name = 'shared_preload_libraries'), false))::text`

// digestSQL builds the query that reads the digests of the files of the registry. The extensions directory is the directory "extensions" next to the
// binary directory of the installation (pg_config BINDIR), so it follows the installed layout of the package.
func digestSQL(paths []string) (string, error) {
	var parts []string
	for _, p := range paths {
		if !pathRE.MatchString(p) || strings.Contains(p, "..") {
			return "", fmt.Errorf("the path %q is not a path of the extensions directory", p)
		}
		rel := strings.TrimPrefix(p, extregistry.ExtdirPrefix)
		f := "(SELECT regexp_replace(setting, '/[^/]*$', '') FROM pg_catalog.pg_config WHERE name = 'BINDIR') || '/extensions/" + rel + "'"
		parts = append(parts, "'"+p+"', (SELECT CASE WHEN (pg_catalog.pg_stat_file(f, true)).size IS NULL THEN NULL ELSE encode(sha256(pg_catalog.pg_read_binary_file(f)), 'hex') END FROM (SELECT "+f+" AS f) q)")
	}
	if len(parts) == 0 {
		return "", nil
	}
	return "SELECT jsonb_build_object(" + strings.Join(parts, ", ") + ")::text", nil
}

func (p pgExtReader) one(ctx context.Context, server, db, sql string) (string, error) {
	if server == p.o.ServerHost || server == "" {
		if p.o.Service == nil {
			return "", errors.New("this server has no managed instance")
		}
		c, err := p.o.Service.ServiceConn(ctx, db)
		if err != nil {
			return "", err
		}
		defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
		var s string
		return s, c.QueryRow(ctx, sql).Scan(&s)
	}
	if p.o.Remote == nil {
		return "", peerclient.ErrUnreachable
	}
	rows, err := p.o.Remote.Query(ctx, server, db, sql)
	if err != nil {
		return "", err
	}
	if len(rows) != 1 || len(rows[0]) != 1 {
		return "", errors.New("the answer has no row")
	}
	s, _ := rows[0][0].(string)
	return s, nil
}

func (p pgExtReader) ServerState(ctx context.Context, server, db string, paths []string) (extServerState, error) {
	st := extServerState{Server: server}
	raw, err := p.one(ctx, server, db, stateSQL)
	if err != nil {
		return st, err
	}
	var v struct {
		Major      int                     `json:"major"`
		Available  map[string]string       `json:"available"`
		Installed  map[string]extInstalled `json:"installed"`
		Preload    string                  `json:"preload"`
		Configured *string                 `json:"configured"`
		Pending    bool                    `json:"pending"`
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return st, fmt.Errorf("the state of server %s is not valid: %w", server, err)
	}
	st.Reachable, st.Major, st.Available, st.Installed = true, v.Major, v.Available, v.Installed
	st.Preload = splitLibraries(v.Preload)
	st.PreloadPending = v.Pending
	if v.Configured != nil {
		st.PreloadConfigured = splitLibraries(*v.Configured)
	}
	st.Digests = map[string]string{}
	if q, err := digestSQL(paths); err != nil {
		st.DigestsErr = err.Error()
	} else if q != "" {
		raw, err := p.one(ctx, server, db, q)
		if err != nil {
			st.DigestsErr = "the files could not be read"
			return st, nil
		}
		var d map[string]*string
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			st.DigestsErr = "the files could not be read"
			return st, nil
		}
		for k, s := range d {
			if s != nil {
				st.Digests[k] = *s
			} else {
				st.Digests[k] = ""
			}
		}
	}
	return st, nil
}

// featureQuery is how the use of one feature is read: the relations that must exist for the feature to have anything in them (when one does not exist the
// feature is not in use: its extension is not installed), and a query that returns the count and at most 20 names.
type featureQuery struct {
	relations []string
	sql       string
}

var featureQueries = map[string]featureQuery{
	extregistry.FeatureSharding: {[]string{"kingres.dist_table", "kingres.dist_schema"}, `SELECT count(*), coalesce((array_agg(n ORDER BY n))[1:20], '{}'::text[])
  FROM (SELECT (SELECT n.nspname || '.' || c.relname FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace WHERE c.oid = relid) n FROM kingres.dist_table UNION ALL SELECT 'schema ' || nsp::text FROM kingres.dist_schema) x`},
	extregistry.FeatureMoves: {[]string{"kingres.bucket_move"}, `SELECT count(*), coalesce((array_agg(n ORDER BY n))[1:20], '{}'::text[])
  FROM (SELECT 'colocation ' || colocation_id || ' bucket ' || bucket n FROM kingres.bucket_move) x`},
	extregistry.FeatureTimepart: {[]string{"kingres.timepart_policy"}, `SELECT count(*), coalesce((array_agg(n ORDER BY n))[1:20], '{}'::text[])
  FROM (SELECT schema_name || '.' || table_name n FROM kingres.timepart_policy) x`},
	extregistry.FeatureColumnar: {nil, `SELECT count(*), coalesce((array_agg(n ORDER BY n))[1:20], '{}'::text[])
  FROM (SELECT cn.nspname || '.' || c.relname n FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace cn ON cn.oid = c.relnamespace JOIN pg_catalog.pg_am a ON a.oid = c.relam
        WHERE a.amname = 'kingres_columnar' AND c.relkind IN ('r', 'm', 'p')) x`},
	extregistry.FeatureLedger: {[]string{"kingres.ledger_table"}, `SELECT count(*), coalesce((array_agg(n ORDER BY n))[1:20], '{}'::text[])
  FROM (SELECT (SELECT n.nspname || '.' || c.relname FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace WHERE c.oid = relid) n FROM kingres.ledger_table) x`},
	extregistry.FeatureSketch: {nil, `SELECT count(*), coalesce(array_agg('kingres_shard.enable_sketch_pushdown = on'::text), '{}'::text[]) FROM pg_catalog.pg_extension
  WHERE extname = 'kingres_sketch' AND coalesce(current_setting('kingres_shard.enable_sketch_pushdown', true), 'off') = 'on'`},
	extregistry.FeaturePushdown: {nil, `SELECT count(*), coalesce(array_agg('kingres_sketch'::text), '{}'::text[]) FROM pg_catalog.pg_extension
  WHERE extname = 'kingres_sketch' AND coalesce(current_setting('kingres_shard.shippable_extensions', true), 'all') <> 'none'`},
}

func (p pgExtReader) FeatureUse(ctx context.Context, db string) (map[string]featureUse, error) {
	if p.o.Service == nil {
		return nil, errors.New("this server has no managed instance")
	}
	c, err := p.o.Service.ServiceConn(ctx, db)
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	out := map[string]featureUse{}
	for _, f := range extregistry.Features {
		q := featureQueries[f]
		absent := false
		for _, rel := range q.relations {
			var there bool
			if err := c.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, rel).Scan(&there); err != nil {
				return nil, fmt.Errorf("reading the use of the feature %s: %w", f, err)
			}
			absent = absent || !there
		}
		if absent {
			out[f] = featureUse{Known: true}
			continue
		}
		var n int64
		var objs []string
		if err := c.QueryRow(ctx, q.sql).Scan(&n, &objs); err != nil {
			return nil, fmt.Errorf("reading the use of the feature %s: %w", f, err)
		}
		out[f] = featureUse{Known: true, Count: int(n), Objects: objs}
	}
	return out, nil
}

// dependentsSQL lists the objects of the database that depend on the extension: a column, index, default, view, function, trigger, constraint or type that
// uses a member of the extension (a type, an operator class, a function) and is not itself a member. The entries of the operator classes (pg_amop, pg_amproc)
// are not listed: they belong to the extension.
const dependentsSQL = `SELECT DISTINCT pg_catalog.pg_describe_object(d.classid, d.objid, d.objsubid)
FROM pg_catalog.pg_depend d JOIN pg_catalog.pg_extension e ON e.extname = $1
WHERE d.deptype = 'n'
  AND d.classid IN ('pg_class'::regclass, 'pg_attrdef'::regclass, 'pg_proc'::regclass, 'pg_trigger'::regclass, 'pg_type'::regclass, 'pg_constraint'::regclass, 'pg_rewrite'::regclass)
  AND EXISTS (SELECT 1 FROM pg_catalog.pg_depend m WHERE m.refclassid = 'pg_extension'::regclass AND m.refobjid = e.oid AND m.deptype = 'e'
              AND m.classid = d.refclassid AND m.objid = d.refobjid)
  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend x WHERE x.classid = d.classid AND x.objid = d.objid AND x.refclassid = 'pg_extension'::regclass
                  AND x.refobjid = e.oid AND x.deptype = 'e')
ORDER BY 1`

func (p pgExtReader) Dependents(ctx context.Context, db, ext string) (int, []api.ExtensionDependent, error) {
	if p.o.Service == nil {
		return 0, nil, errors.New("this server has no managed instance")
	}
	c, err := p.o.Service.ServiceConn(ctx, db)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	rows, err := c.Query(ctx, dependentsSQL, ext)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	var out []api.ExtensionDependent
	total := 0
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return 0, nil, err
		}
		total++
		if len(out) < 50 {
			out = append(out, api.ExtensionDependent{Kind: dependentKind(s), Name: s})
		}
	}
	if err := rows.Err(); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, err
	}
	return total, out, nil
}

// splitLibraries reads a shared_preload_libraries value: names separated by commas, with optional blanks, double quotes and a .so suffix.
func splitLibraries(s string) []string {
	var out []string
	for _, l := range strings.Split(s, ",") {
		if l = strings.TrimSuffix(strings.Trim(strings.TrimSpace(l), `"`), ".so"); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// dependentKind turns the start of a pg_describe_object text into the kind of the contract.
func dependentKind(s string) string {
	if strings.HasPrefix(s, "column ") || (strings.HasPrefix(s, "table ") && strings.Contains(s, " column ")) {
		return "column"
	}
	for prefix, kind := range map[string]string{"index ": "index", "view ": "view", "materialized view ": "view", "function ": "function", "trigger ": "trigger", "type ": "type",
		"default value for ": "default", "rule ": "view", "constraint ": "table", "table ": "table"} {
		if strings.HasPrefix(s, prefix) {
			return kind
		}
	}
	return "table"
}

// ServerMajor is the PostgreSQL major of the cluster as the reachable servers report it: the smallest, 0 when no server answered.
func majorOf(states []extServerState) int {
	m := 0
	for _, s := range states {
		if s.Reachable && (m == 0 || s.Major < m) {
			m = s.Major
		}
	}
	return m
}

var _ = strconv.Itoa
