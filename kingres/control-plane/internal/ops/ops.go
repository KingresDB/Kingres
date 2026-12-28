// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package ops implements the operations of the contract that change the
// cluster: roles, grants, databases, tables, ledger and the query workbench.
//
// Rules that hold for everything in this package:
//
//   - No SQL is built by concatenating request text: identifiers go through
//     sqlx.Ident, values are bind parameters (sqlx.Literal only where
//     PostgreSQL has no parameters, for verifiers and enum-checked values),
//     keywords come from closed sqlx.KeywordSets.
//   - Role and grant changes run on a connection of the signed-in role
//     (Proxy), so PostgreSQL's permission checks apply in addition to the
//     cluster-role check. Only what needs superuser rights (extensions,
//     CREATE DATABASE ... with the shard catalog, ledger functions) uses the
//     service connection.
//   - Errors are *problem.Problem values; nothing returned to a client
//     contains a password, a verifier or driver internals.
package ops

import (
	"context"
	"errors"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcruntime"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerreport"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/storageprobe"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
)

// ServiceConnector opens connections as the service role.
type ServiceConnector interface {
	ServiceConn(ctx context.Context, db string) (*pgx.Conn, error)
}

// RoleConnector opens connections as a signed-in role.
type RoleConnector interface {
	Connect(ctx context.Context, db, role string) (*pgx.Conn, error)
	Revoke(ctx context.Context, role string)
}

