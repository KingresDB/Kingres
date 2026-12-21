// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcruntime"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// Task kinds of this package.
const (
	KindInstanceRestart = "instance.restart"
	KindDatabaseCreate  = "database.create"
	KindDatabaseDrop    = "database.drop"
	KindTableDistribute = "table.distribute"
	KindLedgerVerify    = "ledger.verify"
	KindNetworkApply    = "networkAccess.apply"
)

var (
	dbNameRE    = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
	localeRE    = regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,64}$`)
	protectedDB = map[string]bool{"postgres": true, "template0": true, "template1": true, sysdb.Database: true}
)

// durabilityGUC maps the contract's durability levels to synchronous_commit.
var durabilityGUC = map[string]string{"async": "local", "sync": "on", "syncApply": "remote_apply"}

type createParams struct {
	Name            string `json:"name"`
	Owner           string `json:"owner"`
	Encoding        string `json:"encoding"`
	LcCollate       string `json:"lcCollate,omitempty"`
	LcCtype         string `json:"lcCtype,omitempty"`
	ConnectionLimit int    `json:"connectionLimit"`
	// Servers are the other servers of the cluster when the task was made; the
	// task has one step for each of them.
	Servers        []string `json:"servers,omitempty"`
	Sharding       bool     `json:"sharding"`
	BucketCount    int      `json:"bucketCount"`
	ShardingMode   string   `json:"shardingMode,omitempty"`
	DistributeNew  bool     `json:"distributeNewSchemas,omitempty"`
	Durability     string   `json:"durability"`
	LedgerMode     string   `json:"ledgerMode"`
	DigestInterval int      `json:"digestIntervalSeconds"`
	CreatedBy      string   `json:"createdBy"`
}

// Definitions returns the task definitions of this package; the engine that
// runs them is built by the caller (cluster wiring).
func (o *Ops) Definitions() []task.Definition {
	defs := append(append(o.baseDefinitions(), o.tableDefinitions()...), o.schemaDefinitions()...)
	defs = append(append(append(defs, o.extDefinitions()...), o.preloadDefinitions()...), append(o.warmInstallDefinitions(), append(o.warmRunDefinitions(), append(o.memoryApplyDefinitions(), o.walMoveDefinitions()...)...)...)...)
	defs = append(defs, o.secretDefinitions()...)
	defs = append(defs, livetransfer.Definitions(o.LiveDriver, o.LiveRecover)...)
	defs = append(defs, cdcruntime.Definitions(o.CdcDriver)...)
	defs = append(defs, o.credDefinitions()...)
	return append(defs, o.upgradeDefinitions()...)
}

// upgradeDefinitions registers the kinds of phase 19 (the package run, the image run and the fetch). A build without a backend registers them with the one that answers that it is not built (clusterupgrade.Unavailable).
func (o *Ops) upgradeDefinitions() []task.Definition {
	var c clusterupgrade.Cluster = clusterupgrade.Unavailable{}
	if o.UpgradeCluster != nil {
		c = o.UpgradeCluster
	}
	var f clusterupgrade.Fetcher = clusterupgrade.Unavailable{}
	if o.UpgradeFetch != nil {
		f = o.UpgradeFetch
	}
	return []task.Definition{clusterupgrade.Definition(clusterupgrade.Deps{Cluster: c}), clusterupgrade.DefinitionImage(clusterupgrade.Deps{Cluster: c}), clusterupgrade.FetchDefinition(f)}
}

func (o *Ops) baseDefinitions() []task.Definition {
	return []task.Definition{
		o.replicateDefinition(),
		o.ledgerUpgradeDefinition(),
		o.ledgerBundleDefinition(),
		o.ledgerEpochDefinition(),
		o.approxDefinition(),
		o.storageDefinition(),
		o.maintainDefinition(),
		o.exportDefinition(),
		o.dbExportDefinition(),
		o.archiveValidateDefinition(),
		o.importDefinition(),
		o.dbImportDefinition(),
		o.adoptDefinition(),
		o.reopenDefinition(),
		o.cloneDefinition(),
		o.snapshotCreateDefinition(),
		o.snapshotDeleteDefinition(),
		o.snapshotRevertDefinition(),
		o.tableSnapshotCreateDefinition(),
		o.tableSnapshotDeleteDefinition(),
		o.tableSnapshotRevertDefinition(),
		{Kind: KindDatabaseCreate, Dynamic: func(in json.RawMessage) ([]task.Step, error) {
			p, err := rawInput[createParams](in)
			if err != nil {
				return nil, err
			}
			steps := []task.Step{
				{Name: "Create the database", Run: o.stepCreateDB},
				{Name: "Install the extensions", Run: o.stepInstallExtensions},
			}
			// One step for each other server: the database is created there, and a
			// sharded database registers the server as a node.
			steps = append(steps, o.perServer(p.Servers, "Create the database on server %s", o.stepCreateOn)...)
			return append(steps, task.Step{Name: "Record the settings", Run: o.stepRecordSettings}), nil
		},
			// A cancel ends a step that waits for a server (Step.Interruptible of perServer), so that a server that refuses cannot hold the task and the lock of the
			// operation for ever. The guard allows it at any point: what was done stays, and the cancel message says what is left. Every step is idempotent (the database
			// is made where it is missing, a node is registered once), but a canceled task is not resumed: the database is dropped and made again.
			Cancellable: func(task.Task) bool { return true },
			CancelNote:  "The database may exist on some servers, with its extensions and nodes, without its settings. Drop the database and create it again."},
		{Kind: KindDatabaseDrop, Dynamic: func(in json.RawMessage) ([]task.Step, error) {
			p, err := rawInput[dropParams](in)
			if err != nil {
				return nil, err
			}
			// The publication of the ledger ends first: the final round needs the database, and the chain-retired events are what tells an
			// auditor that the chains ended by an act of the control plane and were not rolled back.
			steps := []task.Step{{Name: stepLedgerRetireName, Run: o.stepLedgerRetire}}
			steps = append(steps, o.perServer(p.Servers, "Drop the database on server %s", o.stepDropOn)...)
			return o.withDropDatabase(append(steps,
				task.Step{Name: "Drop the database", Irreversible: true, Run: o.stepDropDB},
				task.Step{Name: "Remove the settings", Run: o.stepDropSettings}), p.Name), nil
		},
			// A cancel is let in only until the publication of the ledger has ended: after that the chain-retired events are out, and a database that is left
			// alive with retired chains would show an auditor a chain that ended while the database goes on. From then on the drop rolls forward only.
			Cancellable: dropCancellable,
			CancelNote:  "The database is dropped on some servers only; drop it again to finish."},
		{Kind: KindLedgerVerify, Steps: []task.Step{
			{Name: "Verify the ledger", Run: o.stepVerifyLedger},
		}},
		{Kind: KindNetworkApply, Dynamic: func(in json.RawMessage) ([]task.Step, error) {
			p, err := rawInput[networkParams](in)
			if err != nil {
				return nil, err
			}
			steps := []task.Step{
				{Name: "Store the rules", Run: o.stepStoreRules},
				{Name: "Write pg_hba.conf and reload", Run: o.stepApplyRules},
			}
			return append(steps, o.perServer(p.Servers, "Apply the rules on server %s", o.stepApplyOn)...), nil
		}},
	}
}

func rawInput[T any](raw json.RawMessage) (T, error) {
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("reading the task input: %w", err)
	}
	return v, nil
}

func inputOf[T any](t task.Task) (T, error) {
	var v T
	if err := json.Unmarshal(t.Input, &v); err != nil {
		return v, fmt.Errorf("reading the task input: %w", err)
	}
	return v, nil
}

// StartTask submits a task and runs it in the background.
func (o *Ops) StartTask(ctx context.Context, kind, subjType, subjID string, input any, actor string) (task.Task, error) {
	eng := o.Engine()
	if eng == nil {
		return task.Task{}, problem.New(problem.ServiceUnavailable, "The task engine is not running yet.").WithRetryAfter(5)
	}
	// A task that changes the structure or the distribution of a table is refused while the table has snapshots (phase 23, 14.5), unless the request asked for them to be deleted.
	if !deleteSnapshotsAsked(ctx) {
		if err := o.refuseWhileTableSnapshots(ctx, kind, subjType, subjID); err != nil {
			return task.Task{}, err
		}
	}
	// A table task waits while a database export runs in its database (the catalog, the schema and the data must not be taken at different structural states).
	if tableTaskKind(kind) {
		// The check and the start are one step: an export that starts between them would find no table task.
		o.dbTaskMu.Lock()
		defer o.dbTaskMu.Unlock()
		if err := o.exportRunning(ctx, subjType, subjID); err != nil {
			return task.Task{}, err
		}
	}
	if deleteSnapshotsAsked(ctx) {
		// The last thing before the task is submitted, so that a request that is refused for another reason deletes nothing.
		if _, err := o.deleteTableSnapshotsFor(ctx, kind, subjType, subjID, actor); err != nil {
			return task.Task{}, err
		}
	}
	t, err := eng.Submit(ctx, kind, task.Subject{Type: subjType, ID: subjID}, input, actor)
	if err != nil {
		var x *task.ExcludedError
		if errors.As(err, &x) {
			return t, x.Problem()
		}
		return t, err
	}
	o.wg.Add(1)
	go func() { //nolint:contextcheck // the run outlives the request
		defer o.wg.Done()
		if err := eng.RunNow(o.bg(), t.ID, nil); err != nil && o.bg().Err() == nil { //nolint:contextcheck // the background run outlives the request
			o.Log.Error("task ended with an error", "task", t.ID, "kind", kind, "error", err)
		}
	}()
	return t, nil
}

func dbExists(ctx context.Context, x execer, name string) (bool, error) {
	var ok bool
	err := x.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_database WHERE datname = $1)", name).Scan(&ok)
	return ok, err
}

// PrepareCreateDatabase validates a create request and returns the task
// input; nothing is created yet.
func (o *Ops) PrepareCreateDatabase(ctx context.Context, actor string, req api.DatabaseCreateRequest) (any, error) {
	var errs []problem.FieldError
	if !dbNameRE.MatchString(req.Name) || protectedDB[req.Name] || importdb.HasPrefix(req.Name) {
		errs = append(errs, field("/name", "must match ^[a-z_][a-z0-9_]{0,62}$, not be a system database and not start with "+strings.Join(importdb.Prefixes(), ", "), "pattern"))
	}
	servers := o.others(ctx)
	p := createParams{Name: req.Name, Owner: actor, Servers: ids(servers), Encoding: "UTF8", ConnectionLimit: -1, BucketCount: 128,
		Durability: "sync", LedgerMode: "off", DigestInterval: 3600, CreatedBy: actor}
	if g := req.General; g != nil {
		if g.Owner != "" {
			p.Owner = g.Owner
		}
		if g.Encoding != "" {
			p.Encoding = g.Encoding
		}
		p.LcCollate, p.LcCtype = g.LcCollate, g.LcCtype
		if g.ConnectionLimit != nil {
			p.ConnectionLimit = *g.ConnectionLimit
		}
	}
	if _, err := sqlx.NewIdent(p.Owner); err != nil {
		errs = append(errs, field("/general/owner", "is not a valid role name", "pattern"))
	}
	for _, l := range []struct{ f, v string }{{"/general/encoding", p.Encoding}, {"/general/lcCollate", p.LcCollate}, {"/general/lcCtype", p.LcCtype}} { // in this order: the answer is the same every time
		if l.v != "" && !localeRE.MatchString(l.v) {
			errs = append(errs, field(l.f, "contains characters that are not allowed", "pattern"))
		}
	}
	if p.ConnectionLimit < -1 {
		errs = append(errs, field("/general/connectionLimit", "must be -1 or more", "out_of_range"))
	}
	if s := req.Sharding; s != nil {
		p.Sharding = s.Enabled
		if s.Mode != "" && s.Mode != "row" && s.Mode != "schema" && s.Mode != "both" {
			errs = append(errs, field("/sharding/mode", "must be row, schema or both", "enum"))
		}
		if s.Mode != "" && s.Mode != "row" && !s.Enabled {
			errs = append(errs, field("/sharding/mode", "needs sharding to be enabled", "invalid_combination"))
		}
		if s.DistributeNewSchemas != nil && *s.DistributeNewSchemas && s.Mode != "schema" && s.Mode != "both" {
			errs = append(errs, field("/sharding/distributeNewSchemas", "needs the mode schema or both", "invalid_combination"))
		}
		p.ShardingMode = s.Mode
		p.DistributeNew = s.DistributeNewSchemas != nil && *s.DistributeNewSchemas
		if s.BucketCount != nil {
			if *s.BucketCount < 1 || *s.BucketCount > 4096 {
				errs = append(errs, field("/sharding/bucketCount", "must be between 1 and 4096", "out_of_range"))
			} else {
				p.BucketCount = *s.BucketCount
			}
		}
	}
	if r := req.Replication; r != nil && r.Durability != "" {
		if _, ok := durabilityGUC[r.Durability]; !ok {
			errs = append(errs, field("/replication/durability", "must be async, sync or syncApply", "enum"))
		}
		p.Durability = r.Durability
	}
	if l := req.Ledger; l != nil {
		switch l.Mode {
		case "", "off", "optIn":
			if l.Mode != "" {
				p.LedgerMode = l.Mode
			}
		case "appendOnly", "updatable":
			return nil, problem.New(problem.UnsupportedOp, "A database-wide ledger mode of "+l.Mode+" is not supported yet; use optIn and enable the ledger per table.")
		default:
			errs = append(errs, field("/ledger/mode", "is not a ledger mode", "enum"))
		}
		if l.DigestIntervalSeconds != nil {
			if *l.DigestIntervalSeconds < 60 || *l.DigestIntervalSeconds > 86400 {
				errs = append(errs, field("/ledger/digestIntervalSeconds", "must be between 60 and 86400", "out_of_range"))
			} else {
				p.DigestInterval = *l.DigestIntervalSeconds
			}
		}
	}
	// What the instance has to say (does the owner exist, are the locales known) is asked also when the request has a mistake already, so that one answer lists every mistake
	// that can be found; a name that is taken is a 409 and only when nothing else is wrong.
	bad := map[string]bool{}
	for _, e := range errs {
		bad[e.Field] = true
	}
	err := o.asService(ctx, "postgres", func(tx pgx.Tx) error {
		if ok, err := dbExists(ctx, tx, p.Name); err != nil {
			return err
		} else if ok && len(errs) == 0 {
			return problem.New(problem.AlreadyExists, fmt.Sprintf("Database %q already exists.", p.Name))
		}
		if !bad["/general/owner"] {
			if ok, err := roleExistsTx(ctx, tx, p.Owner); err != nil {
				return err
			} else if !ok {
				errs = append(errs, field("/general/owner", "role does not exist", "not_found"))
			}
		}
		if !bad["/general/encoding"] {
			if msg, err := probeEncoding(ctx, tx, p.Encoding); err != nil {
				return err
			} else if msg != "" {
				errs = append(errs, field("/general/encoding", msg, "not_found"))
			}
		}
		for _, l := range []struct{ pointer, value string }{{"/general/lcCollate", p.LcCollate}, {"/general/lcCtype", p.LcCtype}} {
			if l.value == "" || bad[l.pointer] {
				continue
			}
			if msg, err := probeLibcLocale(ctx, tx, l.value); err != nil {
				return err
			} else if msg != "" {
				errs = append(errs, field(l.pointer, msg, "not_found"))
			}
		}
		if len(errs) > 0 {
			return problem.Validation("The database request is invalid.", errs...)
		}
		return nil
	})
	if err != nil {
		var pr *problem.Problem
		if len(errs) > 0 && !(errors.As(err, &pr) && pr.Code == problem.ValidationFailed) {
			// the instance could not be asked, and the request has mistakes of its own: those are the answer, as they were before the instance was asked at all
			return nil, problem.Validation("The database request is invalid.", errs...)
		}
		return nil, wrap(err)
	}
	if err := o.ownerOnEveryServer(ctx, p.Owner, servers); err != nil {
		return nil, err
	}
	return p, nil
}

// ownerOnEveryServer refuses a create request whose owner role is missing on another server (issue 75). A role that was made with SQL on one server is not
// copied to the others: only the role operations of the control plane copy a role. Without this check the task found it at CREATE DATABASE on the other server
// and the request was accepted for nothing. A server that cannot be asked is not judged here: the task waits for it and its own steps then decide.
func (o *Ops) ownerOnEveryServer(ctx context.Context, owner string, servers []OtherServer) error {
	if o.Remote == nil || owner == "" {
		return nil
	}
	q := "SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = '" + strings.ReplaceAll(owner, "'", "''") + "'"
	for _, s := range servers {
		sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		rows, err := o.Remote.Query(sctx, s.ID, "postgres", q)
		cancel()
		if err != nil || len(rows) > 0 {
			continue
		}
		return problem.New(problem.Unprocessable, fmt.Sprintf("The owner role %q does not exist on server %s. A role that was made with SQL on one server is not copied to the others. "+
			"Make it known to the control plane with PATCH /api/v1/roles/%s (kingres-cli role update %s), which copies it to every server, and create the database again.", owner, s.ID, owner, owner))
	}
	return nil
}

// clientOnlyEncodings are the names that pg_char_to_encoding knows but a database cannot use (the list GET /database-create-options leaves out).
var clientOnlyEncodings = []string{"BIG5", "GBK", "GB18030", "JOHAB", "SJIS", "SHIFT_JIS_2004", "UHC"}

// probeEncoding asks the instance whether it knows the server encoding. A name it does not know, or one that only clients use, is refused here with the
// text of the refusal; without the probe the request was accepted (202) and the task failed at CREATE DATABASE. It returns "" for a usable name.
func probeEncoding(ctx context.Context, tx pgx.Tx, name string) (string, error) {
	var id int
	if err := tx.QueryRow(ctx, "SELECT pg_catalog.pg_char_to_encoding($1)", name).Scan(&id); err != nil {
		return "", err
	}
	if id < 0 || slices.Contains(clientOnlyEncodings, strings.ToUpper(name)) {
		return fmt.Sprintf("the encoding %q is not an encoding a database can have; GET /database-create-options lists them", name), nil
	}
	return "", nil
}

// probeLibcLocale asks the instance whether the operating system has the libc locale: CREATE COLLATION makes PostgreSQL call newlocale() on the name, and
// it is undone at once (the collation is made in the temporary schema, in a savepoint that is rolled back). It returns the text of the refusal for a
// locale the instance cannot use, "" when it can, and an error for anything else. The probe proves the locale on this server only (another server of the
// cluster may lack it) and does not compare it with the requested encoding: a name that exists but does not fit the encoding (en_US.ISO-8859-1 with UTF8)
// is still refused by CREATE DATABASE in the task. Without the probe a name that the host lacks is found only when the task runs CREATE DATABASE, after the
// request was accepted. The locales that the
// instance knows are listed by getDatabaseCreateOptions (GET /database-create-options).
func probeLibcLocale(ctx context.Context, tx pgx.Tx, name string) (string, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = sp.Rollback(context.WithoutCancel(ctx)) }()
	err = run(ctx, sp, stmt().Text("CREATE COLLATION pg_temp.kingres_locale_probe (provider = libc, locale =").Lit(name).Text(")"))
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "22023" {
		return fmt.Sprintf("the locale %q is not available on this server; GET /database-create-options lists the locales it knows", name), nil
	}
	return "", err
}

func (o *Ops) stepCreateDB(ctx context.Context, env *task.Env) error {
	p, err := inputOf[createParams](env.Task)
	if err != nil {
		return err
	}
	return o.createDB(ctx, p)
}

// writableConnector is what a service connector that knows the instances of this server adds (cluster.Service): the connection to every instance that
// is the primary of a group, and whether there is one. A database exists in the cluster of every group, so it is made on the primaries the server
// runs; the standbys get it by replication. A connector without it (a test double) has the one instance that ServiceConn names.
type writableConnector interface {
	HasWritable() bool
	EachWritable(ctx context.Context, db string, f func(c *pgx.Conn) error) error
}

// noPrimaryHere is true on a server that runs only standbys (its home instance became a standby by a switchover and it promoted nothing): a
// database is made and dropped on the primaries, and this server gets the change by replication, so there is nothing to apply here. Before this check the
// step went to the home instance, which refused with 25006 (read-only) and was tried again until its budget was over (0.5.1).
func (o *Ops) noPrimaryHere() bool {
	w, ok := o.Service.(writableConnector)
	if !ok {
		return false
	}
	// A server without instance management (no manager, no pg-bin-dir, an external single instance) knows no instances at all: its service connection is the
	// database it has, as before 0.5.1, and "no writable instance" would be only the absence of the list.
	if e, ok := o.Service.(interface{ Enabled() bool }); ok && !e.Enabled() {
		return false
	}
	return !w.HasWritable()
}

// onPostgres calls f with a connection to the postgres database of each primary this server runs (the one instance ServiceConn names for a connector
// that does not know the instances).
func (o *Ops) onPostgres(ctx context.Context, f func(c *pgx.Conn) error) error {
	if w, ok := o.Service.(writableConnector); ok {
		return w.EachWritable(ctx, "postgres", f)
	}
	c, err := o.Service.ServiceConn(ctx, "postgres")
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	return f(c)
}

// createDB creates the database on the primaries of this server (not an error when it exists). A server that runs no primary has nothing to do.
func (o *Ops) createDB(ctx context.Context, p createParams) error {
	if o.noPrimaryHere() {
		return nil
	}
	return o.onPostgres(ctx, func(c *pgx.Conn) error {
		if ok, err := dbExists(ctx, c, p.Name); err != nil || ok {
			return err // an earlier run of this step already created it
		}
		b := stmt().Text("CREATE DATABASE").ID(sqlx.MustIdent(p.Name)).Text("OWNER").ID(sqlx.MustIdent(p.Owner)).
			Text("TEMPLATE template0 ENCODING").Lit(p.Encoding)
		if p.LcCollate != "" {
			b.Text("LC_COLLATE").Lit(p.LcCollate)
		}
		if p.LcCtype != "" {
			b.Text("LC_CTYPE").Lit(p.LcCtype)
		}
		b.Text("CONNECTION LIMIT").Text(sqlx.Fixed(strconv.Itoa(p.ConnectionLimit)))
		return run(ctx, c, b)
	})
}

// installExtensions installs the selected extensions in database db.
func (o *Ops) installExtensions(ctx context.Context, db string, sharding, ledger bool) error {
	if sharding {
		if err := o.installShard(ctx, db); err != nil {
			return err
		}
	}
	// The ledger and the analytics extensions go into the database of every primary this server runs (the home instance can be a standby); a server without a primary
	// has them by replication. kingres_shard stays on the home instance: the leader that asks for it runs its catalog there.
	return o.onPrimaryInstances(ctx, db, func(ctx context.Context) error {
		if ledger {
			if err := o.installLedgerExt(ctx, db); err != nil {
				return err
			}
		}
		return o.installAnalytics(ctx, db)
	})
}

// installShard installs kingres_shard in database db on the home instance and registers this node when the catalog is empty.
func (o *Ops) installShard(ctx context.Context, db string) error {
	c, err := o.Service.ServiceConn(ctx, db)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	// A home instance that is a standby cannot install anything (25006); say why instead of failing inside CREATE EXTENSION. The leader's catalog is not here then.
	var recovery bool
	if err := c.QueryRow(ctx, `SELECT pg_is_in_recovery()`).Scan(&recovery); err != nil {
		return err
	}
	if recovery {
		return fmt.Errorf("kingres_shard is installed in the home instance of this server, which is a standby (read-only) since a failover or switchover; it has the extension by replication from its primary")
	}
	{
		if err := createExtensionLocked(ctx, c, "kingres_shard"); err != nil {
			return fmt.Errorf("installing kingres_shard: %w", err)
		}
		// the owner of the database may connect between CREATE DATABASE and here: what is read and called next must belong to the extension
		if err := requireExt(ctx, c, extguard.Shard); err != nil {
			return err
		}
		var nodes int
		if err := c.QueryRow(ctx, "SELECT count(*) FROM kingres.node").Scan(&nodes); err != nil {
			return err
		}
		if nodes == 0 {
			if _, err := c.Exec(ctx, "SELECT kingres.init_cluster($1, $2)", o.ServerHost, o.PGPort); err != nil {
				return fmt.Errorf("registering the node in the database: %w", err)
			}
		}
	}
	return nil
}

// installLedgerExt installs kingres_ledger in database db on the instance that ctx names (onPrimaryInstances) or the home instance.
func (o *Ops) installLedgerExt(ctx context.Context, db string) error {
	c, release, err := (pgExt{o: o}).conn(ctx, db)
	if err != nil {
		return err
	}
	defer release()
	if err := createExtensionLocked(ctx, c, "kingres_ledger"); err != nil {
		return fmt.Errorf("installing kingres_ledger: %w", err)
	}
	return nil
}

// installAnalytics installs the storage and partitioning extensions of phase 12, kingres_columnar and kingres_timepart, and pg_stat_statements, in a database that is made
// on this server (the other servers do it in the same step of their own, and a server that is added later gets every extension of the database
// from the leader). An extension that the package of this server does not contain is left out: a database must still be made with an older package.
// kingres_sketch is not installed here; the task database.approximateAggregates does it.
func (o *Ops) installAnalytics(ctx context.Context, db string) error {
	b := o.ext()
	for _, e := range []string{ExtColumnar, ExtTimepart, ExtStatStatements} {
		v, err := b.Available(ctx, db, e)
		if err != nil {
			return fmt.Errorf("looking for %s: %w", e, err)
		}
		if v == "" {
			o.Log.Info("the package of this server does not contain an extension; the database is made without it", "extension", e, "database", db)
			continue
		}
		if err := b.Install(ctx, db, e); err != nil {
			return fmt.Errorf("installing %s: %w", e, err)
		}
	}
	return nil
}

func (o *Ops) stepInstallExtensions(ctx context.Context, env *task.Env) error {
	p, err := inputOf[createParams](env.Task)
	if err != nil {
		return err
	}
	return o.installExtensions(ctx, p.Name, p.Sharding, p.LedgerMode != "off")
}

func (o *Ops) stepRecordSettings(ctx context.Context, env *task.Env) error {
	p, err := inputOf[createParams](env.Task)
	if err != nil {
		return err
	}
	if p.Sharding && o.EnsureCatalogPrimaries != nil {
		// The primaries that are not the default instance of their server (a promoted standby on its own port) are skipped by the registration of the other servers
		// (registerMirrored); they are added here, so that the new database shows every primary at once. A refusal (a failover is running) is not the create.s: the
		// leader.s check of the catalogs adds them in its next round.
		if err := o.EnsureCatalogPrimaries(ctx, p.Name); err != nil && o.Log != nil {
			o.Log.Warn("the catalog of a new sharded database does not show every primary of the cluster yet; the next check of the leader adds them", "database", p.Name, "error", err)
		}
	}
	if err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		bc := any(nil)
		if p.Sharding {
			bc = p.BucketCount
		}
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.database_setting
			(database_name, sharding_enabled, bucket_count, durability, ledger_mode, ledger_digest_interval, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (database_name) DO UPDATE SET sharding_enabled = EXCLUDED.sharding_enabled,
			  bucket_count = EXCLUDED.bucket_count, durability = EXCLUDED.durability,
			  ledger_mode = EXCLUDED.ledger_mode, ledger_digest_interval = EXCLUDED.ledger_digest_interval`,
			p.Name, p.Sharding, bc, p.Durability, p.LedgerMode, p.DigestInterval, p.CreatedBy)
		if err != nil {
			return err
		}
		return o.setDurability(ctx, tx, p.Name, p.Durability)
	}); err != nil {
		return err
	}
	if p.Sharding && (p.ShardingMode == "schema" || p.ShardingMode == "both") {
		return o.setShardingMode(ctx, p.Name, p.ShardingMode, &p.DistributeNew)
	}
	return nil
}

