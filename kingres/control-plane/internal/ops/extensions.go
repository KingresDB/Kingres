// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The analytics extensions (phase 12): kingres_sketch (approximate aggregates, needs no preload), kingres_columnar (the columnar table access method,
// its library must be preloaded because it registers a WAL resource manager) and kingres_timepart (time partitioning, PL/pgSQL, needs no preload).
const (
	ExtSketch   = "kingres_sketch"
	ExtColumnar = "kingres_columnar"
	ExtTimepart = "kingres_timepart"
	// ExtStatStatements is pg_stat_statements of PostgreSQL (contrib): its library is preloaded by every instance (instance.PreloadLibraries), and every database
	// that kingresd makes carries the extension.
	ExtStatStatements = "pg_stat_statements"
)

// analyticsExtensions is the closed set of extensions the operations of this file install and check on other servers.
var analyticsExtensions = map[string]bool{ExtSketch: true, ExtColumnar: true, ExtTimepart: true, ExtStatStatements: true}

// Kinds of ApplyLocal of the extensions: each acts on one database of the server that receives it, with parameters that are structured values.
const (
	// ApplyExtensionCheck: the extension is available in the package of the server (and, with Version, at that default version); with Preload
	// the library is also loaded.
	ApplyExtensionCheck = "extension.check"
	// ApplyExtensionInstall: CREATE EXTENSION IF NOT EXISTS, or ALTER EXTENSION UPDATE when it is installed at another version.
	ApplyExtensionInstall = "extension.install"
	// ApplyExtensionUpgrade: the update of an extension of the project that is installed in the database, for the run of the upgrade (phase 19): the five extensions
	// of KingresDB, each through its own path (the ledger through the operation of the ledger client, the others through the update path of the extension steps); a database that
	// does not have the extension is left alone.
	ApplyExtensionUpgrade = "extension.upgrade"
	// ApplyExtensionVerify: the installed version equals Version and, for kingres_sketch, self_test() equals Hash.
	ApplyExtensionVerify = "extension.verify"
	// ApplySystemExtensions: the update of the extensions of KingresDB in the system database, on every primary that the called server runs (a server whose system
	// database is a standby does nothing). The manager leader asks the other servers for it when its own system database is a standby.
	ApplySystemExtensions = "extension.system"
	// ApplyDatabaseSettings: ALTER DATABASE ... SET (or RESET, for an empty value) of the settings of the closed list.
	ApplyDatabaseSettings = "database.settings"
)

// extensionOp is the parameter of the extension kinds.
type extensionOp struct {
	Database  string `json:"database"`
	Extension string `json:"extension"`
	Version   string `json:"version,omitempty"`
	Hash      string `json:"hash,omitempty"`
	Preload   bool   `json:"preload,omitempty"`
}

// settingsOp is the parameter of ApplyDatabaseSettings.
type settingsOp struct {
	Database string            `json:"database"`
	Settings map[string]string `json:"settings"`
}

// databaseSettingNames is the closed list of the settings ApplyDatabaseSettings sets, with the check of each value.
var databaseSettingNames = map[string]func(string) bool{
	"kingres_shard.count_distinct_mode":       func(v string) bool { return v == "exact" || v == "approximate" },
	"kingres_shard.count_distinct_error_rate": func(v string) bool { return rateRE.MatchString(v) },
	"kingres_shard.enable_sketch_pushdown":    func(v string) bool { return v == "on" || v == "off" },
}

// extError is an error of an extension step: its code is a problem code that the task records as its own.
type extError struct {
	code problem.Code
	// msg is the sentence for people without the state (text() adds it). state is the five-character state of the failure (a KE code of the extension steps, or the SQLSTATE
	// of PostgreSQL), carried between servers in the field SQLState of the answer.
	msg   string
	state string
	// retry says that the same request may succeed later (a lock that is held).
	retry bool
}

func (e *extError) Error() string { return e.text() }

