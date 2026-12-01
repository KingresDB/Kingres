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
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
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
	// Settings maps the settings that an entry of the registry requires to their value on the server (a setting of a library that is not loaded is not there).
	Settings map[string]string
	// Platform is the platform line of share/BUILD-INFO of the server's installation ("" when there is none: the default platform).
	Platform string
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
	// FeatureUse reads the use of every feature in the database from the catalogues of one server (this one directly, the others through the leader's exec call).
	FeatureUse(ctx context.Context, server, db string) (map[string]featureUse, error)
	// Dependents lists, on one server, the objects of the database that depend on the extension; total can be above the length of the list.
	Dependents(ctx context.Context, server, db, ext string) (total int, items []api.ExtensionDependent, err error)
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
 'platform', (SELECT substring(pg_catalog.pg_read_file(regexp_replace(setting, '/[^/]*$', '') || '/share/BUILD-INFO', true) from '(?n)^platform: ([A-Za-z0-9_-]+)$') FROM pg_catalog.pg_config WHERE name = 'BINDIR'),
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
		// The file that PostgreSQL loads or reads is another path (a library from the library directory, the control file and the scripts from the share directory), reached
		// by a link to the file above. The digest of the entry is the one of the file above only when the file at the loaded path has the same bytes: a copy that was put
		// there by hand, or a link that points elsewhere, gives "<copy digest>!=<loaded digest>", which is never the registry's: both digests are visible, and a wrong copy under a right loaded file is a mismatch too.
		base := rel[strings.LastIndex(rel, "/")+1:]
		loaded := "(SELECT setting FROM pg_catalog.pg_config WHERE name = 'SHAREDIR') || '/extension/" + base + "'"
		if strings.HasSuffix(base, ".so") {
			loaded = "(SELECT setting FROM pg_catalog.pg_config WHERE name = 'PKGLIBDIR') || '/" + base + "'"
		}
		dig := func(expr string) string {
			return "(SELECT CASE WHEN (pg_catalog.pg_stat_file(f, true)).size IS NULL THEN NULL ELSE encode(sha256(pg_catalog.pg_read_binary_file(f)), 'hex') END FROM (SELECT " + expr + " AS f) q)"
		}
		parts = append(parts, "'"+p+"', (SELECT CASE WHEN c IS NULL OR l IS NULL THEN NULL WHEN c = l THEN c ELSE c || '!=' || l END FROM (SELECT "+dig(f)+" AS c, "+dig(loaded)+" AS l) d)")
	}
	if len(parts) == 0 {
		return "", nil
	}
	return "SELECT jsonb_build_object(" + strings.Join(parts, ", ") + ")::text", nil
}

func (p pgExtReader) one(ctx context.Context, server, db, sql string) (string, error) {
	if p.o.extQueryOverride != nil {
		return p.o.extQueryOverride(ctx, server, db, sql)
	}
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
		Platform   *string                 `json:"platform"`
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return st, fmt.Errorf("the state of server %s is not valid: %w", server, err)
	}
	st.Reachable, st.Major, st.Available, st.Installed = true, v.Major, v.Available, v.Installed
	st.Preload = splitLibraries(v.Preload)
	st.PreloadPending = v.Pending
	if v.Platform != nil {
		st.Platform = *v.Platform
	}
	if v.Configured != nil {
		st.PreloadConfigured = splitLibraries(*v.Configured)
	}
	st.Settings, err = p.settings(ctx, server, db)
	if err != nil {
		// a server whose settings cannot be read is a server that cannot be read: nothing may be taken for "it does not run the value" (the guards of pg_cron read these)
		return extServerState{Server: server}, fmt.Errorf("the settings of server %s cannot be read: %w", server, err)
	}
	st.Digests = map[string]string{}
	if len(paths) > 0 {
		st.Digests, st.DigestsErr = p.digests(ctx, server, db, paths)
	}
	return st, nil
}

// settings reads the settings that the registry requires of an extension (the names are checked against a pattern before they are put into the query).
func (p pgExtReader) settings(ctx context.Context, server, db string) (map[string]string, error) {
	names := p.o.registry().SettingNames()
	out := map[string]string{}
	var quoted []string
	for _, n := range names {
		if settingNameRE.MatchString(n) {
			quoted = append(quoted, "'"+n+"'")
		}
	}
	if len(quoted) == 0 {
		return out, nil
	}
	raw, err := p.one(ctx, server, db, "SELECT coalesce(jsonb_object_agg(name, setting), '{}'::jsonb)::text FROM pg_catalog.pg_settings WHERE name IN ("+strings.Join(quoted, ", ")+")")
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	return out, nil
}

var settingNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]*[.][a-z][a-z0-9_]*$`)

// extDigestTTL is how long the digests of the files of a server are kept: reading and hashing the files is the costly part of every read of the catalogue, and
// the files change when a package is installed, not between two clicks of a console.
var extDigestTTL = 60 * time.Second

type digestEntry struct {
	at      time.Time
	digests map[string]string
	err     string
}

// digests reads the digests of the paths on a server, from the cache when the last read is younger than extDigestTTL (an error is not kept).
func (p pgExtReader) digests(ctx context.Context, server, db string, paths []string) (map[string]string, string) {
	key := server + "|" + strings.Join(paths, "\x00")
	if v, ok := p.o.digestCache.Load(key); ok {
		if e := v.(digestEntry); time.Since(e.at) < extDigestTTL {
			return cloneDigests(e.digests), e.err
		}
	}
	out := map[string]string{}
	q, err := digestSQL(paths)
	if err != nil {
		return out, err.Error()
	}
	raw, err := p.one(ctx, server, db, q)
	if err != nil {
		return out, "the files could not be read"
	}
	var d map[string]*string
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		return out, "the files could not be read"
	}
	for k, s := range d {
		if s != nil {
			out[k] = *s
		} else {
			out[k] = ""
		}
	}
	p.o.digestCache.Store(key, digestEntry{at: time.Now(), digests: cloneDigests(out)})
	return out, ""
}

func cloneDigests(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// featureRelation is a relation of the sharding extensions that a feature is read from, and the extension that owns it. A database is the user's: a table that
// has the name of one of these but is not a member of the extension (a user made it, in a schema of his own) is never read: the answer is then "not known".
type featureRelation struct{ name, ext string }

// featureOwner is the extension that owns a relation; the tests of the check of ownership give it another name for the extension they make.
func featureOwner(ext string) string {
	if v, ok := featureOwnerOverride[ext]; ok {
		return v
	}
	return ext
}

var featureOwnerOverride = map[string]string{}

type featureQuery struct {
	relations []featureRelation
	sql       string
}

var featureQueries = map[string]featureQuery{
	extregistry.FeatureSharding: {[]featureRelation{{"kingres.dist_table", "kingres_shard"}, {"kingres.dist_schema", "kingres_shard"}}, `SELECT jsonb_build_object('n', count(*), 'objs', coalesce((array_agg(n ORDER BY n))[1:20], '{}'::text[]))::text
  FROM (SELECT (SELECT cn.nspname || '.' || c.relname FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace cn ON cn.oid = c.relnamespace WHERE c.oid = relid) n FROM kingres.dist_table
        UNION ALL SELECT 'schema ' || nsp::text FROM kingres.dist_schema) x`},
	extregistry.FeatureMoves: {[]featureRelation{{"kingres.bucket_move", "kingres_shard"}}, `SELECT jsonb_build_object('n', count(*), 'objs', coalesce((array_agg(n ORDER BY n))[1:20], '{}'::text[]))::text
  FROM (SELECT 'colocation ' || colocation_id || ' bucket ' || bucket n FROM kingres.bucket_move) x`},
	extregistry.FeatureTimepart: {[]featureRelation{{"kingres.timepart_policy", "kingres_timepart"}}, `SELECT jsonb_build_object('n', count(*), 'objs', coalesce((array_agg(n ORDER BY n))[1:20], '{}'::text[]))::text
  FROM (SELECT schema_name || '.' || table_name n FROM kingres.timepart_policy) x`},
	extregistry.FeatureColumnar: {nil, `SELECT jsonb_build_object('n', count(*), 'objs', coalesce((array_agg(n ORDER BY n))[1:20], '{}'::text[]))::text
  FROM (SELECT cn.nspname || '.' || c.relname n FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace cn ON cn.oid = c.relnamespace JOIN pg_catalog.pg_am a ON a.oid = c.relam
        WHERE a.amname = 'kingres_columnar' AND c.relkind IN ('r', 'm', 'p')) x`},
	extregistry.FeatureLedger: {[]featureRelation{{"kingres.ledger_table", "kingres_ledger"}}, `SELECT jsonb_build_object('n', count(*), 'objs', coalesce((array_agg(n ORDER BY n))[1:20], '{}'::text[]))::text
  FROM (SELECT (SELECT cn.nspname || '.' || c.relname FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace cn ON cn.oid = c.relnamespace WHERE c.oid = relid) n FROM kingres.ledger_table) x`},
	extregistry.FeatureSketch: {nil, `SELECT jsonb_build_object('n', count(*), 'objs', coalesce(array_agg('kingres_shard.enable_sketch_pushdown = on'::text), '{}'::text[]))::text FROM pg_catalog.pg_extension
  WHERE extname = 'kingres_sketch' AND coalesce(current_setting('kingres_shard.enable_sketch_pushdown', true), 'off') = 'on'`},
	extregistry.FeaturePushdown: {nil, `SELECT jsonb_build_object('n', count(*), 'objs', coalesce(array_agg('kingres_sketch'::text), '{}'::text[]))::text FROM pg_catalog.pg_extension
  WHERE extname = 'kingres_sketch' AND coalesce(current_setting('kingres_shard.shippable_extensions', true), 'all') <> 'none'`},
}

// ownerSQL answers 'absent' (no such relation), 'ok' (it is a member of the extension, in the schema that the extension made, owned by the owner of the
// extension) or 'foreign' (a relation of that name that something else made).
func ownerSQL(rel, ext string) string {
	schema, _, _ := strings.Cut(rel, ".")
	return `SELECT CASE WHEN to_regclass('` + rel + `') IS NULL THEN 'absent' WHEN EXISTS (
  SELECT 1 FROM pg_catalog.pg_depend d
    JOIN pg_catalog.pg_extension e ON d.refclassid = 'pg_catalog.pg_extension'::regclass AND d.refobjid = e.oid
    JOIN pg_catalog.pg_class c ON d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = c.oid
    JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
   WHERE c.oid = to_regclass('` + rel + `') AND d.deptype = 'e' AND e.extname = '` + ext + `' AND n.nspname = '` + schema + `' AND n.nspowner = e.extowner
) THEN 'ok' ELSE 'foreign' END`
}

// trustSQL answers 'absent' (the extension is not installed), 'ok' (it is, and its schema is its own alone) or 'foreign' (extguard found the schema or the
// extension untrusted), for an extension of KingresDB: the same checks as extguard.Verify, as one statement that can be sent to another server. The check of the
// ownership of a relation (ownerSQL) comes after it, not instead of it.
func trustSQL(ext string) (string, error) {
	status, err := extguard.StatusSQL(ext)
	if err != nil {
		return "", err
	}
	return `SELECT coalesce((SELECT CASE WHEN s.reason = '' THEN 'ok' ELSE 'foreign' END FROM (` + status + `) AS s(extversion, reason)), 'absent')`, nil
}

func (p pgExtReader) FeatureUse(ctx context.Context, server, db string) (map[string]featureUse, error) {
	out := map[string]featureUse{}
	for _, f := range extregistry.Features {
		q := featureQueries[f]
		state := "ok"
		for _, rel := range q.relations {
			// A relation of an extension of KingresDB is read only after extguard has found the schema of the extension trusted; the tests that make the
			// relations with an extension of their own (featureOwnerOverride) have no such extension.
			raw := "ok"
			if own := featureOwner(rel.ext); extguard.IsKingres(own) {
				sql, err := trustSQL(own)
				if err != nil {
					return nil, err
				}
				if raw, err = p.one(ctx, server, db, sql); err != nil {
					return nil, fmt.Errorf("reading the use of the feature %s on server %s: %w", f, server, err)
				}
			}
			if raw == "ok" {
				var err error
				if raw, err = p.one(ctx, server, db, ownerSQL(rel.name, featureOwner(rel.ext))); err != nil {
					return nil, fmt.Errorf("reading the use of the feature %s on server %s: %w", f, server, err)
				}
			}
			switch {
			case raw == "foreign" || state == "foreign":
				state = "foreign"
			case raw == "absent":
				state = "absent"
			}
		}
		switch state {
		case "foreign":
			out[f] = featureUse{} // a relation of that name that the extension did not make: its content is not read
		case "absent":
			out[f] = featureUse{Known: true}
		default:
			raw, err := p.one(ctx, server, db, q.sql)
			if err != nil {
				return nil, fmt.Errorf("reading the use of the feature %s on server %s: %w", f, server, err)
			}
			var v struct {
				N    int      `json:"n"`
				Objs []string `json:"objs"`
			}
			if err := json.Unmarshal([]byte(raw), &v); err != nil {
				return nil, fmt.Errorf("the use of the feature %s on server %s is not valid: %w", f, server, err)
			}
			out[f] = featureUse{Known: true, Count: v.N, Objects: v.Objs}
		}
	}
	return out, nil
}

// dependentsQuery lists the objects of the database that depend on the extension: a column, index, default, view, function, trigger, constraint or type that
// uses a member of the extension (a type, an operator class, a function) and is not itself a member. The entries of the operator classes (pg_amop, pg_amproc)
// are not listed: they belong to the extension. The answer is one JSON text with the count and at most 50 names.
func dependentsQuery(ext string) (string, error) {
	lit, err := sqlx.QuoteLiteral(ext)
	if err != nil {
		return "", err
	}
	return `SELECT jsonb_build_object('n', count(*), 'objs', coalesce((array_agg(n ORDER BY n))[1:50], '{}'::text[]))::text FROM (
SELECT DISTINCT pg_catalog.pg_describe_object(d.classid, d.objid, d.objsubid) AS n
FROM pg_catalog.pg_depend d JOIN pg_catalog.pg_extension e ON e.extname = ` + lit + `
WHERE d.deptype = 'n'
  AND d.classid IN ('pg_class'::regclass, 'pg_attrdef'::regclass, 'pg_proc'::regclass, 'pg_trigger'::regclass, 'pg_type'::regclass, 'pg_constraint'::regclass, 'pg_rewrite'::regclass)
  AND EXISTS (SELECT 1 FROM pg_catalog.pg_depend m WHERE m.refclassid = 'pg_extension'::regclass AND m.refobjid = e.oid AND m.deptype = 'e'
              AND m.classid = d.refclassid AND m.objid = d.refobjid)
  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend x WHERE x.classid = d.classid AND x.objid = d.objid AND x.refclassid = 'pg_extension'::regclass
                  AND x.refobjid = e.oid AND x.deptype = 'e')
  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend x WHERE x.classid = 'pg_class'::regclass AND x.refclassid = 'pg_extension'::regclass AND x.refobjid = e.oid AND x.deptype = 'e'
                  AND x.objid = CASE d.classid
                    WHEN 'pg_rewrite'::regclass THEN (SELECT w.ev_class FROM pg_catalog.pg_rewrite w WHERE w.oid = d.objid)
                    WHEN 'pg_trigger'::regclass THEN (SELECT w.tgrelid FROM pg_catalog.pg_trigger w WHERE w.oid = d.objid)
                    WHEN 'pg_attrdef'::regclass THEN (SELECT w.adrelid FROM pg_catalog.pg_attrdef w WHERE w.oid = d.objid)
                    WHEN 'pg_constraint'::regclass THEN (SELECT w.conrelid FROM pg_catalog.pg_constraint w WHERE w.oid = d.objid) END)
  AND NOT (d.classid = 'pg_constraint'::regclass AND EXISTS (SELECT 1 FROM pg_catalog.pg_constraint c JOIN pg_catalog.pg_depend x ON x.classid = 'pg_type'::regclass AND x.objid = c.contypid
                  WHERE c.oid = d.objid AND c.contypid <> 0 AND x.refclassid = 'pg_extension'::regclass AND x.refobjid = e.oid AND x.deptype = 'e'))) y`, nil
}

func (p pgExtReader) Dependents(ctx context.Context, server, db, ext string) (int, []api.ExtensionDependent, error) {
	q, err := dependentsQuery(ext)
	if err != nil {
		return 0, nil, err
	}
	raw, err := p.one(ctx, server, db, q)
	if err != nil {
		return 0, nil, err
	}
	var v struct {
		N    int      `json:"n"`
		Objs []string `json:"objs"`
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return 0, nil, fmt.Errorf("the dependents of %s on server %s are not valid: %w", ext, server, err)
	}
	var out []api.ExtensionDependent
	for _, s := range v.Objs {
		out = append(out, api.ExtensionDependent{Kind: dependentKind(s), Name: s})
	}
	return v.N, out, nil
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

// platform is the platform whose digests of the registry apply to the server: the one its installation says, the default one when it says none.
func (s extServerState) platform() string {
	if s.Platform == "" {
		return extregistry.DefaultPlatform
	}
	return s.Platform
}