// setShardingMode calls kingres.set_sharding_mode in the database (map group primary: this server). A refusal of the
// extension (it names the schemas or tables that stand in the way) is 409 sharding_mode_in_use.
func (o *Ops) setShardingMode(ctx context.Context, db, mode string, distributeNew *bool) error {
	return o.withDB(ctx, db, func(c *pgx.Conn) error {
		has, err := extUsable(ctx, c, extguard.Shard)
		if err != nil {
			return err
		}
		if has {
			if err := c.QueryRow(ctx, `SELECT to_regprocedure('kingres.set_sharding_mode(text,boolean)') IS NOT NULL`).Scan(&has); err != nil {
				return PGProblem(err)
			}
		}
		if !has {
			return problem.New(problem.UnsupportedOp, "The sharding extension of database "+db+" is older than 0.8; it has no sharding modes.")
		}
		var dn any
		if distributeNew != nil {
			dn = *distributeNew
		}
		if mode == "" { // keep the mode, change only the default for new schemas
			if err := c.QueryRow(ctx, `SELECT mode FROM kingres.sharding_settings`).Scan(&mode); err != nil {
				return PGProblem(err)
			}
		}
		if _, err := c.Exec(ctx, `SELECT kingres.set_sharding_mode($1, $2)`, mode, dn); err != nil {
			var pe *pgconn.PgError
			if errors.As(err, &pe) && (pe.Code == "55000" || pe.Code == "0A000") {
				return problem.New(problem.ShardingModeInUse, pe.Message)
			}
			return PGProblem(err)
		}
		return nil
	})
}