// text is the sentence with the state at its end as "(SQLSTATE xxxxx)": clients of the API match KE001 ... KE008 in the detail of a refusal and in the message of a task, so
// what a person reads keeps it, while servers read the field state and not the text.
func (e *extError) text() string {
	if e.state == "" {
		return e.msg
	}
	return e.msg + " (SQLSTATE " + e.state + ")"
}
func (e *extError) TaskCode() string    { return string(e.code) }
func (e *extError) TaskRetryable() bool { return e.retry }

// extErr makes the error of an extension step. A state written at the end of the text as "(SQLSTATE xxxxx)" is taken out of the sentence and kept in the field state, so
// that a user reads the sentence and a server reads the state.
func extErr(code problem.Code, format string, a ...any) *extError {
	msg, state := SplitSQLState(fmt.Sprintf(format, a...))
	return &extError{code: code, msg: msg, state: state}
}

// callError makes the error travel over the internal API with its code.
func (e *extError) callError() *internalapi.CallError {
	status := http.StatusConflict
	if e.code == problem.ExtensionUnavailable || e.code == problem.ExtensionNotListed || e.code == problem.ExtensionRefused {
		status = http.StatusUnprocessableEntity
	} else if e.code == problem.Forbidden {
		status = http.StatusForbidden
	}
	return &internalapi.CallError{Status: status, Code: string(e.code), Message: e.msg, SQLState: e.state}
}

// extensionCodes are the codes that cross the internal API.
var extensionCodes = map[string]bool{
	string(problem.ExtensionUnavailable): true, string(problem.ExtensionVersionMismatch): true,
	string(problem.SketchHashMismatch): true, string(problem.ExtensionMissing): true,
	string(problem.ExtensionNotListed): true, string(problem.ExtensionRefused): true, string(problem.ServerRequirementMissing): true,
	string(problem.ExtensionHasDependents): true, string(problem.FeatureLocked): true, string(problem.PreloadRolledBack): true, string(serviceStoppingCode): true,
}

// asExtError turns the answer of another server (or of this one) into an extError when it carries one of the codes, and returns any other error as it is.
func asExtError(server string, err error) error {
	var ee *extError
	if errors.As(err, &ee) {
		return &extError{code: ee.code, msg: fmt.Sprintf("server %s: %s", server, ee.msg), state: ee.state, retry: ee.retry}
	}
	var ae *peerclient.APIError
	if errors.As(err, &ae) && extensionCodes[ae.Code] {
		// the state is read from its field first; a server of 0.5.0 wrote it at the end of the text
		msg, state := SplitSQLState(ae.Message)
		if validSQLState(ae.SQLState) {
			state = ae.SQLState
		}
		return &extError{code: problem.Code(ae.Code), msg: fmt.Sprintf("server %s: %s", server, msg), state: state}
	}
	return err
}

// extBackend is what the extension steps need of the local server's PostgreSQL; the production one runs on a service connection, a test supplies its own.
type extBackend interface {
	// Available returns the default version of the extension in the package of this server, "" when the package lacks it. It fails when the database
	// cannot be opened.
	Available(ctx context.Context, db, ext string) (string, error)
	// Installed returns the version of the extension installed in the database, "" when it is not.
	Installed(ctx context.Context, db, ext string) (string, error)
	// Install creates the extension, or updates it to the default version.
	Install(ctx context.Context, db, ext string) error
	// SelfTest returns kingres_sketch.self_test().
	SelfTest(ctx context.Context, db string) (string, error)
	// Preloaded says whether the library is in shared_preload_libraries of the instance of this server.
	Preloaded(ctx context.Context, lib string) (bool, error)
	// PreloadedOnAll returns the instances of this server, standbys included, that are running and have not loaded the library, as text that names them. An instance that is
	// not running loads it when it starts.
	PreloadedOnAll(ctx context.Context, lib string) ([]string, error)
	// SetDatabaseSettings sets the settings that the server knows (an empty value resets one) and returns the names it did not know.
	SetDatabaseSettings(ctx context.Context, db string, settings map[string]string) (unknown []string, err error)
	// GrantSketchUsage gives PUBLIC USAGE on the schema kingres_sketch of the database, when the schema exists. Without it a role that is not the
	// owner of the schema (no role that people sign in with is) never gets the rewrite of count(DISTINCT x) of kingres_shard, and cannot be
	// given the privilege: only the owner of the schema may grant it.
	GrantSketchUsage(ctx context.Context, db string) error
}