// Ops carries the dependencies of the operations.
type Ops struct {
	// UpgradeCluster and UpgradeFetch are the backend of the upgrade of the cluster from the console (phase 19): the helpers, the instances, the store and the GitHub client. nil is a
	// build without the backend: the kinds cluster.upgrade and upgrade.fetch are registered all the same, the preflight is blocked with a reason, and no step can run.
	UpgradeCluster clusterupgrade.Cluster
	UpgradeFetch   clusterupgrade.Fetcher
	// ImportServerWait is how long a step of a database import that can still be undone waits for one server (one that cannot be reached, or one that keeps
	// refusing a change that a moment fixes) before the step fails and the import is undone. Zero is otherErrorBudget; tests set a short time.
	ImportServerWait time.Duration
	// failed remembers when a partition.maintain task of a table last failed (the back-off of a failure before any run exists).
	failed failedTasks
	// adoptList is the last answer of listUnmanagedDatabases (issue 59): every database in it is checked on every server, so it is kept for a short time.
	adoptList adoptListCache
	// Service opens service connections; Roles opens role connections.
	Service ServiceConnector
	Roles   RoleConnector
	// SessionEnder ends the sessions of a role on this server and forgets cached
	// role checks (the HTTP layer provides it); nil does nothing.
	SessionEnder func(role string)
	// Instances writes pg_hba.conf and reloads the local instance.
	Instances InstanceControl
	// WritableIDs lists the instance directories of this server that are a primary: the
	// ones the access rules are written to and the start, stop and restart of this
	// server's instance act on (nil: instance 1 only, the layout of a server that never
	// had a failover).
	WritableIDs func() []int
	// LocalDirOfPort resolves the instance that listens on a port to its directory id on this server, and says whether it hosts the system database; nil: no instance
	// other than the first can be addressed (the start, stop and restart of an instance that is not the first answer 404).
	LocalDirOfPort func(port int) (dir int, hostsSystemDB bool, ok bool)
	// EnforcedPrimary tells whether this server runs the primary of a group that has a standby: a stop or restart of
	// its instances is then never run on a record that could not be written (F2-09): the exclusion of a failover
	// lives in that record. nil: no group is enforced.
	EnforcedPrimary func() bool
	// Recorder writes the tasks of instance start and stop (PeerRecorder on a
	// server that may not be the leader); nil records in this server's own task
	// engine.
	Recorder TaskRecorder
	// Fanout reaches the other servers (nil: this server is alone) and Local is
	// this server's cluster service, which applies roles and rules locally.
	Fanout Fanout
	Local  *cluster.Service
	// ServerHost and PGPort identify this server in the shard catalog.
	ServerHost string
	PGPort     int
	// InstanceOwner tells whether an instance (its id in the shard catalog) is one of
	// the named server's. A peer may record and settle tasks only of its own
	// instances (CP2-20); nil refuses every such call.
	InstanceOwner func(ctx context.Context, instanceID, server string) (bool, error)
	// EnsureCatalogPrimaries registers every primary of the cluster in the catalog of one sharded database (the leader.s reconcile does it for every database every
	// check; the switch of sharding on a database, and the creation of a sharded one, call it for that database once more, so that the answer is the state). Only a
	// refusal of that database counts: another database whose catalog disagrees is the leader.s warning, not this request.s. It refuses while a failover runs. nil: not
	// done here.
	EnsureCatalogPrimaries func(ctx context.Context, db string) error
	// RefreshExtensionAlerts re-reads the servers and raises or clears the extension alerts at once (called when an extension task ends; nil in tests).
	RefreshExtensionAlerts func(ctx context.Context)
	// OnReplicaCount is called after the cluster setting defaultReplicaCount was stored
	// (also when the value is the same): the standby task checks the standbys at once.
	OnReplicaCount func(ctx context.Context) (*task.Task, error)
	// LiveGate answers the questions that decide whether liveTransfer.enabled may change (phase 24); nil reads the transfers from the system
	// database and never finds a shared credential store, so the feature cannot be switched on until one exists.
	LiveGate livetransfer.Gate
	// LiveDriver does the steps of the tasks of the live transfer; nil registers the kinds with the driver that answers that the steps are not available.
	LiveDriver livetransfer.Driver
	// LiveRecover tells a NonIdempotent step of those tasks whether its work is there after a crash; nil: no step can be recovered.
	LiveRecover livetransfer.RecoverFor
	// LedgerDigest and LedgerDigests, when set, make generateLedgerDigest and listLedgerDigests work on every shard group and on the stored
	// digests of the cluster (ledger phase 7, step 5: internal/ledgerround); nil keeps the digest of this server's own chain.
	LedgerDigest  func(ctx context.Context, db, actor string) (api.LedgerDigest, error)
	LedgerDigests func(ctx context.Context, db string, p store.Page) (api.LedgerDigestPage, error)
	// LedgerDigestByID reads one digest by the id the API handed out (the stored digest of the cluster when LedgerDigests is set); false when there is none. With it
	// nil the ids are those of kingres.ledger_digest of this server's chain, as listLedgerDigests then shows them.
	LedgerDigestByID func(ctx context.Context, db string, id int64) (api.LedgerDigest, bool, error)
	// LedgerRetireDatabase, when set, ends the publication of the chains of a database before it is dropped: a final round, the
	// chain-retired events and the aggregate leaf in which every member is retired (step 6). It does nothing for a database with no log.
	LedgerRetireDatabase func(ctx context.Context, db string) error
	// LedgerBundleBuild writes the bundle of a database to w (step 20); files are further files by their path in the bundle (the inclusion
	// proofs). LedgerPublished tells whether the database has a published log. BundleDir is where the files of the bundles are kept.
	LedgerBundleBuild func(ctx context.Context, db string, req api.LedgerBundleRequest, files map[string][]byte, w io.Writer) error
	LedgerPublished   func(ctx context.Context, db string) (bool, error)
	// LedgerChainDiverged and LedgerEpochStart serve acknowledgeLedgerDivergence (step 20): whether the chain of a group is diverged, and the
	// start of the new epoch (a task step, idempotent).
	LedgerChainDiverged func(ctx context.Context, db string, group int32) (bool, error)
	LedgerEpochStart    func(ctx context.Context, db string, group int32, kind, reason, actor string) error
	// LedgerAudit is the check "publication" of a verification: the findings of the audit of the stored logs of a database (nil: not supported).
	LedgerAudit func(ctx context.Context, db string) ([]string, error)
	// LedgerAnchors is the check "anchors" of a verification: it verifies the anchors of a database (scope full or sinceLastVerified; sinceSize is the largest
	// aggregate size that an earlier complete check covered) and returns the document with its evidence (nil: not supported). LedgerReports stores the result.
	LedgerAnchors func(ctx context.Context, db, scope string, sinceSize int64, previous map[int64]int64) (api.LedgerAnchorsCheck, error)
	// LedgerTerm returns the term of the scheduler of this server; the report of a check is written under it, so that a deposed leader writes nothing (nil: no guard).
	LedgerTerm    func() (scheduler.Term, bool)
	LedgerReports ledgerreport.Store
	BundleDir     string
	// AuditSystem writes the closing audit event of a clone, a snapshot or a going back (phase 23, design 22); nil: none.
	AuditSystem SystemAudit
	// Transfer configures the data transfer (contract 0.19.0); nil: this server does not offer it.
	Transfer *TransferConfig
	// DiskFree, when set, tells the free space of the disk of a server (the table lifecycle checks the destinations before it copies); nil skips the check.
	DiskFree DiskFree
	// Remote reads from another server (the extension versions of getApproximateAggregates); nil: the other servers show as unreachable.
	Remote RemoteQuerier
	// ExtRegistry is the extension registry (nil: the one compiled into kingresd). ExtAllowUnlisted is the escape hatch of the configuration file
	// (extensions.allowUnlisted): an extension that the registry does not list is accepted as unsupported. It never overrides a refused entry or a lock.
	// Fault is the fault-injection hook of the tests (nil: off).
	Fault            *fault.Hook
	ExtRegistry      *extregistry.Registry
	ExtAllowUnlisted bool
	// ExtTestHook is the library that the test hook of kingresd added to the registry (only a binary built for the tests has it); the cluster overview says so.
	ExtTestHook string
	// The seams of extension management (tests supply their own).
	extReaderOverride extReader
	// extQueryOverride replaces the one statement that the reader sends to a server (tests); digestCache keeps the digests of the files of the servers for a short time.
	extQueryOverride func(ctx context.Context, server, db, sql string) (string, error)
	digestCache      sync.Map
	// OnWarmupChange is called after the settings of Warm-up were stored (the scheduler reconciles its gated jobs); nil does nothing. warmupOnce and
	// warmupCore hold the part of Warm-up that lives in the system database (see Warmup).
	OnWarmupChange func(ctx context.Context, before, after warmup.Settings)
	warmupOnce     sync.Once
	warmupCore     *warmup.Core
	// maxWorkerProcessesOverride replaces the read of max_worker_processes of the local instance (tests of the worker-slot rule).
	maxWorkerProcessesOverride func(context.Context) (int, error)
	// WarmInstaller reaches the install of the extensions of Warm-up on a server (phase 20); nil: the task fails at its first step.
	WarmInstaller WarmupInstaller
	// WarmMemory stages and reverts the memory of the instances of a server (phase 20, the memory advice); nil: the task fails at its first step.
	WarmMemory WarmupMemoryRemote
	// WarmAutoPrewarm ends the load of the automatic prewarm on a server (phase 20, the stop of M25); nil: the stop answers 503.
	WarmAutoPrewarm WarmupAutoPrewarmRemote
	// Wal reaches the WAL root of a server (phase 20, the task wal.move and the reads of the WAL directory); nil: those answer 503 or 422.
	Wal WalRemote
	// WalPollInterval is the time between two polls of a server during a move (default 2 s; tests).
	WalPollInterval time.Duration
	// walOrphanUnit is the unit of walMove.orphanMinutes (a minute; tests make it a millisecond).
	walOrphanUnit time.Duration
	// WalSync reaches the primary of the group of a standby under a move (the synchronous set and the slot, T-W5 and M29); nil: not looked at.
	WalSync WalSync
	// WalAllowance is the WAL allowance of other features per instance for the size check of the WAL device (phase 20, design section 17): backup adds the archive backlog while it is
	// switched on (internal/backup/walallowance). nil: none, as in 0.3.0.
	WalAllowance func(ctx context.Context) walcheck.AllowanceFunc
	// Host reads the huge pages and the memory settings of a server (phase 20, the host report); nil: the servers show as not reachable.
	Host HostRemote
	// walSyncWaitFor, walBackWaitFor and walRateWindowFor are the waits of the synchronous set and the window of the WAL rate (a minute, three minutes and a minute; tests shorten them).
	walSyncWaitFor, walBackWaitFor, walRateWindowFor time.Duration
	// WarmInspector reaches the inspect of the instances of a server (phase 20); nil: the writes of a policy answer 503.
	WarmInspector WarmupInspectRemote
	// WarmSlicer reaches the slice and the stop calls of a server (phase 20, the runs and the keeper); nil: a run waits for a server that cannot be reached.
	WarmSlicer warmup.Slicer
	// WarmTopology reads the replication topology for the give-way function (the lag of the standbys, a group without a primary); nil leaves those two
	// reasons out.
	WarmTopology warmup.Topology
	// WarmKeeperPreempt ends the passes of the keeper on the instances where a run starts or resumes (O6); nil does nothing.
	WarmKeeperPreempt func(ctx context.Context, keys []warmup.Key)
	// WarmMetrics writes the series of the keeper into the page of metrics; nil writes none.
	WarmMetrics func(w io.Writer)
	// LiveMetrics writes the series of the keeper of the live transfer into the page of metrics; nil writes none.
	LiveMetrics func(w io.Writer)
	// CdcMetrics writes the series of the keeper of the mirrors (phase 25); nil writes none.
	CdcMetrics func(w io.Writer)
	// CdcDriver does the steps of the task kinds of the mirror that need no runner; nil registers the kinds with the driver that answers that they are not built.
	CdcDriver *cdcruntime.Driver
	// CdcGuardReady makes the guard of the mirrors of a database on the primary of a group before a bucket is moved there (design section 22); nil: no mirror is looked after.
	CdcGuardReady func(ctx context.Context, database string, group int32) error
	// CdcCapability lists the servers that do not report the capability of change data capture and those that do not report a sealed credential store (phase 25, C1); nil: every
	// server counts as able, so the switch can go on (a build without the runner reports nothing).
	CdcCapability func(ctx context.Context) (noCapability, notSealed []string, err error)
	// OnLiveTransferChange is called after the settings of the live transfer were written, so that the gated keeper job is started or stopped; nil does nothing.
	OnLiveTransferChange func(ctx context.Context)
	// OnWarmupRunChange is called when a run was paused or ended in a way that the scheduler must see (a gated job that ends a pause that lasted too long);
	// nil does nothing.
	OnWarmupRunChange func(ctx context.Context)
	// rebindOverride and dropDBOverride replace the hooks of Warm-up at the end of the table and database tasks (tests).
	rebindOverride func(ctx context.Context, db, schema, table string)
	dropDBOverride func(ctx context.Context, db string)
	// Audit records an audit event of a task that is not an operation of the REST API (warmupExtensionInstalled and warmupExtensionRemoved); nil records none.
	// The leader wires the sink of the audit log here, as the membership and the standbys have it.
	Audit                     func(ctx context.Context, ev audit.Event)
	extSemOnce                sync.Once
	extSem                    chan struct{}
	extDatabaseExistsOverride func(context.Context, string) error
	preloadStoreOverride      preloadStore
	preloadTopologyOverride   preloadTopology
	// preloadFailoverOverride answers "is a failover or an instance restart unfinished?" for the tests of the preload restarts: the kind of the task, or "".
	preloadFailoverOverride func(context.Context) (string, error)
	preloadBackendOverride  preloadBackend
	// HostFacts reads the package state of this server: the build options, the optional packages, the keytab, the PAM service file and the LDAP TLS setting
	// (phase 16; nil: an empty state, as for an installation without the files). SystemAudit writes an event of the system actor (nil: none).
	HostFacts func() api.ServerPackageState
	// CdcHost is this server's report for change data capture (the answer of POST /host/cdc; nil: a server that reports nothing).
	CdcHost func() api.CdcServer
	// CdcSidecar says that the runner of this server is the sidecar container of the pod (orchestrator kubernetes with KINGRES_CDC_SOCKET set); CdcVersion is the version a
	// sidecar must report to be ready (the version of this server).
	CdcSidecar  bool
	CdcVersion  string
	SystemAudit func(ctx context.Context, action string, details map[string]any)
	// ActorAudit writes an audit event for the role that made a request (the events of an untrusted language, phase 16; nil: none); revokeOverride replaces the
	// revoke of USAGE from PUBLIC (tests).
	ActorAudit     func(ctx context.Context, actor, action string, details map[string]any)
	revokeOverride func(ctx context.Context, db, lang string) error
	// SecretStore is the sealed store of this server (the stored LDAP bind password, phase 16; nil: this server holds none). Alerts raises and clears alerts for the
	// jobs and the tasks of the leader (nil: none). The rest are the leader lock of the generation numbers and the seams of the tests.
	SecretStore *secretstore.Store
	// Creds is the leader's side of the shared credential store of 0.4.0 (internal/credsvc; nil: the store is not run on this server) and CredRekey asks one server to move
	// its secrets to a new root key (this server or another one over the internal API).
	Creds *credsvc.Service
	// CredOwners is the registry that the owners of the secrets (phases 22, 24 and 16) register their providers in.
	CredOwners        *credsvc.OwnerRegistry
	CredRekey         func(ctx context.Context, server string) error
	Alerts            partsched.Alerts
	secretMu          sync.Mutex
	ldap              ldapTLS
	ldapGuardOverride LdapGuard
	// RestoreUnderWay says that a restore holds this server (its marker): the rules of the stored record are then not written back into pg_hba.conf, since the record
	// that answers may be the one of the restore point. nil: never.
	RestoreUnderWay       func() (bool, error)
	refUsedOverride       func(ref string) bool
	loginRolesOverride    func(ctx context.Context) ([]string, error)
	secretRecordsOverride secretRecords
	secretNodeOverride    func(server string) secretNode
	secretMembersOverride func(ctx context.Context) []string
	// hostFactsOverride replaces the read of one server (tests); pkgSeen is the optional packages of each server at the last check.
	hostFactsOverride func(ctx context.Context, server string) (api.ServerPackageState, error)
	rulesOverride     func(ctx context.Context) ([]api.NetworkAccessRule, error)
	pkgMu             sync.Mutex
	pkgSeen           map[string]string
	// factsUnread is, per server, since when its facts could not be read; pkgNow replaces the clock (tests). Both are guarded by pkgMu.
	factsUnread map[string]factsUnread
	pkgNow      func() time.Time
	// preloadInstancesOverride answers "which instances does this server have?" and preloadStandbysOverride "which standby records are there?" (tests).
	preloadInstancesOverride func(ctx context.Context, server string) ([]PreloadInstance, error)
	preloadStandbysOverride  func(ctx context.Context) ([]preloadStandbyRec, error)
	// preloadGrace counts the evaluations of the alert of an instance that runs another list than the record.
	preloadGrace          preloadGrace
	databaseNamesOverride func(context.Context) ([]string, error)
	// storedConfigOverride answers storedConfig (the stored cluster-level values of the named parameters) for the tests.
	storedConfigOverride func(ctx context.Context, names []string, allLevels bool) (map[string]string, error)
	clusterExtOverride   clusterExt
	// extBackendOverride replaces the local PostgreSQL side of the extension steps (tests).
	extBackendOverride extBackend
	// ledgerUpgradeOverride replaces the ledger upgrade of a database on this server (tests).
	ledgerUpgradeOverride func(ctx context.Context, db string) error
	// metrics counts the runs of time-partitioning policies (maintain.go).
	metrics partitionMetrics
	// approxRecordOverride replaces the write of the setting into the system database (tests).
	approxRecordOverride func(context.Context, approxParams) error
	// tableBackendOverride replaces the database side of the table tasks (tests).
	tableBackendOverride tableBackend
	// BG bounds background task runs; Wait waits for them.
	BG  context.Context
	Log *slog.Logger

	engineP    atomic.Pointer[task.Engine]
	wg         sync.WaitGroup
	applyState applyState
	life       lifecycle
	// stmts tracks the running workbench statements (cancel.go).
	stmts statements
	// xferSt is the staging store and the master key, opened at the first use (transfer.go).
	xferMu sync.Mutex
	// startMu orders the check of the limits of the transfers with the start of the task, so that two requests of one role cannot both pass it.
	startMu sync.Mutex
	xferSt  *xferState
	// dbw holds the structure of the database exports that run, vals the validations of archives that run (dbexport.go, archivevalidate.go).
	dbw dbWorks
	// dbTaskMu makes the check "a database export runs" and the start of a table task one step (and the reverse).
	dbTaskMu sync.Mutex
	vals     validations
	// imps holds what the steps of the database imports that run share in this process (dbimport.go).
	imps imports
	// planLimit and probes serve the plan of a clone (clonesnap_plan.go); the two overrides replace the storage report of this server and the reporter of the other servers (tests).
	planLimit             clonePlanLimiter
	probes                storageprobe.Cache
	storageReportOverride func(ctx context.Context, db string) ([]clonesnap.InstanceStorage, error)
	// reloadHook, when set (tests), is called at the stages of the reload transaction of a going back of a table: "locked" after the lock is held, "beforeCommit" before COMMIT.
	reloadHook func(stage string)
	// copyHook, in a test, runs before the transaction of a table snapshot copy ("beforeLock") and after its lock and check ("locked").
	copyHook func(stage string)
	// reloadRateOverride, when set (tests), is the assumed bytes per second of the estimate of a going back of a table.
	reloadRateOverride      int64
	storageReporterOverride StorageReporter
	// cloneConnOverride replaces the connection of a step of the closure to an instance (tests); closureNetOverride replaces the cluster that the engine reaches (tests).
	cloneConnOverride  func(ctx context.Context, instanceID int, db string) (*pgx.Conn, error)
	closureNetOverride closureNet
}