func (o *Ops) setDurability(ctx context.Context, x execer, db, level string) error {
	guc, ok := durabilityGUC[level]
	if !ok {
		return problem.Validation("The database request is invalid.", field("/replication/durability", "must be async, sync or syncApply", "enum"))
	}
	return run(ctx, x, stmt().Text("ALTER DATABASE").ID(sqlx.MustIdent(db)).Text("SET synchronous_commit =").Lit(guc))
}

type dropParams struct {
	Name    string   `json:"name"`
	Servers []string `json:"servers,omitempty"`
}

// PrepareDropDatabase validates a drop request.
func (o *Ops) PrepareDropDatabase(ctx context.Context, name string) (any, error) {
	if !dbNameRE.MatchString(name) || protectedDB[name] {
		return nil, problem.New(problem.Conflict, "This database cannot be dropped.")
	}
	if err := o.guardCronDatabase(ctx, name); err != nil {
		return nil, err
	}
	err := o.asService(ctx, "postgres", func(tx pgx.Tx) error {
		if ok, err := dbExists(ctx, tx, name); err != nil {
			return err
		} else if !ok {
			return problem.New(problem.NotFound, fmt.Sprintf("Database %q does not exist.", name))
		}
		return nil
	})
	if err != nil {
		return nil, wrap(err)
	}
	if err := o.guardCdcMirrors(ctx, name); err != nil {
		return nil, err
	}
	return dropParams{Name: name, Servers: ids(o.others(ctx))}, nil
}