func (o *Ops) ext() extBackend {
	if o.extBackendOverride != nil {
		return o.extBackendOverride
	}
	return pgExt{o: o}
}

type pgExt struct{ o *Ops }

// extConnKey carries the connection of one instance that an extension install runs on (see onPrimaryInstances).
type extConnKey struct{}

type extConnVal struct {
	db string
	c  *pgx.Conn
}

// conn opens a service connection to database db on the home instance, or returns the connection that onPrimaryInstances put in ctx for this database (that
// one is closed by its owner: the release function does nothing).
func (p pgExt) conn(ctx context.Context, db string) (*pgx.Conn, func(), error) {
	if v, ok := ctx.Value(extConnKey{}).(extConnVal); ok && v.db == db {
		return v.c, func() {}, nil
	}
	if p.o.Service == nil {
		return nil, nil, problem.New(problem.UnsupportedOp, "This server has no managed instance.")
	}
	c, err := p.o.Service.ServiceConn(ctx, db)
	if err != nil {
		return nil, nil, err
	}
	return c, func() { _ = c.Close(context.WithoutCancel(ctx)) }, nil
}

// onPrimaryInstances calls f for database db once per primary this server runs; every extension step that f calls through the extension backend
// (pgExt) uses the connection of that primary and not the home instance, which can be a standby (25006 on CREATE EXTENSION). A server that runs no primary has
// the extensions by replication: f is not called. A connector that does not know the instances (a test double, a server without instance
// management) gets one call on the connection that ServiceConn opens, as before 0.5.1.
func (o *Ops) onPrimaryInstances(ctx context.Context, db string, f func(ctx context.Context) error) error {
	return o.onPrimaryInstancesSkipping(ctx, db, false, f)
}

// skippingConnector is what cluster.Service adds for a step that acts only where something exists (see onPrimaryInstancesSkipping).
type skippingConnector interface {
	EachWritableSkippingMissing(ctx context.Context, db string, f func(c *pgx.Conn) error) ([]int, error)
}

// onPrimaryInstancesSkipping is onPrimaryInstances; with skipMissing a primary that does not have the database is skipped (and logged) and the walk goes on to the other
// primaries, for the update of an extension that is installed only where it is (an install keeps failing on a missing database: a database exists on every primary).
func (o *Ops) onPrimaryInstancesSkipping(ctx context.Context, db string, skipMissing bool, f func(ctx context.Context) error) error {
	w, ok := o.Service.(writableConnector)
	if e, has := o.Service.(interface{ Enabled() bool }); ok && has && !e.Enabled() {
		ok = false
	}
	if !ok {
		return f(ctx)
	}
	if db == sysdb.Database {
		// The system database lives on the map group's primary and, on a server that runs none, in the home instance; the other primaries of the server (groups 1..N)
		// may have no kingres_system, so EachWritable would fail there with 3D000 (review of 0.5.1). It goes where MigrateSystem goes; a standby has it by replication.
		if sc, has := o.Service.(systemConnector); has {
			return onSystemDatabase(ctx, db, sc.SystemConn, f)
		}
	}
	if !w.HasWritable() {
		return nil
	}
	each := func(c *pgx.Conn) error {
		return f(context.WithValue(ctx, extConnKey{}, extConnVal{db: db, c: c}))
	}
	if sk, has := o.Service.(skippingConnector); has && skipMissing {
		skipped, err := sk.EachWritableSkippingMissing(ctx, db, each)
		if len(skipped) > 0 {
			o.Log.Warn("a primary of this server does not have the database, so its extension was not updated", "database", db, "instances", skipped)
		}
		return err
	}
	return w.EachWritable(ctx, db, each)
}