// SetEngine installs the task engine once the system database exists.
func (o *Ops) SetEngine(e *task.Engine) { o.engineP.Store(e) }

// Engine returns the task engine, or nil before it exists.
func (o *Ops) Engine() *task.Engine { return o.engineP.Load() }

func (o *Ops) bg() context.Context {
	if o.BG == nil {
		return context.Background()
	}
	return o.BG
}

// Go runs f in the background, waited for by Wait.
func (o *Ops) Go(f func()) {
	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		f()
	}()
}

// Background is the context of background task runs.
func (o *Ops) Background() context.Context { return o.bg() }

// Wait waits for the background task runs started by StartTask.
func (o *Ops) Wait() { o.wg.Wait() }

// execer is what both pgx.Conn and pgx.Tx offer.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

var errBuild = errors.New("internal error: a statement could not be built")

func run(ctx context.Context, x execer, b *sqlx.Builder) error {
	st, err := b.Build()
	if err != nil {
		return errBuild
	}
	_, err = x.Exec(ctx, st.SQL, st.Args...)
	return err
}

func stmt() *sqlx.Builder { return new(sqlx.Builder) }

// asRole runs f in a transaction on a connection of role to database db.
func (o *Ops) asRole(ctx context.Context, db, role string, f func(tx pgx.Tx) error) error {
	if role == "" {
		// A change replayed from the leader: PostgreSQL's checks already passed there.
		return o.asService(ctx, db, f)
	}
	if o.Roles == nil {
		return problem.New(problem.UnsupportedOp, "This server cannot act as the signed-in role (no managed instance).")
	}
	if err := ClientDatabase(db); err != nil {
		return err
	}
	c, err := o.Roles.Connect(ctx, db, role)
	if err != nil {
		o.logConnect(role, err)
		return connectProblem(err)
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	return inTx(ctx, c, func(tx pgx.Tx) error {
		// The startup parameter fixes the path of the session; this keeps it for the transaction whatever the code before did to the session.
		if _, err := tx.Exec(ctx, "SET LOCAL search_path = pg_catalog"); err != nil {
			return err
		}
		return f(tx)
	})
}

// asService runs f in a transaction on a service connection to db.
func (o *Ops) asService(ctx context.Context, db string, f func(tx pgx.Tx) error) error {
	if o.Service == nil {
		return problem.New(problem.UnsupportedOp, "This server has no managed instance.")
	}
	c, err := o.Service.ServiceConn(ctx, db)
	if err != nil {
		return connectProblem(err)
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	return inTx(ctx, c, f)
}

func inTx(ctx context.Context, c *pgx.Conn, f func(tx pgx.Tx) error) error {
	tx, err := c.Begin(ctx)
	if err != nil {
		return connectProblem(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := f(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return PGProblem(err)
	}
	return nil
}

func connectProblem(err error) error {
	var pe *pgconn.PgError
	switch {
	case errors.Is(err, cluster.ErrNotEnabled):
		return problem.New(problem.SessionExpired, "The session has no database access any more; sign in again.")
	case errors.As(err, &pe) && len(pe.Code) >= 2 && pe.Code[:2] == "28":
		return problem.New(problem.Forbidden, "PostgreSQL does not allow this role to connect to the database.")
	case errors.As(err, &pe) && pe.Code == "3D000":
		return problem.New(problem.NotFound, "The database does not exist.")
	case errors.As(err, &pe) && pe.Code == "42501":
		return problem.New(problem.Forbidden, "PostgreSQL does not allow this role to connect to the database.")
	}
	return problem.New(problem.ServiceUnavailable, "The local PostgreSQL instance is not available.").WithRetryAfter(5)
}

// PGProblem maps a PostgreSQL error to a problem without leaking internals:
// only the SQLSTATE and PostgreSQL's own message for errors the caller can act
// on (which never contain passwords or verifiers).
func PGProblem(err error) error {
	if err == nil {
		return nil // "return x, PGProblem(rows.Err())" must not turn a success into "the instance is not available"
	}
	var p *problem.Problem
	if errors.As(err, &p) {
		return p
	}
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		if errors.Is(err, errBuild) {
			return problem.New(problem.InternalError, "An unexpected error occurred.")
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return problem.New(problem.ServiceUnavailable, "The operation timed out.").WithRetryAfter(5)
		}
		return problem.New(problem.ServiceUnavailable, "The local PostgreSQL instance is not available.").WithRetryAfter(5)
	}
	switch pe.Code {
	case "42501":
		return problem.New(problem.Forbidden, "PostgreSQL refused the operation: insufficient privilege.")
	case "42710", "42P04", "42P06", "42P07", "23505":
		return problem.New(problem.AlreadyExists, "The object already exists.")
	case "2BP01", "55006":
		return problem.New(problem.RoleInUse, "The object is in use: "+pe.Message)
	case "42704", "3D000", "3F000", "42P01":
		return problem.New(problem.NotFound, "PostgreSQL: "+pe.Message)
	case "57014":
		return problem.New(problem.Unprocessable, "The statement was canceled (timeout).")
	}
	if len(pe.Code) >= 2 && (pe.Code[:2] == "08" || pe.Code[:2] == "53" || pe.Code[:2] == "57") {
		return problem.New(problem.ServiceUnavailable, "The local PostgreSQL instance is not available.").WithRetryAfter(5)
	}
	return problem.SQL(pe.Message, pe.Code, int(pe.Position))
}

func (o *Ops) logConnect(role string, err error) {
	if o.Log != nil {
		o.Log.Warn("connecting as the signed-in role failed", "role", role, "error", err)
	}
}

// factsUnread is the first and the last check at which the facts of a server could not be read.
type factsUnread struct{ first, last time.Time }