// guardCdcMirrors refuses the drop of a database that a mirror of change data capture targets (409 mirror_targets_database), in any state of the mirror: the record
// (kingres_cp.cdc_mirror, possibly streaming) names the database, so a database made again under the name would become its target. The exclusion trigger of migration 0062
// refuses the drop task only while a mirror is active; a draft, ready, stopped, finished or failed mirror is deleted first (deleteCdcMirror).
func (o *Ops) guardCdcMirrors(ctx context.Context, name string) error {
	var names []string
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "SELECT name FROM kingres_cp.cdc_mirror WHERE database_name = $1 ORDER BY name", name)
		if err != nil {
			return err
		}
		names, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		return wrap(err)
	}
	if len(names) > 0 {
		return problem.New(problem.MirrorTargetsDatabase, mirrorTargetsDetail(name, names))
	}
	return nil
}

func mirrorTargetsDetail(db string, mirrors []string) string {
	return fmt.Sprintf("Database %q cannot be dropped: it is the target of the mirror(s) %s. Stop each mirror (POST /cdc/mirrors/{mirrorId}/stop) and delete it (DELETE /cdc/mirrors/{mirrorId}), then drop the database.", db, strings.Join(mirrors, ", "))
}

func (o *Ops) stepDropDB(ctx context.Context, env *task.Env) error {
	p, err := inputOf[dropParams](env.Task)
	if err != nil {
		return err
	}
	// The guard is asked again here: a configuration change between the request and this step may have named the database (the configuration check refuses a
	// database that a drop task holds, so the two cannot both pass; this is the second look).
	if err := o.guardCronDatabase(ctx, p.Name); err != nil {
		return err
	}
	if err := o.guardCdcMirrors(ctx, p.Name); err != nil {
		return err
	}
	return o.dropDB(ctx, p)
}

