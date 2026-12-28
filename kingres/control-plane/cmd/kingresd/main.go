// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command kingresd is the control-plane server of KingresDB. It serves the
// management REST API (kingres/api/openapi.yaml) and the web panel.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/apidoc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archmon"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	backupsettings "github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/certreload"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fwdproof"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ha"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/httpapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/leader"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/localsettings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/membership"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/monitor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peers"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/rebalance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/recovery"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sdnotify"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/setup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/standby"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store/pgstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradepeer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walserver"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup/local"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/webui"
)

// version is the KingresDB version; release builds set it with
// -ldflags "-X main.version=...".
var version = "0.1.0-dev"

// commit is the build commit, injected with -ldflags "-X main.commit=...".
var commit = "unknown"

// contractRevision is the revision of kingres/api/openapi.yaml implemented. It is the constant that the database archives name in their
// manifest too; a test fails when it differs from info.version of the contract.
const contractRevision = ops.ContractRevision

func main() {
	hardenProcess()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.LookupEnv, os.Stderr, nil)
	stop()
	if err != nil {
		if errors.Is(err, config.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "kingresd:", err)
		os.Exit(1)
	}
}

// run starts the server and blocks until ctx is canceled or serving fails. When
// ready is not nil, the listen address is sent on it once the server accepts
// connections (used by tests).
func run(ctx context.Context, args []string, env config.Env, stderr io.Writer, ready chan<- string) error {
	// Four modes are not settings: -version, -print-openapi and -print-shipped-keys print and exit; -stop-instances
	// stops the managed instances (used as ExecStop by the service unit).
	var rest []string
	stopOnly := false
	for _, a := range args {
		switch a {
		case "-version", "--version":
			fmt.Fprintf(os.Stdout, "kingresd %s (contract %s, commit %s)\n", version, contractRevision, commit)
			return config.ErrHelp
		case "-print-openapi", "--print-openapi":
			// The OpenAPI document of this build, as the server serves it; the release gate compares its checksum with the attached file.
			doc, err := apidoc.YAML()
			if err != nil {
				return err
			}
			if _, err := os.Stdout.Write(doc); err != nil {
				return err
			}
			return config.ErrHelp
		case "-print-shipped-keys", "--print-shipped-keys":
			// An internal check of the image test (ADR 0080, not documented as a setting): what this server would report as the shipped release keys, read as the user that runs it.
			printShippedKeys(os.Stdout, os.Stderr)
			return config.ErrHelp
		case "-stop-instances", "--stop-instances":
			stopOnly = true
		default:
			rest = append(rest, a)
		}
	}
	rest, te, err := splitTakeEpoch(rest)
	if err != nil {
		return err
	}
	args, rh, err := splitReleaseHold(rest)
	if err != nil {
		return err
	}
	args, bx, err := splitBackupExit(args)
	if err != nil {
		return err
	}
	cfg, err := config.Load(args, env, stderr)
	if err != nil {
		return err
	}
	if bx.kind != "" {
		return backupExit(cfg, bx, os.Stdout)
	}
	// the version that this server reports: the one of the build, and in the build of the cluster tests the one that a test gives it to stand for a server that was upgraded
	version := effectiveVersion(version, cfg)
	if rh.requested {
		var lvl slog.LevelVar
		lvl.Set(cfg.SlogLevel())
		return releaseMapHold(cfg, rh, newLogger(cfg, stderr, &lvl), stderr)
	}
	if te.requested {
		var lvl slog.LevelVar
		lvl.Set(cfg.SlogLevel())
		return takeGroupEpoch(cfg, te, newLogger(cfg, stderr, &lvl), stderr)
	}
	if !stopOnly {
		// One kingresd owns a data directory (the local commands refuse while it runs). A restart by the service manager may start before the old process is gone.
		unlockDir, lerr := lockDataDir(cfg.DataDir, 30*time.Second)
		if lerr != nil {
			return fmt.Errorf("%w (data directory %s)", lerr, cfg.DataDir)
		}
		defer unlockDir()
	}
	// The level can be changed while running (updateThisServerSettings).
	var logLevel slog.LevelVar
	logLevel.Set(cfg.SlogLevel())
	log := newLogger(cfg, stderr, &logLevel)
	log.Info("starting kingresd", "version", version, "config", cfg)
	if cfg.SecretsKeyFileOverridden != "" {
		log.Info("the environment variable KINGRES_SECRETS_KEY_FILE replaces secrets-key-file of the config file", "file", cfg.SecretsKeyFile, "replaced", cfg.SecretsKeyFileOverridden)
	}
	if w := ephemeralWarning(ephemeralRangeFile, ephemeralReservedFS, configPortSpans(&cfg)); w != "" {
		log.Warn(w)
	}

	hostname, err := os.Hostname()
	if err != nil {
		hostname = "localhost"
	}
	started := time.Now()

	node, err := setup.Open(cfg.DataDir, time.Now)
	if err != nil {
		return fmt.Errorf("opening node state: %w", err)
	}
	log.Info("node state", "state", node.State(), "state_file", node.StatePath())
	if node.State() == setup.Uninitialized {
		// The token itself is never logged; only where to read it.
		log.Info("setup token available", "file", node.TokenPath())
	}

	sink, err := audit.OpenFile(cfg.AuditFile, time.Now)
	if err != nil {
		return fmt.Errorf("opening audit log: %w", err)
	}
	defer sink.Close()

	_, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return fmt.Errorf("parsing listen address: %w", err)
	}
	serverHost := cfg.ServerHost
	if serverHost == "" {
		serverHost = hostname
	}
	binDir, found, err := cluster.ResolveBinDir(cfg.PGBinDir)
	if err != nil {
		return err
	}
	// The orderly stop checks nothing: every program it runs delays the request for the
	// fast shutdown, after which the lease watchdog stands down (see lease.StandDown).
	if found && !stopOnly {
		vctx, vcancel := context.WithTimeout(ctx, 30*time.Second)
		err := cluster.VerifyBinaries(vctx, binDir)
		vcancel()
		if err != nil {
			return fmt.Errorf("%w (setting pg-bin-dir / KINGRES_PG_BIN_DIR)", err)
		}
		log.Info("PostgreSQL programs", "dir", binDir)
	} else if found {
		// -stop-instances: the programs are there and are not verified (see above); saying that none were found would be false.
		log.Info("PostgreSQL programs (not verified: orderly stop)", "dir", binDir)
	} else {
		log.Warn("no PostgreSQL programs found (set pg-bin-dir): this server cannot create or manage a cluster")
	}
	if n := len(cfg.MetricsToken); n > 0 && n < 32 {
		log.Warn("metrics-token is shorter than 32 characters: a short scrape token can be guessed from the network; use a long random one", "length", n)
	}
	internalPort := 0
	if cfg.InternalListen == "" && binDir != "" && !stopOnly {
		// A server that runs alone can ignore this. Servers that will run together need it on every one of them: it is how they find each other when one joins or is
		// added, and a join that finds nothing there fails (the REST port plus one is where the others look).
		log.Info("the internal API is off (internal-listen is empty): this server cannot join another server, be added to a cluster or add servers; to run several servers together set internal-listen (environment KINGRES_INTERNAL_LISTEN, for example 0.0.0.0:8092, the REST port plus one) on every server and restart it")
	}
	if cfg.InternalListen != "" {
		_, ip, perr := net.SplitHostPort(cfg.InternalListen)
		if perr != nil {
			return fmt.Errorf("internal-listen: %w", perr)
		}
		internalPort, _ = strconv.Atoi(ip)
		if rp, _ := strconv.Atoi(port); internalPort != rp+1 {
			log.Warn("the internal API is not on the port above the REST API: other servers find it there when they join or add this server", "listen", cfg.Listen, "internal-listen", cfg.InternalListen)
		}
	}
	faultHook := fault.New(cfg.HA.FaultDir)
	svc, err := cluster.New(cluster.Config{
		DataDir: cfg.DataDir, BinDir: binDir, SocketDir: cfg.SocketDir, PGPort: cfg.PGPort, PGListen: cfg.PGListen,
		ServerHost: serverHost, TLSCertFile: cfg.TLSCertFile, TLSKeyFile: cfg.TLSKeyFile, Logger: log,
		InternalPort: internalPort, Version: version, CertificateLifetime: cfg.CertificateLifetime, CertificateDNSNames: cfg.CertificateDNSNames, Fault: faultHook,
	}, node)
	if err != nil {
		return fmt.Errorf("preparing instance management: %w", err)
	}
	if m := svc.Manager(); m != nil {
		m.SetStopTimeoutHook(faultHook.InstanceStopTimeout) // inert unless a fault file sets it (tests)
	}
	// The sealed store of the stored LDAP bind password (phase 16, design 4.3a A.1): one directory outside every instance directory, the standby copy and the backup of
	// the system database. The render policy of the manager is set here, before any instance starts: the file of an instance is never rendered without the secrets
	// of this server and the check of the TLS of the LDAP client library (a check that cannot be completed counts as unverified, so a start fails closed).
	instance.SetLdapSecretDir(filepath.Join(cfg.DataDir, "secrets")) // the library of the stored bind password reads the store from here (written to every instance file)
	// A key file that the administrator provides is always rendered into the managed files (instance.EnsureConfig). The stored LDAP bind password stays held
	// (a finding, a log line, the gate of the stored password) while a running instance has an older library mapped or does not use the current key file; every
	// other kind works with the external key, and the hold lifts itself, asked afresh on every check, when the instances are restarted (hookHold, design 18.1 and
	// 18.2 of credential-store-040.md).
	var hold *hookHold
	if cfg.SecretsKeyFile != "" && svc.Manager() != nil {
		kf, aerr := filepath.Abs(cfg.SecretsKeyFile)
		if aerr != nil {
			kf = cfg.SecretsKeyFile
		}
		hm := svc.Manager()
		hold = &hookHold{stale: hm.HookLibraryStale, applied: hm.HookKeyFileApplied, keyFile: kf, log: log}
		hm.SetHookKeyFileReader(func(rctx context.Context, id int) (string, bool, error) { return runningKeyFile(rctx, svc, hm, id) })
		hm.SetHookRecheck(hold.Request) // after a render, a reload and every start of an instance, not only at the tick; coalesced, never waits
		sctx, scancel := context.WithTimeout(ctx, 30*time.Second)
		hold.Check(sctx)
		scancel()
		go hold.Run(ctx, time.Minute)
	} else if cfg.SecretsKeyFile != "" {
		kf, aerr := filepath.Abs(cfg.SecretsKeyFile)
		if aerr != nil {
			kf = cfg.SecretsKeyFile
		}
		instance.SetLdapSecretKeyFile(kf)
	}
	secrets, serr := secretstore.OpenWith(filepath.Join(cfg.DataDir, "secrets"), secretstore.Options{KeyFile: cfg.SecretsKeyFile})
	if serr != nil {
		log.Error("the store of the secrets could not be opened; stored bind passwords are not available on this server", "error", serr.Error())
	} else if err := secrets.RemoveStaleTemps(); err != nil {
		log.Warn("stale temp files of the secret store were not removed", "error", err.Error())
	}
	if secrets != nil && hold != nil {
		secrets.SetExtraFindings(hold.Findings)
	}
	if secrets != nil {
		if m := svc.Manager(); m != nil {
			// a rekey is refused, before any file is touched, while a running instance still has an older kingres_ldap_password library mapped
			secrets.SetRekeyGuard(func() error {
				gctx, gcancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer gcancel()
				return m.HookLibraryStale(gctx)
			})
		}
	}
	var secretOps atomic.Pointer[ops.Ops]
	if m := svc.Manager(); m != nil {
		facts := hostFactsOf(cfg)
		m.SetRenderPolicy(func(ref string) (string, string, error) {
			if secrets == nil {
				return "", "", errors.New("no secret store")
			}
			_, tuple, pw, err := secrets.Active(ref)
			if err != nil {
				return "", "", err
			}
			return tuple, pw.Reveal(), nil
		}, func() bool {
			if o := secretOps.Load(); o != nil {
				return o.LdapVerified()
			}
			return facts().LdapTLS.Verified
		})
	}
	svc.SetExtensionSkippedHandler(raiseExtensionSkipped(serviceAlertSys(svc), serverHost, log))
	svc.SetExtensionAppliedHandler(clearExtensionSkipped(serviceAlertSys(svc), serverHost, log))
	// The WAL root of this server (phase 20): the server side of its internal calls, the local recovery of an interrupted move, and the token an instance under a
	// move must carry when it starts.
	var walSrv *walserver.Server
	walAud := &walAudit{host: serverHost}
	if svc.Enabled() {
		walSrv = newWalServer(svc, serverHost, log, faultHook)
		svc.Manager().SetWalMoveHook(walSrv.Expect)
	}
	if svc.Enabled() {
		// An instance that fenced itself (its group lease was lost) is not started as a
		// primary again until the lease manager holds a lease (package lease).
		svc.Manager().SetStartGate(lease.Gate(filepath.Join(cfg.DataDir, leaseDirName), svc.GateInfo))
		// A restart does not start an instance after the orderly stop of the service has begun (kingresd -stop-instances leaves the mark; the next start of the
		// service removes it, below).
		svc.Manager().SetServiceStopCheck(func() bool {
			_, err := os.Stat(filepath.Join(cfg.DataDir, leaseDirName, serviceStoppingMark))
			return err == nil
		})
	}
	if stopOnly {
		sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer scancel()
		// First of all, before any instance is asked: a restart that runs in the kingresd of this service must not start an instance behind this stop.
		if err := writeServiceStoppingMark(filepath.Join(cfg.DataDir, leaseDirName)); err != nil {
			log.Warn("leaving the mark that the service is stopping", "error", err)
		}
		// The watchdog is told to stand down once the fast shutdown was requested, never
		// before; only this path does it (see lease.StandDown).
		return svc.StopInstanceForShutdown(sctx, func(id int, postmaster string) {
			if err := lease.StandDown(filepath.Join(cfg.DataDir, leaseDirName), id, postmaster); err != nil {
				log.Warn("telling the lease watchdog that the instance stops on purpose", "error", err)
			}
		})
	}
	// A start of the service ends the stop that an earlier orderly stop began: instances may be started again.
	if err := os.Remove(filepath.Join(cfg.DataDir, leaseDirName, serviceStoppingMark)); err != nil && !errors.Is(err, os.ErrNotExist) {
		// With the mark standing no instance is started by this process: a service that goes on silently would look alive and keep every database down. It does not start.
		return fmt.Errorf("the mark that the service was stopped could not be removed (%s): remove it by hand, then start the service again: %w", filepath.Join(cfg.DataDir, leaseDirName, serviceStoppingMark), err)
	}
	if svc.Enabled() && svc.Manager().Exists(cluster.NodeID) {
		// A primary that is not running at the start waits for its group lease before
		// kingresd starts it, when the lease of the group is enforced; one that runs
		// (kingresd was restarted) is left alone and judged after the first round.
		var rerr error
		running := func(g int32) bool {
			li, ok := svc.PrimaryOf(g)
			if !ok {
				return false
			}
			up, err := svc.Manager().Running(ctx, li.ID)
			if err != nil {
				rerr = err
			}
			return up
		}
		// The group of a ready standby is enforced even when the record of the lease manager lacks it (see lease.PrepareStart).
		standbyEnforced, serr := standby.EnforcedOnDisk(cfg.DataDir)
		if serr != nil {
			log.Warn("the standby list of this server cannot be read: every primary waits for its group lease before it starts", "error", serr)
		}
		if wait, perr := lease.PrepareStart(filepath.Join(cfg.DataDir, leaseDirName), running, standbyEnforced, epochDirectories(svc)...); perr != nil {
			return fmt.Errorf("preparing the lease directory: %w", perr)
		} else if wait {
			log.Info("the local instance is not running and the lease of its group is enforced: it starts once the lease is held")
		}
		if rerr != nil {
			return fmt.Errorf("looking at the local instance: %w", rerr)
		}
	}
	dsn := cfg.PostgresDSN
	if svc.Enabled() {
		// The managed instance is the target: its service credentials are
		// created by the setup task and read from the data directory.
		if d := svc.ServiceDSN("kingres_system"); d != "" {
			dsn = d
		} else {
			dsn, err = pgconninfo.Format(pgconninfo.Pair{Key: "host", Value: "127.0.0.1"}, pgconninfo.Pair{Key: "port", Value: strconv.Itoa(cfg.PGPort)}, pgconninfo.Pair{Key: "dbname", Value: "kingres_system"}, pgconninfo.Pair{Key: "user", Value: "kingresd"})
			if err != nil {
				return err
			}
		}
	}
	haReg := ha.NewRegistry()
	haCalls := newCallTable()
	fenceMem, ferr := fence.Open(cfg.DataDir)
	if ferr != nil {
		log.Warn("the memory of fenced task runs", "error", ferr)
	}
	certHooks := &hookList{}
	pg, err := pgstore.New(pgstore.Options{
		DSN: dsn, Logger: log, PanelPort: port, Version: version, Started: started, NodeTLS: svc.NodeTLSConfig, HA: haReg,
	})
	if err != nil {
		return err
	}
	defer pg.Close()
	log.Info("PostgreSQL target", "target", pg.Target())

	authn, err := auth.NewPostgres(dsn, 5*time.Second)
	if err != nil {
		return err
	}
	authn.Log = log
	if svc.Enabled() {
		authn.SetVerifierSource(svc.RoleVerifier)
	}
	// A request waits (bounded) for an instance that cannot be asked for a moment, and nobody is signed
	// in against an instance the lease watchdog may still fence (lease.Manager.Confirming).
	gatedAuthn := auth.Gated(authn, func() error {
		if c, ok := haReg.Leases().(interface{ Confirming() bool }); ok && c.Confirming() {
			return errors.New("this server has not renewed the lease of its group since it started")
		}
		return nil
	})
	checkedAuthn := auth.Retrying(gatedAuthn, auth.DefaultUnavailableWait)
	// The join call of the internal API is reachable without a client certificate: at most a few of its callers
	// wait for an unavailable instance at the same time (ST-10).
	joinAuthn := auth.RetryingLimited(gatedAuthn, auth.DefaultUnavailableWait, 8)
	sessions := auth.NewStore(cfg.SessionTTL, cfg.MaxSessions, time.Now)
	web, err := webui.Handler()
	if err != nil {
		return fmt.Errorf("loading embedded panel: %w", err)
	}

	var opsSvc *ops.Ops
	var ring *monitor.Ring
	var proxy *cluster.Proxy
	if svc.Enabled() {
		if proxy, err = svc.NewProxy(); err != nil {
			return err
		}
		ring = monitor.NewRing(1440, 2000)
		// Local is set whether or not the internal API is on: the steps of a task that run on this server (the preload change, the restart of an
		// instance, the extension checks) use it, and a one-server install, which a package starts without "internal-listen", has no one else to run them.
		opsSvc = &ops.Ops{Service: svc, Local: svc, Roles: proxy, Instances: svc.Manager(), WritableIDs: svc.WritableIDs, LocalDirOfPort: localDirOfPort(svc), ServerHost: serverHost, PGPort: cfg.PGPort, Log: log, DiskFree: diskFreeOf(serverHost, cfg.DataDir), ExtAllowUnlisted: cfg.ExtensionsAllowUnlisted, Fault: faultHook}
		opsSvc.Audit = auditFn(sink, log)
		opsSvc.Transfer = transferConfig(cfg, checkedAuthn, auditFn(sink, log))
		opsSvc.HostFacts = hostFactsOf(cfg)
		opsSvc.SecretStore = secrets
		secretOps.Store(opsSvc)
		opsSvc.ActorAudit = func(ctx context.Context, actor, action string, details map[string]any) {
			auditFn(sink, log)(ctx, audit.Event{Actor: actor, Source: "rest", Action: action, ResourceType: "extension", Outcome: audit.OutcomeSuccess, Details: details})
		}
		opsSvc.SystemAudit = func(ctx context.Context, action string, details map[string]any) {
			auditFn(sink, log)(ctx, audit.Event{Actor: "system", Source: "system", Action: action, ResourceType: "server", Outcome: audit.OutcomeSuccess, Details: details})
		}
		writeAudit := auditFn(sink, log)
		opsSvc.AuditSystem = func(ctx context.Context, action, resourceType, resourceID, actor, outcome string, taskID int64, details map[string]any) {
			ev := audit.Event{Actor: actor, Source: "system", Action: action, ResourceType: resourceType, ResourceID: resourceID, Outcome: outcome, Details: details}
			if taskID > 0 {
				ev.TaskID = &taskID
			}
			writeAudit(ctx, ev)
		}
		opsSvc.ExtRegistry, opsSvc.ExtTestHook = testRegistry(log)
		opsSvc.CleanProbeFiles()
	}
	deps := httpapi.Deps{
		Logger: log, Store: pg, Setup: node, Sessions: sessions, Authenticator: checkedAuthn, Audit: sink,
		Web: web, Version: version, Commit: commit, Hostname: hostname, ListenAddr: cfg.Listen,
		LoopbackOnly: !cfg.AllowRemoteSetup, TrustedProxies: cfg.TrustedProxies, SetupService: svc, DataDir: cfg.DataDir, Ops: opsSvc, Started: started, Metrics: ring, MetricsToken: cfg.MetricsToken,
		LogDir: svc.LogDir, MaxBodyBytes: cfg.MaxBodyBytes,
		RequestTimeout: cfg.RequestTimeout, LoginRateLimit: cfg.LoginRateLimit,
		LoginRateWindow: cfg.LoginRateWindow, SessionTTL: cfg.SessionTTL, TLS: cfg.TLSCertFile != "",
	}
	if proxy != nil {
		deps.Proxy = proxy
	}
	var bkp *backupParts
	var bsvc *service.Service
	credSource := &repocreds.Lazy{}
	kf := ""
	if cfg.SecretsKeyFile != "" {
		var aerr error
		if kf, aerr = filepath.Abs(cfg.SecretsKeyFile); aerr != nil {
			kf = cfg.SecretsKeyFile
		}
	}
	// the archive helper is a process of its own and finds the key of the store of the secrets from its state file (also when there is none: a key file that was taken away
	// must not stay in an older state file); the state files that were written before are rewritten now (review M2 of 2026-12-08)
	archive.SetSecretsKeyFile(kf)
	if n, rerr := archive.RefreshStateFiles(cfg.DataDir); rerr != nil {
		log.Warn("the state files of the archive helper could not all be refreshed", "error", rerr.Error())
	} else if n > 0 {
		log.Info("the state files of the archive helper now name the key file of the store of the secrets", "files", n)
	}
	// what restores left behind (a crash, or a release up to 0.5.6, which never removed these files): only the files of a restore that is under way stay (it has its marker)
	if _, underWay, merr := restorestate.ReadMarker(cfg.DataDir); merr == nil {
		if n, serr := archive.SweepRestoreStates(cfg.DataDir, underWay); serr != nil {
			log.Warn("old state files of restores could not be removed", "error", serr.Error())
		} else if n > 0 {
			log.Info("removed old state files of restores", "files", n)
		}
	}
	if svc.Enabled() && svc.Manager() != nil {
		bs := newBackupService(svc, node, cfg.DataDir, binDir, credSource)
		bsvc = bs
		if opsSvc != nil {
			bkp = newBackupParts(svc, node, opsSvc, bs.Engine, serverHost, cfg.DataDir, binDir, log)
			bs.Tasks, bs.Topology, bs.Switch = bkp.starter, bkp.topology, bkp.dispatcher
			bs.RestorePeers, bs.ServerID = bkp.dispatcher, serverHost
			bs.LeaderTerm = leaderTerm(opsSvc)
			bkp.tasks.LeaderTerm = bs.LeaderTerm
			bs.ClusterName = func() string { return node.Snapshot().ClusterName }
			bkp.pusher = bkp.settingsPusher(cfg.DataDir, log)
			bs.OnSettings = func(ctx context.Context, _ backupsettings.Settings) { bkp.pusher.Changed(ctx) }
			bkp.service = bs
			bkp.wireRestore(svc, bs.Engine, serverHost, cfg.DataDir, binDir, opsSvc.Engine, haReg)
			svc.Manager().SetBeforeStart(bkp.switcher.Provision)
		}
		deps.Backup = bs
	}
	if opsSvc != nil {
		partition := partitionMetrics(opsSvc)
		deps.ExtraMetrics = func(w io.Writer) { partition(w); opsSvc.WriteCloneSnapshotMetrics(w) }
		if bkp != nil {
			leaderLines := deps.ExtraMetrics
			deps.ExtraMetrics = func(w io.Writer) {
				leaderLines(w)
				bkp.writeMetrics(w, svc, cfg.DataDir, serverHost)
			}
		}
	}
	if svc.Enabled() {
		lso := localsettings.Options{
			DataDir: cfg.DataDir, Instances: svc.Manager(), InstanceID: cluster.NodeID, PGPort: cfg.PGPort, Level: &logLevel, Log: log}
		if opsSvc != nil {
			// The profile change of this server (phase 20): its instances, and the bounds of the calculator read from the system database.
			lso.Memory = localMemory{svc: svc}
			lso.Bounds = func(ctx context.Context, profileChange bool) (instance.CalcParams, error) {
				return opsSvc.WarmupMemoryBounds(ctx, serverHost, profileChange)
			}
		}
		deps.LocalSettings, err = localsettings.New(lso)
		if err != nil {
			return err
		}
	}
	leaders := leader.New(pg.ManagerLeader, 2*time.Second, nil)
	lastLeader := &leaderMemory{}
	var members *membership.Manager
	var stby *standbyParts
	var receiver *membership.Receiver
	peerDir, err := peers.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	deps.InternalAPIDisabled = cfg.InternalListen == "" && svc.Enabled()
	// The leader signs the assertions of gather calls with the key of its server certificate,
	// read at every use so that a renewed certificate is used without a restart.
	gatherSigner := &fwdproof.Signer{Load: func() (tls.Certificate, error) {
		return tls.LoadX509KeyPair(filepath.Join(svc.PKIDir(), cluster.ServerCertFile), filepath.Join(svc.PKIDir(), cluster.ServerKeyFile))
	}}
	if cfg.InternalListen != "" && svc.Enabled() {
		_, iport, perr := net.SplitHostPort(cfg.InternalListen)
		if perr != nil {
			return fmt.Errorf("internal-listen: %w", perr)
		}
		if err := peerDir.Put(peers.Peer{ServerID: serverHost, InternalAddr: net.JoinHostPort(serverHost, iport)}); err != nil {
			return fmt.Errorf("recording this server in the peer directory: %w", err)
		}
		pc := peerclient.New(peerclient.Config{Self: serverHost, PKIDir: svc.PKIDir(), Peers: peerDir, Revoked: svc.RevokedSerials, Fault: faultHook})
		deps.Forwarder = &peerclient.Forwarder{Self: serverHost, Leaders: leaders, Client: pc}
		opsSvc.Recorder = opsSvc.NewPeerRecorder(func(ctx context.Context) (string, bool, error) {
			return lastLeader.resolve(ctx, leaders, serverHost)
		}, pc)
		members = &membership.Manager{Svc: svc, Ops: opsSvc, Peers: peerDir, Client: peerclient.New(peerclient.Config{Self: serverHost, PKIDir: svc.PKIDir(), Peers: peerDir, Revoked: svc.RevokedSerials, Timeout: 10 * time.Minute, Fault: faultHook,
			Lost: func(id string) bool { return haReg.Liveness().State(id) == ha.PeerDead }}), Leaders: leaders, Self: serverHost, Version: version, Log: log, GatherSigner: gatherSigner, Fault: faultHook,
			SelfPeer: peers.Peer{ServerID: serverHost, InternalAddr: net.JoinHostPort(serverHost, iport)},
			Audit: func(ctx context.Context, ev audit.Event) {
				if _, err := sink.Append(ctx, ev); err != nil {
					log.Error("writing the audit log", "error", err)
				}
			}}
		receiver = &membership.Receiver{M: members, Authn: joinAuthn, VerifyToken: svc.VerifyToken}
		warmSrv := &local.Server{Instances: warmupInstances{svc: svc}, Memory: warmupMemory{svc: svc}, DataDir: func(id int) (string, error) { return svc.Manager().DataDir(id) }}
		members.Warmup = warmSrv
		if walSrv != nil {
			members.Wal = walSrv
			opsSvc.Wal = walRemote{self: serverHost, local: walSrv, members: members}
			walAud.emit = members.Audit
		}
		wi := warmupInstaller{self: serverHost, local: warmSrv, members: members}
		opsSvc.WarmInstaller, opsSvc.WarmInspector, opsSvc.WarmSlicer, opsSvc.WarmMemory, opsSvc.WarmAutoPrewarm = wi, wi, wi, wi, wi
		members.OnCertificateInstalled = func() { pc.ForgetAll(); members.Client.ForgetAll(); certHooks.run() }
		opsSvc.Fanout, opsSvc.InstanceOwner = members, members.InstanceBelongsTo
		opsSvc.Remote = members
		stby, err = newStandbyParts(cfg, svc, serverHost, log, members.Audit, members, opsSvc, haReg)
		if err != nil {
			return fmt.Errorf("preparing the standbys: %w", err)
		}
		opsSvc.Host = hostRemote{self: serverHost, svc: svc, client: members.Client}
		haCalls.Register(callHostReport, func(ctx context.Context, _ string, _ []byte) (any, error) { return localHostReport(ctx, svc), nil })
		if walSrv != nil && stby != nil {
			opsSvc.WalSync = walMoveSync{self: serverHost, agent: stby.agent, client: members.Client}
		}
		if bkp != nil {
			members.BackupJoin = bkp.joinHook(svc, cfg.DataDir)
			opsSvc.WalAllowance = ops.SumWalAllowances(bkp.walAllowance) // phase 24 adds its term here, beside backup's
			members.WalAllowance = opsSvc.WalAllowanceFunc
			bkp.wireStandbys(stby.leader, opsSvc.Engine)
		}
		deps.Members = members
		deps.Gatherer, deps.GatherTimeout = membership.Gatherer{M: members}, cfg.GatherTimeout
		deps.PeerUptime = members.PeerUptime
	}
	// The shared credential store (0.4.0, ADR 0067): the receiving side of this server for the internal calls, and the leader's service. The owners of the secrets
	// (phases 22, 24 and 16) register their providers in opsSvc.CredOwners and open their kinds with secretstore.SetKindAvailable.
	if opsSvc != nil && svc.Enabled() && secrets != nil {
		owners := &credsvc.OwnerRegistry{}
		var cpeers credsvc.Peers = credsvc.NoPeers{}
		if members != nil {
			cpeers = membership.CredPeers{M: members}
		}
		local, cerr := opsSvc.StartCredStore(secrets, cpeers, owners, []string{cfg.DataDir})
		if cerr != nil {
			log.Warn("the store of the secrets did not start cleanly", "error", cerr.Error())
		}
		if members != nil {
			members.Cred = local
		}
		opsSvc.CredOwners = owners
		credSource.Set(local)
		secretstore.SetKindAvailable(secretstore.KindBackupS3, true)
		secretstore.SetKindAvailable(secretstore.KindBackupRepoKey, true)
		if bsvc != nil {
			// phase 22 keeps the keys of its repositories in this store: the repository is the owner of its two secrets
			owners.Register(repocreds.OwnerKind, bsvc.OwnerProvider())
			bsvc.Creds = opsSvc.Creds
		}
		if bkp != nil {
			bkp.tasks.SecretServers = secretServers(opsSvc.Creds)
			bkp.credsReconcile = func(ctx context.Context) error { _, err := opsSvc.Creds.Reconcile(ctx); return err }
		}
		// kingres_secret_state, kingres_secret_uses_total and kingres_secret_push_seconds (the labels are kinds and states, never an id or a value)
		prevMetrics := deps.ExtraMetrics
		deps.ExtraMetrics = func(w io.Writer) {
			if prevMetrics != nil {
				prevMetrics(w)
			}
			opsSvc.Creds.Metrics(w)
		}
		opsSvc.CredRekey = func(ctx context.Context, server string) error {
			if server == serverHost || members == nil {
				return secrets.Rekey()
			}
			return membership.CredPeers{M: members}.Rekey(ctx, server)
		}
	}
	var cfgp *configParts
	if opsSvc != nil && svc.Enabled() {
		cfgp = newConfigParts(svc, serverHost, log, members, opsSvc, faultHook)
		deps.Config = cfgp.leader
	}
	if bkp != nil && members != nil {
		bkp.connect(members.Client.Do)
	}
	var rbs *rebalance.Service
	if opsSvc != nil && svc.Enabled() {
		rbs = newRebalance(svc, opsSvc, pg, haReg, log, auditFn(sink, log))
		rbs.Backoff = cfg.RebalanceRetryBackoff
		if members != nil {
			rbs.RemoveServer = members.RemoveServer
		}
		if stby != nil && stby.leader != nil {
			wireStandbyRelocation(rbs, stby.leader, opsSvc, svc)
		}
		deps.Rebalance = rbs
	}
	foDeps := &failoverDeps{}
	var fos *failover.Service
	if opsSvc != nil && svc.Enabled() && members != nil && stby != nil {
		fos = newFailover(svc, opsSvc, members, stby, haReg, haCalls, serverHost, faultHook, cfg.DataDir, log, auditFn(sink, log), foDeps)
		deps.Failover = fos
		rec := &recovery.Service{Conns: svc, IsLeader: func(ctx context.Context) bool { id, err := leaders.Get(ctx); return err == nil && id == serverHost }}
		deps.Recovery = rec
		prevRecMetrics := deps.ExtraMetrics
		deps.ExtraMetrics = func(w io.Writer) {
			if prevRecMetrics != nil {
				prevRecMetrics(w)
			}
			rec.Metrics(w)
		}
		if foDeps.mf != nil {
			deps.MapFailover = foDeps.mf
		}
		if rbs != nil {
			wireMapGroupHandOver(rbs, fos, faultHook)
		}
	}
	if opsSvc != nil {
		deps.CloneSnapshot = opsSvc
	}
	// Atomic visibility of distributed transactions (phase 8, part 1; not released): the service, its internal call and the hook after a promotion.
	var avs *avParts
	if opsSvc != nil && svc.Enabled() {
		avs = newAtomicVisibility(svc, serverHost, log, members, opsSvc, haCalls, auditFn(sink, log))
		deps.AtomicVisibility = avs.svc
		if fos != nil {
			fos.Runner.OnPromoted = avs.promotedHook
			fos.Runner.BeforePromote = avs.beforePromoteHook
		}
	}
	// The signing keys of the ledger and the scheduler that runs their jobs on the manager leader.
	var lgs *ledgerParts
	if opsSvc != nil && svc.Enabled() {
		opsSvc.WarmTopology = warmTopology(pg)
		lgs, err = newLedgerParts(cfg, svc, serverHost, log, members, opsSvc, leaders, auditFn(sink, log), haCalls, faultHook)
		if err != nil {
			return fmt.Errorf("preparing the signing keys of the ledger: %w", err)
		}
		liveSecrets, liveOut, liveIn, err := wireLiveTransfer(lgs.sched, opsSvc, lgs.sys, pg, haReg, svc.PKIDir(), cfg.Orchestrator == "kubernetes", log)
		if err != nil {
			return fmt.Errorf("wiring the live transfer: %w", err)
		}
		cdcRecords := wireCdcSecrets(opsSvc)
		cdcRuntime, err := wireCdc(lgs.sched, opsSvc, lgs.sys, pg, cdcRecords, filepath.Join(cfg.DataDir, "cdc"), cfg.Orchestrator == "kubernetes", func() string { return node.Snapshot().ClusterID }, log)
		if err != nil {
			return fmt.Errorf("wiring the mirrors: %w", err)
		}
		deps.Cdc = cdcRuntime
		deps.LiveSecrets = liveSecrets
		deps.LiveOut = liveOut
		deps.LiveIn = liveIn
		deps.LedgerSigning = lgs.svc
		deps.LedgerPublication = lgs.coll
		deps.LedgerAnchoring = lgs.anchor
		deps.LedgerWitnesses = lgs.witness
		deps.LedgerNotary = lgs.notary
		deps.LedgerAudit = lgs.audit
		if prev := deps.ExtraMetrics; prev != nil {
			deps.ExtraMetrics = func(w io.Writer) { prev(w); lgs.audit.Metrics(w) }
		}
		if avs != nil {
			if err := lgs.sched.Add(avs.schedulerJob(svc)); err != nil {
				return fmt.Errorf("preparing the keeper of atomic visibility: %w", err)
			}
		}
	}
	// The upgrade of the cluster from the console (phase 19): the service, the backend of the two task kinds and the internal calls of the leader to the helpers. A server without the
	// internal API, or without Unix sockets, keeps the backend that says it is not built.
	var upg *upgradeParts
	if opsSvc != nil && svc.Enabled() {
		if upg = newUpgradeParts(cfg.ConfigFile, cfg.DataDir, serverHost, version, cfg.Orchestrator, log, svc, members, leaders, opsSvc, cfgLeaderOf(cfgp), fos, auditFn(sink, log), haCalls); upg != nil {
			deps.Upgrade = upg.svc
			opsSvc.UpgradeCluster, opsSvc.UpgradeFetch = upg.cluster, upg.fetch
		}
	}
	if deps.Upgrade == nil {
		deps.ImageServer = imageServer(serverHost, version, cfg.Orchestrator, upgradepeer.ImageBuild(upgradepeer.ImageMarker, upgradepeer.HelperPath, nil))
	}
	var heldReason atomic.Pointer[func() string]
	deps.HeldBack = func() string {
		if f := heldReason.Load(); f != nil {
			return (*f)()
		}
		return ""
	}
	deps.LeaderTrusted = leaderTrusted(haReg, lastLeader, serverHost, cfg.HA.LeaderLossBound)
	api, err := httpapi.New(deps)
	if err != nil {
		return err
	}
	if opsSvc != nil {
		opsSvc.SessionEnder = api.RoleChanged
	}

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           api,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", cfg.Listen, err)
	}

	// Background work has one owner (this function) that waits for it.
	var wg sync.WaitGroup
	bgCtx, cancelBG := context.WithCancel(ctx)
	if bkp != nil {
		bkp.setBackground(bgCtx)
	}
	wg.Add(1)
	go func() { defer wg.Done(); sessions.Run(bgCtx, time.Minute) }()
	if svc.Enabled() {
		startArchiveMonitor(bgCtx, &wg, svc, cfg.DataDir, serverHost, auditFn(sink, log), log, archiveReportSender(members, leaders, serverHost))
	}
	var engineOnce sync.Once
	var engSwap *swapDB
	startEngine := func(dsn string) error {
		if opsSvc == nil {
			return nil
		}
		var err error
		engineOnce.Do(func() {
			var pool *pgxpool.Pool
			if pool, err = cluster.NewSafePool(bgCtx, dsn); err != nil {
				return
			}
			engSwap = newSwapDB(pool, dsn)
			if upg != nil {
				upg.db.set(engSwap)
			}
			var eng *task.Engine
			defs := opsSvc.Definitions()
			defs = append(defs, opsSvc.InstanceDefinitions()...)
			if members != nil {
				defs = append(defs, members.Definitions()...)
			}
			if stby != nil {
				defs = append(defs, stby.leader.Definitions()...)
			}
			if cfgp != nil {
				defs = append(defs, cfgp.leader.Definitions()...)
			}
			if bkp != nil {
				defs = append(defs, bkp.definitions()...)
			}
			if rbs != nil {
				defs = append(defs, rbs.Definitions()...)
			}
			if fos != nil {
				defs = append(defs, fos.Definitions()...)
			}
			if lgs != nil {
				defs = append(defs, lgs.svc.Definitions()...)
			}
			if avs != nil {
				defs = append(defs, avs.svc.Definitions()...)
			}
			eng, err = task.NewEngine(task.NewPGStore(engSwap), defs, task.Options{
				Holder: fmt.Sprintf("%s-%d", hostname, os.Getpid()), Logger: log, Fault: faultHook.TaskPoint, Gate: engineGate(foDeps),
				SubmitGuard: restoreSubmitGuard(cfg.DataDir), TaskGate: restoreTaskGate(cfg.DataDir)})
			if err != nil {
				return
			}
			opsSvc.BG = bgCtx
			opsSvc.SetEngine(eng)
			// the alerts of this server while its system database is a standby (the home instance was demoted): a file beside the other state
			localAlerts, lerr := monitor.OpenLocal(filepath.Join(cfg.DataDir, "alerts-local.json"), log)
			if lerr != nil {
				log.Warn("the local alert store cannot be opened; alerts of a standby system database are not stored", "error", lerr)
			}
			monitor.SetLocal(localAlerts)
			run := &monitor.Runner{Src: monSource{svc}, Ring: ring, Host: serverHost, Local: localAlerts, DiskFault: faultHook.MonitorDiskUsed, Leases: func() []ha.LeaseInfo { return haReg.Leases().Info() }, DataDir: filepath.Join(cfg.DataDir, "instances"), Log: log, System: "kingres_system",
				Interval: cfg.MonitorInterval, LedgerPendingMaxAge: cfg.LedgerPendingMaxAge, RenewFraction: cfg.CertificateRenewFraction,
				Probes: append(append(probesOf(stby), transferProbe(opsSvc, serverHost)), walProbes(walSrv, opsSvc, serverHost)...), Extra: transferMetrics(opsSvc),
				Cert: svc.ServerCertificate, CA: func() *x509.Certificate {
					if ca, err := svc.CA(); err == nil {
						return ca.Cert()
					}
					return nil
				}}
			wg.Add(1)
			go func() { defer wg.Done(); run.Run(bgCtx) }()
			if opsSvc != nil {
				// every server, not only the leader: the reconcile of the sealed store and the 60-second re-check of the LDAP TLS setting (phase 16)
				opsSvc.RestoreUnderWay = func() (bool, error) {
					_, on, err := restorestate.ReadMarker(cfg.DataDir)
					return on, err
				}
				wg.Add(1)
				go func() { defer wg.Done(); opsSvc.RunSecretLoops(bgCtx, 30*time.Second, 60*time.Second) }()
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				runEngineOnLeader(bgCtx, eng, leaders, serverHost, members, log)
				engSwap.Close()
			}()
			if lgs != nil {
				wg.Add(1)
				go func() { defer wg.Done(); lgs.run(bgCtx) }()
			}
			if upg != nil {
				wg.Add(1)
				go func() { defer wg.Done(); upg.run(bgCtx) }()
			}
			if rbs != nil {
				// the automatic rebalance (off unless the cluster setting is on); it does nothing on a server that is not the leader
				rbs.IsLeader = func(ctx context.Context) bool { id, err := leaders.Get(ctx); return err == nil && id == serverHost }
				wg.Add(1)
				go func() { defer wg.Done(); rbs.RunAuto(bgCtx) }()
				wg.Add(1)
				go func() { defer wg.Done(); rbs.RunDrainWatch(bgCtx) }()
			}
			if fos != nil && foDeps.mf != nil {
				auto := newAutoFailover(foDeps.mf, fos, rbs, leaders, serverHost, cfg.HA.FailureTimeout, log)
				if ap, ok := auto.P.(*autoPorts); ok {
					ap.restoreMarker = func() (restorestate.Marker, bool, error) { return restorestate.ReadMarker(cfg.DataDir) }
				}
				wg.Add(1)
				go func() { defer wg.Done(); auto.Run(bgCtx) }()
				pr := newPauseRetry(foDeps.mf, fos, leaders, serverHost, log)
				wg.Add(1)
				go func() { defer wg.Done(); pr.Run(bgCtx) }()
				mm := newMapMonitor(foDeps.mf, cfg.HA.FailureTimeout)
				wg.Add(1)
				go func() { defer wg.Done(); mm.Run(bgCtx) }()
				rep := newSwitchoverRepair(foDeps.mf, fos, leaders, serverHost, log, groupEpochs(foDeps), cfg.DataDir)
				wg.Add(1)
				go func() { defer wg.Done(); rep.Run(bgCtx) }()
			}
		})
		return err
	}
	// K21-C3: where kingresd runs on Kubernetes the addresses of the trusted peers are
	// looked up again, once before the instances start and then at an interval; a peer
	// that restarted asks for a pass at once (POST /peers/refresh).
	peerRefresh := make(chan struct{}, 1)
	svc.OnDSN(func(d string) error {
		if err := startEngine(d); err != nil {
			return err
		}
		if engSwap != nil {
			// the system database moved (a map group failover): the task store follows it
			if err := engSwap.Reconnect(bgCtx, d); err != nil {
				return err
			}
		}
		if err := pg.SetDSN(d); err != nil {
			return err
		}
		// the sign-in checks the roles of this server's own instance (they are on every primary): not the system database that moved
		return authn.SetDSN(svc.ServiceDSN("kingres_system"))
	})
	if proxy != nil && svc.Manager().Exists(cluster.NodeID) {
		if err := proxy.Reset(); err != nil {
			cancelBG()
			wg.Wait()
			return fmt.Errorf("resetting the role mapping: %w", err)
		}
	}
	if walSrv != nil {
		// The local recovery of an interrupted move of the WAL, before any instance is started: with no leader, no task and no system database.
		walAud.add(walSrv.RecoverAll(bgCtx))
		wg.Add(1)
		go func() { defer wg.Done(); runWalSweep(bgCtx, walSrv, walAud) }()
	}
	if every := cfg.PeerRefreshInterval(); every > 0 {
		rctx, rcancel := context.WithTimeout(bgCtx, 30*time.Second)
		if n, err := svc.RefreshPeerAddresses(rctx); err != nil {
			log.Warn("refreshing the addresses of the peers before the start", "error", err)
		} else if n > 0 {
			log.Info("the addresses of peers changed while this server was down", "peers", n)
		}
		rcancel()
		wg.Add(1)
		go func() { defer wg.Done(); svc.RunPeerRefresh(bgCtx, every, peerRefresh, log) }()
	}
	// The managed files get the current key_file line BEFORE kingresd starts any instance (svc.Resume below): an instance that starts from a file without it
	// would come up with the old value and need a second restart (design 18.2). EnsureConfig is repeated for every instance later (configParts.start) and is then a no-op.
	// A copy in progress is left out, as EnsureAllConfigs does: its half-made directory gets no file before the copy is finished or discarded.
	if hold != nil {
		if hm := svc.Manager(); hm != nil {
			for _, id := range hm.IDs() {
				if hm.CopyInProgress(id) {
					continue
				}
				if _, eerr := hm.EnsureConfig(id); eerr != nil {
					log.Warn("rendering the managed file of an instance before its start failed", "instance", id, "error", eerr)
				}
			}
		}
	}
	if err := svc.Resume(bgCtx); err != nil {
		cancelBG()
		wg.Wait()
		return err
	}
	// The migration of the system database is a loop and not a step of the start (issue 87): a server whose lease is not held yet starts its primary later.
	wg.Add(1)
	go func() {
		defer wg.Done()
		svc.RunMigrateWatch(bgCtx, reportSystemMigration(systemAlertSys(svc), serverHost, log))
	}()
	if cfg.PeerRefreshInterval() > 0 && members != nil {
		// Tell the peers that this server is up, so that a rebuilt pod is refused for the time of one
		// lookup and not for an interval plus the cache of the DNS (the peers that do not know the
		// route answer 404 and are left to their interval).
		wg.Add(1)
		go func() { defer wg.Done(); notifyPeers(bgCtx, svc, members, serverHost, log) }()
	}
	if members != nil {
		members.ResumeLeave() // a leave that was under way when kingresd stopped
	}

	if opsSvc != nil && node.State() == setup.Clustered {
		// The stored network rules are the truth; rewrite pg_hba.conf from them.
		startNetworkRules(bgCtx, &wg, 5*time.Second, time.Minute, func() (bool, error) {
			_, on, err := restorestate.ReadMarker(cfg.DataDir)
			return on, err
		}, func(ctx context.Context) error {
			rctx, rcancel := context.WithTimeout(ctx, 30*time.Second)
			defer rcancel()
			applied := opsSvc.ApplyStoredRules(rctx)
			if errors.Is(applied, ops.ErrNoStoredRules) {
				return applied
			}
			if applied == nil {
				if err := reloadWritable(rctx, svc); err != nil {
					log.Warn("reloading the instance", "error", err)
				}
			}
			// A server of 0.4.0 that never had a second server has no rule for its own node (issue 68): it is given at the start.
			if cur, gerr := opsSvc.GetNetworkAccess(rctx); gerr != nil {
				log.Warn("reading the network rules for the rule of the own node", "error", gerr)
			} else if done, oerr := svc.EnsureOwnTrust(rctx, cur.Rules, cur.TLSRequired); oerr != nil {
				log.Warn("letting the server reach its own node", "error", oerr)
			} else if done {
				log.Info("the server now reaches its own node (node rule and certificate settings written)")
			}
			return applied
		}, log)
	}

	hd := &haDeps{Cfg: cfg, Log: log, Svc: svc, Node: node, ServerHost: serverHost, Peers: peerDir, Leaders: leaders, Members: members, Ops: opsSvc, Ring: ring,
		Registry: haReg, Calls: haCalls, Standby: stby, LastLeader: lastLeader, Fault: faultHook, OnCertificateInstalled: certHooks.add, BG: bgCtx, WG: &wg, Audit: func(ctx context.Context, ev audit.Event) {
			if _, err := sink.Append(ctx, ev); err != nil {
				log.Error("writing the audit log", "error", err)
			}
		}}
	if bkp != nil {
		hd.AfterRoles = afterRolesRunner(bgCtx, &wg, completeGroupsTimeout, bkp.switcher.CompleteGroups, log)
		retryAfterRoles(bgCtx, &wg, completeGroupsRetryEvery, hd.AfterRoles)
		retryAfterRoles(bgCtx, &wg, completeGroupsRetryEvery, healArchiveSettings(bkp.switcher, log))
	}
	if members != nil {
		hd.PC = members.Client
	}
	hd.UnavailablePrimaries = pg.UnavailablePrimaries
	hd.MapFailover = foDeps.mf
	hd.IdentityCheck = newIdentityChecker(authn, serverHost)
	// The declaration that a server is lost is checked at a held-back old leader against the administrators' keys that this server cached on disk (adminkeys.go).
	adminKeyCache := openAdminKeys(filepath.Join(cfg.DataDir, "failover"), func() string { return node.Snapshot().ClusterID }, cfg.HA.AdminKeysMaxAge, log)
	hd.LostIdentityCheck = newIdentityChecker(adminKeyCache, serverHost)
	if svc.Enabled() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runAdminKeys(bgCtx, adminKeyCache, serviceAdminVerifiers(svc), adminKeysEvery, log)
		}()
	}
	if members != nil && foDeps.mf != nil {
		wireEscrow(members, foDeps.mf)
	}
	if cfgp != nil {
		cfgp.start(hd, haCalls)
	}
	if bkp != nil {
		bkp.register(haCalls)
		if members != nil {
			bkp.wireCluster(svc, &foPeers{self: serverHost, calls: haCalls, client: members.Client}, serverHost)
		}
		haCalls.Register(archmon.CallReport, newArchiveReceiver(svc).HandleCall)
		isLeader := func(ctx context.Context) bool { id, err := leaders.Get(ctx); return err == nil && id == serverHost }
		bkp.startResumer(bgCtx, &wg, isLeader)
		bkp.startScheduler(bgCtx, &wg, isLeader, log)
		bkp.startFirstBackups(bgCtx, &wg, isLeader, log)
	}
	err = startHA(hd)
	if hd.LeaseMgr != nil {
		why := hd.LeaseMgr.HeldReason
		heldReason.Store(&why)
	}
	if err != nil {
		cancelBG()
		wg.Wait()
		return fmt.Errorf("starting high availability: %w", err)
	}
	// Only now: startHA filled the rest of hd, and the failover code that runs beside the start reads all of it (failoverDeps.get).
	foDeps.publish(hd)
	if bkp != nil {
		bkp.continueRestore(bgCtx, &wg, log)
	}
	if hd.MapFailover != nil {
		hd.MapFailover.ResumeOnStart()
		wg.Add(1)
		go func() { defer wg.Done(); hd.MapFailover.WatchHeldBack(bgCtx) }()
		wg.Add(1)
		go func() { defer wg.Done(); hd.MapFailover.DeliverAttempts(bgCtx) }()
	}

	if cfg.InternalListen != "" && svc.Enabled() {
		var proof *leaderProof
		if hd.LeaseMgr != nil {
			proof = newLeaderProof(hd.LeaseMgr, serverHost, log)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			serveInternal(bgCtx, internalDeps{proof: proof, addr: cfg.InternalListen, refreshPeers: func() {
				select {
				case peerRefresh <- struct{}{}:
				default:
				}
			}, svc: svc, node: node, ring: ring, log: log, started: started,
				serverHost: serverHost, version: version, dataDir: cfg.DataDir, keys: authn, signer: gatherSigner, leaders: leaders, ops: opsSvc, lastLeader: lastLeader, members: members, calls: haCalls, upgradeReceive: upgradeReceiveOf(upg), fault: faultHook, fence: fenceMem, forward: func(ctx context.Context, peer string, fr internalapi.ForwardRequest) (internalapi.ForwardResponse, error) {
					// A forwarding server must be a member of the cluster (CP-07); its certificate was
					// already checked against the CA and the revocation list by the internal API.
					if _, ok := peerDir.Get(peer); !ok {
						return internalapi.ForwardResponse{}, fmt.Errorf("%q is not a server of this cluster", peer)
					}
					return api.ServeForwarded(ctx, peer, fr)
				}, forwardStream: func(ctx context.Context, peer string, fr internalapi.ForwardRequest, body io.Reader, w http.ResponseWriter) error {
					if _, ok := peerDir.Get(peer); !ok {
						return fmt.Errorf("%q is not a server of this cluster", peer)
					}
					return api.ServeForwardedStream(ctx, peer, fr, body, w)
				}, gather: func(ctx context.Context, peer string, fr internalapi.ForwardRequest) (internalapi.ForwardResponse, error) {
					// Every server of the cluster may ask; it must be a member (CP-07).
					if _, ok := peerDir.Get(peer); !ok {
						return internalapi.ForwardResponse{}, fmt.Errorf("%q is not a server of this cluster", peer)
					}
					return api.ServeGathered(ctx, peer, fr)
				}, receiver: receiver})
		}()
	}

	if members != nil && cfg.InternalListen != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runVersionCheck(bgCtx, members, leaders, serverHost, cfg.VersionCheckInterval, log)
		}()
	}
	if members != nil && cfg.InternalListen != "" {
		job := members.NewRenewalJob(cfg.CertificateRenewFraction, cfg.CertificateCheckInterval, cfg.CertificateRetryInterval)
		wg.Add(1)
		go func() { defer wg.Done(); job.Run(bgCtx) }()
		// The leader keeps the sealed copies of the CA key on the servers that can become leader (when the operator switched the escrow on).
		wg.Add(1)
		go func() { defer wg.Done(); members.RunEscrow(bgCtx, time.Minute) }()
	}

	serveErr := make(chan error, 1)
	go func() {
		var err error
		if cfg.TLSCertFile != "" {
			// K21-C7: a renewed certificate (a Kubernetes Secret that changed) is served
			// without a restart; the files are looked at once a minute.
			rel, rerr := certreload.New(cfg.TLSCertFile, cfg.TLSKeyFile)
			if rerr != nil {
				serveErr <- rerr
				return
			}
			rel.OnReload = func(e error) {
				if e != nil {
					log.Error("the TLS certificate of the REST port", "error", e)
					return
				}
				log.Info("the TLS certificate of the REST port was renewed without a restart")
			}
			srv.TLSConfig = rel.Config()
			err = srv.ServeTLS(ln, "", "")
		} else {
			err = srv.Serve(ln)
		}
		serveErr <- err
	}()
	api.SetReady(true)
	if _, err := sdnotify.Notify(os.Getenv("NOTIFY_SOCKET"), "READY=1"); err != nil {
		log.Warn("notifying systemd", "error", err)
	}
	log.Info("listening", "address", ln.Addr().String(), "tls", cfg.TLSCertFile != "")
	if cfg.PlaintextOnNetwork() {
		log.Warn("the REST API listens on a network address without TLS: passwords and tokens cross the network in clear text; set tls-cert-file and tls-key-file or put a TLS terminating proxy in front",
			"address", ln.Addr().String())
	}
	if ready != nil {
		ready <- ln.Addr().String()
	}

	var runErr error
	select {
	case <-ctx.Done():
		log.Info("shutdown requested")
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			runErr = fmt.Errorf("serving: %w", err)
		}
	}

	api.SetReady(false)
	_, _ = sdnotify.Notify(os.Getenv("NOTIFY_SOCKET"), "STOPPING=1")
	shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		log.Warn("graceful shutdown incomplete, closing connections", "error", err)
		_ = srv.Close()
	}
	cancelBG()
	svc.Wait()
	wg.Wait()
	log.Info("stopped")
	return runErr
}