// systemConnector opens the connection to this server's own system database (cluster.Service.SystemConn).
type systemConnector interface {
	SystemConn(ctx context.Context) (*pgx.Conn, error)
}

// onSystemDatabase calls f once on the connection of the system database of this server; nothing when that database is a standby (it has the change by replication).
func onSystemDatabase(ctx context.Context, db string, open func(context.Context) (*pgx.Conn, error), f func(ctx context.Context) error) error {
	c, err := open(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var recovery bool
	if err := c.QueryRow(ctx, `SELECT pg_is_in_recovery()`).Scan(&recovery); err != nil {
		return err
	}
	if recovery {
		return nil
	}
	return f(context.WithValue(ctx, extConnKey{}, extConnVal{db: db, c: c}))
}

// extLockSQL serializes the creation of one extension in one database: two runs of the same step (a retry of the leader's call while the first still runs)
// would both see it absent and the second CREATE EXTENSION would fail on pg_namespace_nspname_index or pg_extension_name_index.
const extLockSQL = "SELECT pg_advisory_xact_lock(hashtext('kingres-ext:' || $1::text))"

// isDuplicateKey is true for SQLSTATE 23505, which a concurrent CREATE EXTENSION of the same extension ends with.
func isDuplicateKey(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505"
}

// inExtTx runs f in a transaction that holds the advisory lock of extension ext (released at the end). A duplicate key (a run that was not serialized: another
// process, an older control plane) is "already installed" when the extension is there after all; the check is made outside the failed transaction.
func inExtTx(ctx context.Context, c *pgx.Conn, ext string, f func(tx pgx.Tx) error) error {
	return inExtTxBounded(ctx, c, ext, false, f)
}

// inExtTxBounded is inExtTx; with bounded the transaction first sets lock_timeout and statement_timeout (SET LOCAL), so that neither the advisory lock nor a lock that a script of
// the extension needs on a table can be waited for longer than a short time (the update before kingres.promote_node of a failover).
func inExtTxBounded(ctx context.Context, c *pgx.Conn, ext string, bounded bool, f func(tx pgx.Tx) error) error {
	tx, err := c.Begin(ctx)
	if err != nil {
		return connectProblem(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	err = func() error {
		if bounded {
			if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '10s'; SET LOCAL statement_timeout = '60s'"); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, extLockSQL, ext); err != nil {
			return err
		}
		if err := f(tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}()
	if err != nil && isDuplicateKey(err) {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		var n int
		if qe := c.QueryRow(ctx, "SELECT count(*) FROM pg_catalog.pg_extension WHERE extname = $1", ext).Scan(&n); qe == nil && n > 0 {
			return nil
		}
	}
	return err
}

// createExtensionLocked is CREATE EXTENSION IF NOT EXISTS ext under the lock of the extension (kingres_shard and kingres_ledger of installExtensions).
func createExtensionLocked(ctx context.Context, c *pgx.Conn, ext string) error {
	return inExtTx(ctx, c, ext, func(tx pgx.Tx) error {
		return run(ctx, tx, stmt().Text("CREATE EXTENSION IF NOT EXISTS").ID(sqlx.MustIdent(ext)))
	})
}

func (p pgExt) Available(ctx context.Context, db, ext string) (string, error) {
	c, release, err := p.conn(ctx, db)
	if err != nil {
		return "", err
	}
	defer release()
	var v string
	err = c.QueryRow(ctx, "SELECT default_version FROM pg_catalog.pg_available_extensions WHERE name = $1", ext).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (p pgExt) Installed(ctx context.Context, db, ext string) (string, error) {
	c, release, err := p.conn(ctx, db)
	if err != nil {
		return "", err
	}
	defer release()
	if !extguard.IsKingres(ext) { // pg_stat_statements of PostgreSQL: it lives in the schema public, which the control plane never reads (see Install)
		var v string
		err = c.QueryRow(ctx, "SELECT extversion FROM pg_catalog.pg_extension WHERE extname = $1", ext).Scan(&v)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return v, err
	}
	// Found by extguard, not by name alone: an extension whose schema cannot be trusted is refused, never reported as installed or absent.
	info, err := extguard.Verify(ctx, c, ext)
	if err != nil {
		return "", extUntrusted(err)
	}
	return info.Version, nil
}

// extUntrusted turns the refusal of extguard into the error of the extension operations (the text crosses servers); another error is returned as it is.
func extUntrusted(err error) error {
	if u, ok := extguard.IsUntrusted(err); ok {
		return extErr(problem.ExtensionUnavailable, "the schema %s of %s in this database cannot be trusted (%s): it is not owned by a superuser, a role that is not a superuser can create objects in it, or it holds an object that is not a member of an extension; an operator must restore it", u.Schema, u.Extension, u.Reason)
	}
	return err
}

func (p pgExt) Install(ctx context.Context, db, ext string) error {
	c, release, err := p.conn(ctx, db)
	if err != nil {
		return err
	}
	defer release()
	// The check and the create are one transaction under the advisory lock of the extension: a second run waits and then finds it installed.
	bounded, _ := ctx.Value(extBoundedKey{}).(bool)
	return inExtTxBounded(ctx, c, ext, bounded, func(tx pgx.Tx) error { return p.installIn(ctx, tx, ext) })
}

// extBoundedKey marks a context whose extension steps wait at most as long as inExtTxBounded allows: the job that updates the system databases, which must not wait
// for a session that holds a lock, nor keep every other session waiting behind its own request for one.
type extBoundedKey struct{}

func (p pgExt) installIn(ctx context.Context, c pgx.Tx, ext string) error {
	var err error
	var def string
	var info extguard.Info
	if extguard.IsKingres(ext) {
		// An extension of KingresDB that is there must be trusted before it is updated; one that is not there is created only when the schema it goes into is not
		// one that a tenant made (extguard.PreInstall): the control file of an extension with "schema = ..." would use it, and the tenant would own what the service
		// role runs.
		info, err = extguard.Verify(ctx, c, ext)
	} else {
		// pg_stat_statements of PostgreSQL (contrib): its schema is public, which a tenant owns, and the control plane never reads anything in it, so extguard
		// (about the schema of the KingresDB extensions) does not apply.
		info.Name = ext
		err = c.QueryRow(ctx, "SELECT extversion FROM pg_catalog.pg_extension WHERE extname = $1", ext).Scan(&info.Version)
		if errors.Is(err, pgx.ErrNoRows) {
			err = nil
		} else if err == nil {
			info.Present = true
		}
	}
	if err != nil {
		return extUntrusted(err)
	}
	cur := info.Version
	if !info.Present {
		if err := extguard.PreInstallExtension(ctx, c, ext); err != nil {
			return extUntrusted(err)
		}
		b := stmt().Text("CREATE EXTENSION IF NOT EXISTS").ID(sqlx.MustIdent(ext))
		if ext == ExtStatStatements {
			b.Text("SCHEMA public") // the service session runs with search_path = pg_catalog: without a schema of its own the extension would be made there, and refused
		}
		return run(ctx, c, b)
	}
	if err := c.QueryRow(ctx, "SELECT default_version FROM pg_catalog.pg_available_extensions WHERE name = $1", ext).Scan(&def); err != nil {
		return err
	}
	if cur == def {
		return nil
	}
	return run(ctx, c, stmt().Text("ALTER EXTENSION").ID(sqlx.MustIdent(ext)).Text("UPDATE"))
}

func (p pgExt) SelfTest(ctx context.Context, db string) (string, error) {
	c, release, err := p.conn(ctx, db)
	if err != nil {
		return "", err
	}
	defer release()
	// self_test runs as the service role: the extension and its schema are checked first (extguard), so the function is the extension's own.
	info, err := extguard.Verify(ctx, c, ExtSketch)
	if err != nil {
		return "", extUntrusted(err)
	}
	if !info.Present {
		return "", extErr(problem.ExtensionUnavailable, "%s is not installed in the database", ExtSketch)
	}
	var s string
	err = c.QueryRow(ctx, "SELECT kingres_sketch.self_test()").Scan(&s)
	return s, err
}

func (p pgExt) Preloaded(ctx context.Context, lib string) (bool, error) {
	c, release, err := p.conn(ctx, "postgres")
	if err != nil {
		return false, err
	}
	defer release()
	var s string
	if err := c.QueryRow(ctx, "SELECT current_setting('shared_preload_libraries')").Scan(&s); err != nil {
		return false, err
	}
	return libraryListed(s, lib), nil
}

func (p pgExt) PreloadedOnAll(ctx context.Context, lib string) ([]string, error) {
	if p.o.Local == nil {
		ok, err := p.Preloaded(ctx, lib)
		if err != nil || ok {
			return nil, err
		}
		return []string{"the instance of this server"}, nil
	}
	var missing []string
	for _, li := range p.o.Local.LocalInstances() {
		c, err := p.o.Local.InstanceConn(ctx, li.ID, "postgres")
		if err != nil {
			continue // not running (or not reachable now): it loads the list when it starts
		}
		var s string
		err = c.QueryRow(ctx, "SELECT current_setting('shared_preload_libraries')").Scan(&s)
		_ = c.Close(context.WithoutCancel(ctx))
		if err != nil {
			continue
		}
		if !libraryListed(s, lib) {
			missing = append(missing, fmt.Sprintf("instance %d (%s)", li.ID, li.Role.Role))
		}
	}
	return missing, nil
}

// libraryListed reads a shared_preload_libraries value: names separated by commas, with optional blanks and double quotes.
func libraryListed(list, lib string) bool {
	for _, n := range strings.Split(list, ",") {
		n = strings.Trim(strings.TrimSpace(n), `"`)
		n = strings.TrimSuffix(n, ".so")
		if n == lib {
			return true
		}
	}
	return false
}

func (p pgExt) SetDatabaseSettings(ctx context.Context, db string, settings map[string]string) ([]string, error) {
	c, release, err := p.conn(ctx, db)
	if err != nil {
		return nil, err
	}
	defer release()
	names := make([]string, 0, len(settings))
	for n := range settings {
		names = append(names, n)
	}
	sort.Strings(names)
	var unknown []string
	for _, n := range names {
		var have bool
		if err := c.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_settings WHERE name = $1)", n).Scan(&have); err != nil {
			return unknown, err
		}
		if !have {
			unknown = append(unknown, n)
			continue
		}
		b := stmt().Text("ALTER DATABASE").ID(sqlx.MustIdent(db))
		if v := settings[n]; v == "" {
			b.Text(sqlx.Fixed("RESET " + n))
		} else {
			b.Text(sqlx.Fixed("SET " + n + " =")).Lit(v)
		}
		if err := run(ctx, c, b); err != nil {
			return unknown, err
		}
	}
	return unknown, nil
}

func (p pgExt) GrantSketchUsage(ctx context.Context, db string) error {
	c, release, err := p.conn(ctx, db)
	if err != nil {
		return err
	}
	defer release()
	var have bool
	if err := c.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_namespace WHERE nspname = 'kingres_sketch')").Scan(&have); err != nil || !have {
		return err
	}
	return run(ctx, c, stmt().Text(sqlx.Fixed("GRANT USAGE ON SCHEMA kingres_sketch TO PUBLIC")))
}

// ---------------------------------------------------------------- the local side of the kinds

// extCheckLocal is ApplyExtensionCheck on this server.
func (o *Ops) extCheckLocal(ctx context.Context, p extensionOp) error {
	if !analyticsExtensions[p.Extension] {
		return errors.New("this extension cannot be handled")
	}
	b := o.ext()
	v, err := b.Available(ctx, p.Database, p.Extension)
	if err != nil {
		return extErr(problem.ExtensionUnavailable, "the database %q cannot be opened: %v", p.Database, problemText(err))
	}
	if v == "" {
		return extErr(problem.ExtensionUnavailable, "the package of this server does not contain %s", p.Extension)
	}
	if p.Version != "" && v != p.Version {
		return extErr(problem.ExtensionVersionMismatch, "this server has %s %s, the others have %s", p.Extension, v, p.Version)
	}
	if p.Preload {
		missing, err := b.PreloadedOnAll(ctx, p.Extension)
		if err != nil {
			return err
		}
		if len(missing) > 0 {
			return extErr(problem.ExtensionMissing, "the library %s is not loaded by %s of this server: it was started before the library was added to shared_preload_libraries, so restart it (standbys first)", p.Extension, strings.Join(missing, ", "))
		}
	}
	return nil
}

// extInstallLocal is ApplyExtensionInstall on this server.
func (o *Ops) extInstallLocal(ctx context.Context, p extensionOp) error {
	if !analyticsExtensions[p.Extension] {
		return errors.New("this extension cannot be handled")
	}
	// on every primary this server runs (the home instance can be a standby, which refuses with 25006, and the primary of another group has its own copy of the
	// database); a server without a primary has the change by replication
	return o.onPrimaryInstances(ctx, p.Database, func(ctx context.Context) error {
		return o.ext().Install(ctx, p.Database, p.Extension)
	})
}

// extVerifyLocal is ApplyExtensionVerify on this server.
func (o *Ops) extVerifyLocal(ctx context.Context, p extensionOp) error {
	if !analyticsExtensions[p.Extension] {
		return errors.New("this extension cannot be handled")
	}
	b := o.ext()
	v, err := b.Installed(ctx, p.Database, p.Extension)
	if err != nil {
		return err
	}
	if v == "" {
		return extErr(problem.ExtensionUnavailable, "%s is not installed in the database", p.Extension)
	}
	if v != p.Version {
		return extErr(problem.ExtensionVersionMismatch, "this server runs %s %s, expected %s", p.Extension, v, p.Version)
	}
	if p.Extension == ExtSketch && p.Hash != "" {
		h, err := b.SelfTest(ctx, p.Database)
		if err != nil {
			return err
		}
		if h != p.Hash {
			return extErr(problem.SketchHashMismatch, "the known-answer values of %s hash differently on this server", p.Extension)
		}
	}
	return nil
}

// settingsLocal is ApplyDatabaseSettings on this server; it returns the names that this server does not know.
func (o *Ops) settingsLocal(ctx context.Context, p settingsOp) ([]string, error) {
	if !dbNameRE.MatchString(p.Database) || protectedDB[p.Database] {
		return nil, errors.New("this database cannot be changed")
	}
	for n, v := range p.Settings {
		ok, known := databaseSettingNames[n]
		if !known || (v != "" && !ok(v)) {
			return nil, errors.New("the setting is not valid")
		}
	}
	unknown, err := o.ext().SetDatabaseSettings(ctx, p.Database, p.Settings)
	if err != nil {
		return unknown, err
	}
	if p.Settings["kingres_shard.count_distinct_mode"] == "approximate" {
		// The schema of kingres_sketch is owned by the service role and has no privilege for anyone else; the rewrite of count(DISTINCT x) stays
		// off for a role without USAGE on it (kingres_shard warns once per session). The functions themselves are executable by PUBLIC already.
		if err := o.ext().GrantSketchUsage(ctx, p.Database); err != nil {
			return unknown, err
		}
	}
	return unknown, nil
}

// applyExtensionKind runs the kinds of this file for ApplyLocal; it reports whether the kind was one of them.
func (o *Ops) applyExtensionKind(ctx context.Context, kind string, raw []byte) (bool, error) {
	if ok, err := o.applyPreloadKind(ctx, kind, raw); ok {
		return true, err
	}
	if ok, err := o.applyExtTaskKind(ctx, kind, raw); ok {
		return true, err
	}
	switch kind {
	case ApplyExtensionUpgrade:
		var p extensionOp
		if err := strictJSON(raw, &p); err != nil {
			return true, err
		}
		if !dbNameRE.MatchString(p.Database) || protectedDB[p.Database] && p.Database != "postgres" {
			return true, errors.New("this database cannot be changed")
		}
		err := o.extUpgradeLocal(ctx, p)
		var ee *extError
		if errors.As(err, &ee) {
			return true, ee.callError()
		}
		return true, err
	case ApplyExtensionCheck, ApplyExtensionInstall, ApplyExtensionVerify:
		var p extensionOp
		if err := strictJSON(raw, &p); err != nil {
			return true, err
		}
		if !dbNameRE.MatchString(p.Database) || protectedDB[p.Database] && p.Database != "postgres" {
			return true, errors.New("this database cannot be changed")
		}
		var err error
		switch kind {
		case ApplyExtensionCheck:
			err = o.extCheckLocal(ctx, p)
		case ApplyExtensionInstall:
			err = o.extInstallLocal(ctx, p)
		default:
			err = o.extVerifyLocal(ctx, p)
		}
		var ee *extError
		if errors.As(err, &ee) {
			return true, ee.callError()
		}
		return true, err
	case ApplySystemExtensions:
		var p systemExtOp
		if err := strictJSON(raw, &p); err != nil {
			return true, err
		}
		res, err := o.updateSystemExtensionsLocal(ctx, p.Versions, "")
		if len(res.Updated) > 0 {
			o.Log.Info("the extensions of the system database are at the version of the package", "updated", res.Updated)
		}
		if len(res.Waiting) > 0 {
			o.Log.Info("the extensions of the system database wait until every server has the same package", "waiting", res.Waiting)
		}
		return true, err
	case ApplyDatabaseSettings:
		var p settingsOp
		if err := strictJSON(raw, &p); err != nil {
			return true, err
		}
		_, err := o.settingsLocal(ctx, p)
		return true, err
	}
	return false, nil
}

// problemText is the text of an error without driver internals, for a message that goes to the administrator.
func problemText(err error) string {
	var p *problem.Problem
	if errors.As(err, &p) {
		return p.Detail
	}
	return "it cannot be reached"
}

// onEveryServer runs f on this server and on every other server of the list, waiting for a server that cannot be reached; the other servers are
// reached with Fanout.Apply, this one directly. It stops at the first error.
func (o *Ops) onEveryServer(ctx context.Context, env *task.Env, servers []string, doing string, local func() error, remote func(server string) error) error {
	for _, s := range servers {
		if s == o.ServerHost {
			if err := local(); err != nil {
				return asExtError(s, err)
			}
			continue
		}
		if o.Fanout == nil {
			// A member of a larger cluster that was started without "internal-listen": it cannot reach another server.
			return errNoInternalAPI(s)
		}
		err := o.onServer(ctx, env, s, doing, func() error { return remote(s) })
		if err != nil {
			return asExtError(s, err)
		}
	}
	return nil
}

// errNoInternalAPI is the answer of a step that must run on another server when this server runs without the internal API.
func errNoInternalAPI(server string) *extError {
	return extErr(problem.ServerRequirementMissing, "this server runs without the internal API (the setting internal-listen), so it cannot reach server %s: set internal-listen on every server of the cluster and restart them", server)
}