// dropDB drops the database on the primaries of this server (a server that runs none has nothing to do: the drop reaches its standbys by replication).
func (o *Ops) dropDB(ctx context.Context, p dropParams) error {
	if protectedDB[p.Name] || !dbNameRE.MatchString(p.Name) {
		return fmt.Errorf("refusing to drop %q", p.Name)
	}
	if o.noPrimaryHere() {
		return nil
	}
	return o.onPostgres(ctx, func(c *pgx.Conn) error { return o.dropDBOn(ctx, c, p) })
}

func (o *Ops) dropDBOn(ctx context.Context, c *pgx.Conn, p dropParams) error {
	// DROP DATABASE makes an immediate checkpoint first, so it takes as long as the checkpointer needs to write the dirty data of the instance (seconds after a load).
	// WITH (FORCE) ends the sessions that are there, but a session that connects in the moment between that and the drop (the collector of the
	// ledger reads every database) makes the drop fail with 55006: that is tried again a few times before the step fails.
	var err2 error
	for attempt := 0; attempt < 6; attempt++ {
		err2 = run(ctx, c, stmt().Text("DROP DATABASE IF EXISTS").ID(sqlx.MustIdent(p.Name)).Text("WITH (FORCE)"))
		if err2 == nil {
			o.clearSkippedExtensionAlerts(ctx, p.Name)
			return nil
		}
		var pe *pgconn.PgError // object_in_use is told by its code, not by the text of the error
		if !errors.As(err2, &pe) || pe.Code != "55006" {
			return err2
		}
		select {
		case <-ctx.Done():
			return err2
		case <-time.After(500 * time.Millisecond):
		}
	}
	return err2
}