func newLogger(cfg config.Config, out io.Writer, level *slog.LevelVar) *slog.Logger {
	opts := &slog.HandlerOptions{Level: level}
	if cfg.LogFormat == "json" {
		return slog.New(slog.NewJSONHandler(out, opts))
	}
	return slog.New(slog.NewTextHandler(out, opts))
}

// monSource adapts the cluster service to the monitor.
type monSource struct{ svc *cluster.Service }

func (m monSource) ServiceConn(ctx context.Context, db string) (*pgx.Conn, error) {
	return m.svc.ServiceConn(ctx, db)
}

func (m monSource) InstanceRunning(ctx context.Context) (bool, error) {
	return m.svc.Manager().Running(ctx, m.svc.SystemInstance().ID)
}

// reloadWritable reloads every primary instance of this server.
func reloadWritable(ctx context.Context, svc *cluster.Service) error {
	var first error
	for _, id := range svc.WritableIDs() {
		if err := svc.Manager().Reload(ctx, id); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// serviceStoppingMark is the file that the orderly stop of the service (kingresd -stop-instances) leaves in the lease directory before it asks any instance to
// shut down; Manager.Restart reads it (a restart that waits for a shutdown must not start the instance after the service was told to stop), and the next start
// of the service removes it.
const serviceStoppingMark = "service-stopping"

func writeServiceStoppingMark(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, serviceStoppingMark), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600)
}

// localDirOfPort resolves a port to the local instance that listens on it and says whether that instance hosts the system database (the primary of the map group).
func localDirOfPort(svc *cluster.Service) func(port int) (int, bool, bool) {
	return func(port int) (int, bool, bool) {
		for _, li := range svc.LocalInstances() {
			if li.Port == port && !li.Unfinished {
				return li.ID, li.ID == svc.ConnectID() && li.Role.Group == 0 && li.Role.Writable(), true
			}
		}
		return 0, false, false
	}
}