func (o *Ops) stepDropSettings(ctx context.Context, env *task.Env) error {
	p, err := inputOf[dropParams](env.Task)
	if err != nil {
		return err
	}
	return o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM kingres_cp.database_setting WHERE database_name = $1", p.Name); err != nil {
			return err
		}
		// The snapshots of its tables were in the database that is gone (phase 23): a later database of the same name must not find their rows.
		if _, err := tx.Exec(ctx, "DELETE FROM kingres_cp.table_snapshot WHERE database_name = $1", p.Name); err != nil {
			return err
		}
		// Which task made which run of kingres_timepart was in the database too: the run ids of a database of the same name start at 1 again, and a stale row of
		// the same (database, run) made the first partition.maintain of the new database fail with "the run of this task was not made" (issue 104).
		if _, err := tx.Exec(ctx, "DELETE FROM kingres_cp.partition_run_task WHERE database_name = $1", p.Name); err != nil {
			return err
		}
		// The database-level values of the configuration are applied by name to every database that exists: a database made again under the name would take over the
		// ALTER DATABASE ... SET values of the one that is gone. The history (config_change) stays.
		if _, err := tx.Exec(ctx, "DELETE FROM kingres_cp.config_value WHERE level = 'database' AND scope_id = $1", p.Name); err != nil {
			return err
		}
		// The stage of atomic visibility (mode, readiness, the pushed catalog version) was the one of the database that is gone; the new one starts off, as a database
		// that has no row does (design 4.1). The Store has a Delete for this that no step called.
		_, err := tx.Exec(ctx, "DELETE FROM kingres_cp.av_database WHERE database_name = $1", p.Name)
		return err
	})
}

// UpdateDatabase applies the mutable settings synchronously.
func (o *Ops) UpdateDatabase(ctx context.Context, actor, name string, req api.DatabaseUpdateRequest) error {
	if !dbNameRE.MatchString(name) || protectedDB[name] {
		return problem.New(problem.NotFound, "No such database.")
	}
	var errs []problem.FieldError
	if g := req.General; g != nil {
		if g.Owner != "" {
			if _, err := sqlx.NewIdent(g.Owner); err != nil {
				errs = append(errs, field("/general/owner", "is not a valid role name", "pattern"))
			}
		}
		if g.ConnectionLimit != nil && *g.ConnectionLimit < -1 {
			errs = append(errs, field("/general/connectionLimit", "must be -1 or more", "out_of_range"))
		}
	}
	if r := req.Replication; r != nil {
		if _, ok := durabilityGUC[r.Durability]; !ok {
			errs = append(errs, field("/replication/durability", "must be async, sync or syncApply", "enum"))
		}
	}
	if s := req.Sharding; s != nil && s.Enabled != nil && !*s.Enabled {
		return problem.New(problem.ImmutableField, "Sharding cannot be turned off.")
	}
	if s := req.Sharding; s != nil {
		if s.Enabled == nil && s.Mode == nil && s.DistributeNewSchemas == nil {
			errs = append(errs, field("/sharding", "at least one property is required", "required"))
		}
		if s.Mode != nil && *s.Mode != "row" && *s.Mode != "schema" && *s.Mode != "both" {
			errs = append(errs, field("/sharding/mode", "must be row, schema or both", "enum"))
		}
	}
	if l := req.Ledger; l != nil {
		switch l.Mode {
		case "", "optIn":
		case "off":
			return problem.New(problem.ImmutableField, "The ledger cannot be turned off.")
		default:
			return problem.New(problem.UnsupportedOp, "A database-wide ledger mode of "+l.Mode+" is not supported yet.")
		}
		if l.DigestIntervalSeconds != nil && (*l.DigestIntervalSeconds < 60 || *l.DigestIntervalSeconds > 86400) {
			errs = append(errs, field("/ledger/digestIntervalSeconds", "must be between 60 and 86400", "out_of_range"))
		}
	}
	if len(errs) > 0 {
		return problem.Validation("The database update is invalid.", errs...)
	}
	db := sqlx.MustIdent(name)
	// Owner and connection limit run as the signed-in role: PostgreSQL decides.
	if g := req.General; g != nil {
		err := o.asRole(ctx, "postgres", actor, func(tx pgx.Tx) error {
			if ok, err := dbExists(ctx, tx, name); err != nil {
				return err
			} else if !ok {
				return problem.New(problem.NotFound, fmt.Sprintf("Database %q does not exist.", name))
			}
			if g.Owner != "" {
				if err := run(ctx, tx, stmt().Text("ALTER DATABASE").ID(db).Text("OWNER TO").ID(sqlx.MustIdent(g.Owner))); err != nil {
					return err
				}
			}
			if g.ConnectionLimit != nil {
				return run(ctx, tx, stmt().Text("ALTER DATABASE").ID(db).Text("CONNECTION LIMIT").Text(sqlx.Fixed(strconv.Itoa(*g.ConnectionLimit))))
			}
			return nil
		})
		if err != nil {
			return wrap(err)
		}
	}
	return wrap(o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		if ok, err := dbExists(ctx, tx, name); err != nil {
			return err
		} else if !ok {
			return problem.New(problem.NotFound, fmt.Sprintf("Database %q does not exist.", name))
		}
		var sharding bool
		var ledger string
		err := tx.QueryRow(ctx, "SELECT sharding_enabled, ledger_mode FROM kingres_cp.database_setting WHERE database_name = $1", name).Scan(&sharding, &ledger)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return problem.New(problem.Conflict, textNotManaged(name))
			}
			return err
		}
		if s := req.Sharding; s != nil && s.Enabled != nil && *s.Enabled {
			// kingres_shard goes into the database on this server and, with kingres.add_node, on every other server (the catalog is a copy in every node's copy of
			// the database, and the router, the bucket moves and the recovery of a node need the extension there). A repeat of the request makes it on the servers
			// that still lack it (add_node is not repeated for a server that is registered).
			if err := o.installExtensions(ctx, name, true, false); err != nil {
				return settingProblem("Sharding could not be switched on for database "+name, err)
			}
			if err := o.registerOnOthers(ctx, name); err != nil {
				return settingProblem("Sharding could not be switched on for database "+name, err)
			}
			if o.EnsureCatalogPrimaries != nil {
				// the primaries that are not the default instance of their server (after a failover) and the groups that were added later (issue 84)
				if err := o.EnsureCatalogPrimaries(ctx, name); err != nil {
					return problem.New(problem.Conflict, "Sharding could not be switched on for database "+name+": "+err.Error())
				}
			}
			if !sharding {
				if _, err := tx.Exec(ctx, "UPDATE kingres_cp.database_setting SET sharding_enabled = true, bucket_count = coalesce(bucket_count, 128) WHERE database_name = $1", name); err != nil {
					return err
				}
			}
			sharding = true
		}
		if s := req.Sharding; s != nil && (s.Mode != nil || s.DistributeNewSchemas != nil) {
			if !sharding {
				return problem.New(problem.Conflict, "Sharding is not enabled in this database; enable it first.")
			}
			mode := ""
			if s.Mode != nil {
				mode = *s.Mode
			}
			if err := o.setShardingMode(ctx, name, mode, s.DistributeNewSchemas); err != nil {
				return err
			}
		}
		if l := req.Ledger; l != nil {
			if l.Mode == "optIn" && ledger == "off" {
				if err := o.installExtensions(ctx, name, false, true); err != nil {
					return settingProblem("The ledger could not be switched on for database "+name, err)
				}
				if err := o.ledgerOnOthers(ctx, name); err != nil {
					return settingProblem("The ledger could not be switched on for database "+name, err)
				}
				if _, err := tx.Exec(ctx, "UPDATE kingres_cp.database_setting SET ledger_mode = 'optIn' WHERE database_name = $1", name); err != nil {
					return err
				}
			}
			if l.DigestIntervalSeconds != nil {
				if _, err := tx.Exec(ctx, "UPDATE kingres_cp.database_setting SET ledger_digest_interval = $2 WHERE database_name = $1", name, *l.DigestIntervalSeconds); err != nil {
					return err
				}
			}
		}
		if r := req.Replication; r != nil {
			if err := o.setDurability(ctx, tx, name, r.Durability); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "UPDATE kingres_cp.database_setting SET durability = $2 WHERE database_name = $1", name, r.Durability); err != nil {
				return err
			}
		}
		return nil
	}))
}

// stepCreateOn creates the database on another server and, for a sharded
// database, registers that server as a node of it.
func (o *Ops) stepCreateOn(ctx context.Context, env *task.Env, server string) error {
	p, err := inputOf[createParams](env.Task)
	if err != nil {
		return err
	}
	if err := o.Fanout.Apply(ctx, server, ApplyDatabaseCreate, p); err != nil {
		return err
	}
	if p.Sharding {
		return o.Fanout.Register(ctx, p.Name, OtherServer{ID: server, PGPort: o.pgPortOf(ctx, server)})
	}
	return nil
}

func (o *Ops) stepDropOn(ctx context.Context, env *task.Env, server string) error {
	p, err := inputOf[dropParams](env.Task)
	if err != nil {
		return err
	}
	return o.Fanout.Apply(ctx, server, ApplyDatabaseDrop, p)
}

// clearSkippedExtensionAlerts clears the alerts extensionSkipped of a database that is gone, on this server (every server drops the database and clears its own).
func (o *Ops) clearSkippedExtensionAlerts(ctx context.Context, database string) {
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, e := tx.Exec(ctx, `UPDATE kingres_cp.alert SET cleared_at = now() WHERE kind = $1 AND cleared_at IS NULL AND split_part(split_part(subject, '|database:', 2), '|', 1) = $2`, sysdb.AlertExtensionSkipped, database)
		return e
	})
	if err != nil && o.Log != nil {
		o.Log.Warn("the alerts of the skipped extensions of a dropped database could not be cleared", "database", database, "error", err)
	}
}

// registerOnOthers registers every other server as a node of the sharded database db, which makes kingres_shard in the database there (kingres.add_node). A server
// that is registered already is left as it is, so a repeat only makes what is missing. A server that cannot be reached stops it and is named: the database is not
// marked as sharded before every server has the extension.
func (o *Ops) registerOnOthers(ctx context.Context, db string) error {
	if o.Fanout == nil {
		return nil
	}
	others, err := o.Fanout.Others(ctx)
	if err != nil {
		return fmt.Errorf("reading the other servers: %w", err)
	}
	for _, s := range others {
		if err := o.Fanout.Register(ctx, db, s); err != nil {
			return fmt.Errorf("making kingres_shard in database %s on server %s: %w", db, s.ID, err)
		}
	}
	return nil
}

// ledgerOnOthers makes kingres_ledger in database db on every other server (the step that a new database makes on each server, without the creation).
func (o *Ops) ledgerOnOthers(ctx context.Context, db string) error {
	if o.Fanout == nil {
		return nil
	}
	others, err := o.Fanout.Others(ctx)
	if err != nil {
		return fmt.Errorf("reading the other servers: %w", err)
	}
	for _, s := range others {
		if err := o.Fanout.Apply(ctx, s.ID, ApplyDatabaseCreate, createParams{Name: db, LedgerMode: "optIn"}); err != nil {
			return fmt.Errorf("making kingres_ledger in database %s on server %s: %w", db, s.ID, err)
		}
	}
	return nil
}

// stepLedgerRetireName is the name of the first step of a database drop, the one that emits the chain-retired events.
const stepLedgerRetireName = "End the publication of the ledger"

// dropCancellable says whether a database drop may still be canceled: only while the step that ends the publication of the ledger has not run (pending, or
// skipped because this server publishes no ledger). Once it is running or done the chains are retired and the drop goes forward to the end.
func dropCancellable(t task.Task) bool {
	for _, s := range t.Steps {
		if s.Name == stepLedgerRetireName {
			return s.State == task.StepPending || s.State == task.StepSkipped
		}
	}
	return true
}

// settingProblem names the real reason of a failed step of a database setting. An error that is a problem already, a PostgreSQL error with a code that PGProblem
// maps to something other than "not available", or a timeout keeps its own answer; any other error (a server that cannot register, a function that refuses)
// was answered by the generic 503 "The local PostgreSQL instance is not available", which hid the cause while the instance was up (issue 90).
func settingProblem(what string, err error) error {
	var p *problem.Problem
	if errors.As(err, &p) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return err
	}
	if connectionError(err) {
		return PGProblem(err) // a restarting or unreachable local instance is retryable (503), not a conflict
	}
	return problem.New(problem.Conflict, what+": "+clipText(err.Error()))
}

// connectionError says whether err means that the local instance could not be reached (a refused or lost connection, a restarting pool), as opposed to a
// refusal of the setting itself.
func connectionError(err error) bool {
	var ne net.Error
	var ce *pgconn.ConnectError
	return errors.As(err, &ne) || errors.As(err, &ce) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || pgconn.SafeToRetry(err)
}
