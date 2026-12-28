// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fwdproof"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/leader"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/membership"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/monitor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/serverinfo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/setup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// internalDeps are what the internal listener needs.
type internalDeps struct {
	addr       string
	svc        *cluster.Service
	node       *setup.Manager
	ring       *monitor.Ring
	log        *slog.Logger
	started    time.Time
	serverHost string
	version    string
	dataDir    string
	// leaders reads the manager leader from the catalog; forward runs a
	// forwarded operation (only ever called on the leader).
	leaders *leader.Resolver
	forward func(ctx context.Context, peer string, req internalapi.ForwardRequest) (internalapi.ForwardResponse, error)
	// forwardStream runs a relayed streaming operation of the data transfer (only ever called on the leader).
	forwardStream func(ctx context.Context, peer string, req internalapi.ForwardRequest, body io.Reader, w http.ResponseWriter) error
	// gather answers a cluster-wide read for a server of the cluster.
	gather func(ctx context.Context, peer string, req internalapi.ForwardRequest) (internalapi.ForwardResponse, error)
	// keys gives the verifier of a role, against which the identity of a forwarded
	// or gathered request is proven (nil: such requests are refused).
	keys fwdproof.KeySource
	// signer signs the assertions of gather calls with this server's certificate key
	// (only the leader's is ever used).
	signer *fwdproof.Signer
	// receiver answers the membership calls.
	receiver *membership.Receiver
	// members is the membership manager (nil without an internal API).
	members *membership.Manager
	// ops records the tasks of instance operations (nil: none); lastLeader is
	// the leader known last, used while this server's instance is stopped.
	ops        *ops.Ops
	lastLeader *leaderMemory
	// proof corrects the leader of the catalog by what the leases of the map group prove (nil without the lease manager).
	proof *leaderProof
	// calls dispatches the internal calls of the features of high availability.
	calls *callTable
	// refreshPeers asks for a pass of the refresh of the peer addresses (nil: the
	// route is not served). It never blocks.
	refreshPeers func()
	// upgradeReceive stores a release file that the leader sends (nil without the upgrade).
	upgradeReceive func(ctx context.Context, peer string, f internalapi.UpgradeFrame, body io.Reader) (any, error)
	// fault is the fault-injection hook of the tests (nil in production).
	fault *fault.Hook
	// fence is the memory of fenced task runs (package fence).
	fence *fence.Registry
}

// serveInternal serves the internal API with mutual TLS until ctx ends. A
// server that has no certificate of a cluster yet presents a self-signed
// bootstrap certificate, which a joining or adding server pins or records
// (design D4); only the bootstrap calls are possible then. The certificate is
// chosen at every handshake, so a server that receives its certificate does
// not restart.
func serveInternal(ctx context.Context, d internalDeps) {
	dir := d.svc.PKIDir()
	var logOnce sync.Once
	get := internalCertificate(dir, d.svc.ServerNames, d.node.State, d.svc.Resetting, func(fp string) {
		logOnce.Do(func() {
			d.log.Info("bootstrap certificate of the internal API", "sha256", pki.FormatFingerprint(fp))
		})
	})
	if d.node.State() == setup.Uninitialized {
		// Log the fingerprint at start so that the administrator can pin it.
		if _, fp, err := pki.EnsureBootstrapCert(dir, d.svc.ServerNames(), time.Now()); err == nil && !d.svc.Joining() {
			d.log.Info("internal API bootstrap certificate", "sha256", pki.FormatFingerprint(fp),
				"hint", "give this fingerprint in the header X-Kingres-Pin-Sha256 when adding or joining this server to pin it")
		}
	}
	me := d.serverHost
	instanceDown := func() bool { return d.ops != nil && d.ops.LocalInstanceDown() }
	var memberCheck *memberChecker
	if d.members != nil {
		memberCheck = newMemberChecker(me, d.leaders.Current, leaderOf(d), d.members.IsMember, d.members.AskMember)
	}
	member := func(ctx context.Context, peer string) (bool, error) {
		if memberCheck == nil {
			return false, nil
		}
		return memberCheck.Check(ctx, peer)
	}
	be := internalapi.Backend{
		// While this server's instance is stopped on purpose nothing can be read to check a
		// proof or a membership, and the pipeline behind Forward and Gather answers every
		// session operation with system_database_stopped before it does anything: the
		// checks are left to it (nothing is run for the caller either way).
		VerifyIdentity: skipWhile(instanceDown, newIdentityChecker(d.keys, me)),
		// The assertion of a gather call is checked against the certificate of the leader
		// this server knows: nothing is read from the database for it.
		VerifyAssertion: assertionChecker(d.svc, leaderOf(d), me),
		Authorize: func(_ context.Context, peer string, req internalapi.ForwardRequest) (fwdproof.Assertion, error) {
			return d.signer.Sign(req.ProofMessage(fwdproof.KindGather, peer, me))
		},
		Member:        member,
		Fault:         d.fault,
		Fence:         d.fence,
		Forward:       forwardGate(instanceDown, member, d.forward),
		ForwardStream: forwardStreamGate(instanceDown, member, d.forwardStream),
		State: func(ctx context.Context) internalapi.State {
			st := internalapi.State{ServerID: me, NodeState: string(d.node.State()), Version: d.version,
				InternalVersion: internalapi.Version, UptimeSeconds: int64(time.Since(d.started).Seconds())}
			if d.members != nil && d.node.State() == setup.Clustered {
				vctx, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				if v, err := d.members.LocalVersions(vctx); err == nil {
					st.PostgreSQL, st.Extensions = v.PostgreSQL, v.Extensions
				}
			}
			return st
		},
		// The leader is the server holding the primary of shard group 0.
		Leader:        leaderOf(d),
		CatalogLeader: catalogLeaderOf(d),
		PeerLeader:    peerLeaderOf(d),
		// the executor of the restore that this server holds the marker and the journal of (a restore with instances stopped: the catalog may not be readable)
		RestoreExecutor:        func() string { return restorestate.Executor(d.dataDir, false) },
		ClusterRestoreExecutor: func() string { return restorestate.Executor(d.dataDir, true) },
		Diagnose:               diagnoseLeader(d),
		Self:                   me,
		Gather:                 d.gather,
		Revoked:                d.svc.RevokedSerials,
		CRLNumber:              func() int64 { return pki.HeldCRLNumber(d.svc.PKIDir()) },
		Handle:                 handleCall(d),
		UpgradeReceive:         d.upgradeReceive,
		Bootstrap:              d.receiver.Bootstrap,
		Joining:                d.svc.Joining,
		// An instance held back until its group lease is won (the fence marker, or the wait marker
		// of an instance that was not running when kingresd started) cannot read the catalog: its
		// callers get 503 service_unavailable and wait, not 403 not_leader.
		Unavailable: newAvailability(d).unavailable,
		Resources: func(context.Context) (any, error) {
			return serverinfo.Resources(map[string]string{"data": filepath.Join(d.dataDir, "instances")}, nil), nil
		},
		Logs: func(context.Context, map[string]string) (any, error) {
			return serverinfo.ReadLogs(d.svc.LogDir(), &me, 1)
		},
		Metrics: func(context.Context) (any, error) {
			out := map[string]float64{}
			for s, p := range d.ring.Latest() {
				out[s.Metric+"|"+s.ServerID+"|"+s.Database] = *p.V
			}
			return out, nil
		},
		Exec: func(ctx context.Context, r internalapi.ExecRequest) (internalapi.ExecResult, error) {
			return execLocal(ctx, d.svc, r)
		},
	}
	srv := internalapi.NewHTTPServer(d.addr, internalapi.New(d.svc, be, d.log, nil), internalapi.TLSConfigFunc(get),
		slog.NewLogLogger(d.log.Handler(), slog.LevelWarn), internalapi.ResponseTimeout)
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", d.addr)
	if err != nil {
		d.log.Error("internal API: listening", "address", d.addr, "error", err)
		return
	}
	d.log.Info("internal API listening", "address", ln.Addr().String())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := srv.ServeTLS(ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			d.log.Error("internal API", "error", err)
		}
	}()
	<-ctx.Done()
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(sctx)
	wg.Wait()
}

// execStatementTimeout bounds a statement of the internal exec call. The request
// context ends when the leader disconnects, but a statement that PostgreSQL
// runs does not stop for that on every path, so the server bounds it itself
// (second review, "internal exec has no statement timeout"). It is longer than
// anything the leader runs through exec (schema and ledger work), shorter than
// forever.
const execStatementTimeout = 15 * time.Minute

// execLocal runs one statement on a local database as the service role through
// the local connection and returns at most RowLimit rows. The caller (the
// leader) is authorized by the internal API; the statement is whatever the
// leader sends and is never logged.
func execLocal(ctx context.Context, svc *cluster.Service, r internalapi.ExecRequest) (internalapi.ExecResult, error) {
	limit := r.RowLimit
	if limit == 0 {
		limit = 1000
	}
	c, err := svc.ServiceConn(ctx, r.Database)
	if err != nil {
		return internalapi.ExecResult{}, errors.New("cannot connect to the database")
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	if _, err := c.Exec(ctx, "SELECT set_config('statement_timeout', $1, false)", strconv.FormatInt(execStatementTimeout.Milliseconds(), 10)); err != nil {
		return internalapi.ExecResult{}, errors.New("cannot connect to the database")
	}
	rows, err := c.Query(ctx, r.SQL, pgx.QueryExecModeExec) // one statement only
	if err != nil {
		return internalapi.ExecResult{}, errors.New("the statement failed")
	}
	defer rows.Close()
	res := internalapi.ExecResult{Columns: []string{}, Rows: [][]any{}}
	for _, fd := range rows.FieldDescriptions() {
		res.Columns = append(res.Columns, fd.Name)
	}
	total := 0
	for rows.Next() && len(res.Rows) < limit {
		// The size of a result is bounded (CP-04): 1 MiB per value, 16 MiB in all.
		for _, raw := range rows.RawValues() {
			total += len(raw) + 8
			if len(raw) > 1<<20 || total > 16<<20 {
				return res, errors.New("the result is too large")
			}
		}
		v, err := rows.Values()
		if err != nil {
			return res, errors.New("the statement failed")
		}
		res.Rows = append(res.Rows, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, errors.New("the statement failed")
	}
	res.Tag = rows.CommandTag().String()
	return res, nil
}

// runEngineOnLeader runs the task engine on the manager leader only: tasks are
// rows of the leader's system database, and a follower's copy holds none. A
// leader that stops being the leader finishes the step in hand (its lease
// protects the row) and then stops claiming. The leader also sweeps abandoned
// pending servers at start and then hourly. One task runs at a time on each of two loops, the HA tasks apart (see runEngineLoop; a step that has to wait for the work of another task returns task.Later, so that the loop is free).
func runEngineOnLeader(ctx context.Context, eng *task.Engine, leaders *leader.Resolver, self string, members *membership.Manager, log *slog.Logger) {
	isLeader := func(ctx context.Context) bool {
		lctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		id, err := leaders.Get(lctx)
		return err == nil && id == self
	}
	var lastSweep time.Time
	sweep := func() {
		if members != nil && time.Since(lastSweep) > time.Hour {
			members.SweepAbandoned(ctx)
			lastSweep = time.Now()
		}
	}
	runEngineLoop(ctx, eng, isLeader, sweep, 2*time.Second, log)
}

// runEngineLoop is the polling of the engine: two loops, because the tasks that a failover needs must not wait for the long task that the other loop is
// running (a standby rebuild of ten minutes, a rebalance move of thirty, an import of hours). Only the orphans (a task whose holder is gone, a pending task that was
// behind the gate, a resumed one) are claimed by polling; a task that a request starts runs in its own goroutine (RunNow). With one loop, an orphaned server.failover
// waited behind whatever task that loop ran, and its group had no failover meanwhile (the leader skips a group that has a failover task).
//
// The HA loop claims only the kinds of failover.HACriticalKinds, the normal loop every other kind; each runs one task at a time, as before. Both claim by the same
// lease, epoch, guard and gate rules (Engine.RunOnceKinds). Running a failover task next to a normal one is not new: RunNow does it for every failover that is started
// by a request or by the automatic failover. onTick (the hourly sweep of abandoned pending servers) belongs to the normal loop only.
func runEngineLoop(ctx context.Context, eng *task.Engine, isLeader func(context.Context) bool, onTick func(), idle time.Duration, log *slog.Logger) {
	runEngineLoops(ctx, eng, failover.HACriticalKinds, isLeader, onTick, idle, log)
}

// runEngineLoops runs the loop of the kinds in ha and the loop of all the other kinds, and returns when both have stopped.
func runEngineLoops(ctx context.Context, eng *task.Engine, ha []string, isLeader func(context.Context) bool, onTick func(), idle time.Duration, log *slog.Logger) {
	if !eng.CanClaimByKind() {
		// A store that cannot claim by kind: the single loop of every kind, as before the HA loop. Said once, not at every poll.
		log.Warn("the task store cannot claim by kind; one polling loop serves every task, so an orphaned failover may wait for a long task")
		runKindLoop(ctx, eng, task.KindFilter{}, "the task engine", isLeader, onTick, idle, log)
		return
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		runKindLoop(ctx, eng, task.KindFilter{Kinds: ha}, "the task engine (HA tasks)", isLeader, nil, idle, log)
	}()
	runKindLoop(ctx, eng, task.KindFilter{Kinds: ha, Exclude: true}, "the task engine", isLeader, onTick, idle, log)
	wg.Wait()
}

// runKindLoop is one polling loop: while isLeader says so it calls onTick and claims and runs one task that the filter lets through, and it sleeps idle when there is none.
func runKindLoop(ctx context.Context, eng *task.Engine, f task.KindFilter, name string, isLeader func(context.Context) bool, onTick func(), idle time.Duration, log *slog.Logger) {
	for ctx.Err() == nil {
		if isLeader(ctx) {
			if onTick != nil {
				onTick()
			}
			if ran, rerr := eng.RunOnceKinds(ctx, f); rerr != nil && ctx.Err() == nil {
				log.Error(name, "error", rerr)
			} else if ran {
				continue
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(idle):
		}
	}
}

// leaderOf is the leader the internal API authorizes with and names to a member that asks: the one of catalogLeaderOf, unless the leases of the
// map group prove another one (leaderProof).
func leaderOf(d internalDeps) func() string {
	catalog := catalogLeaderOf(d)
	return func() string {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return d.proof.over(ctx, catalog())
	}
}

// catalogLeaderOf is the leader as this server's copy of the catalog names it, and while this server's instance is stopped on purpose (the
// catalog cannot be read) the last one known.
func catalogLeaderOf(d internalDeps) func() string {
	return func() string {
		if id := d.leaders.Current(); id != "" {
			d.lastLeader.set(id)
			return id
		}
		if d.ops != nil && d.ops.LocalInstanceDown() {
			return d.lastLeader.get()
		}
		if d.fault.FailoverInjection("leader:forget") == "forget" {
			// A test: the server has forgotten the leader it last verified, as it does once remembered (60 s) has passed since its instance stopped.
			return ""
		}
		return d.lastLeader.recent()
	}
}

// diagnoseLeader describes this server's view of the leader for the log line of a not_leader refusal (internalapi.Backend.Diagnose): the
// leader remembered and its age, whether the instance was stopped on purpose, and whether it waits for its group lease. It reads no catalog.
func diagnoseLeader(d internalDeps) func() string {
	return func() string {
		down := d.ops != nil && d.ops.LocalInstanceDown()
		waiting := lease.Waiting(filepath.Join(d.dataDir, leaseDirName), d.svc.SystemInstance().Role.Group)
		return fmt.Sprintf("last_leader=%s instance_down=%t lease_waiting=%t", d.lastLeader.describe(), down, waiting)
	}
}

// handleCall routes the task calls of instance operations to the task code and
// everything else to the membership receiver.
func handleCall(d internalDeps) func(ctx context.Context, key, peer string, body []byte) (any, error) {
	return func(ctx context.Context, key, peer string, body []byte) (any, error) {
		if d.calls != nil {
			if res, ok, err := d.calls.handle(ctx, key, peer, body); ok {
				return res, err
			}
		}
		if key == "POST /peers/refresh" && d.refreshPeers != nil {
			d.refreshPeers()
			return wire.Empty{}, nil
		}
		switch key {
		case "POST /task/record", "POST /task/settle", "POST /task/reserve":
			if d.ops == nil {
				return nil, &internalapi.CallError{Status: http.StatusNotImplemented, Code: "not_available", Message: "This server cannot record tasks."}
			}
			return d.ops.HandleTaskCall(ctx, key, peer, body)
		}
		return d.receiver.Handle(ctx, key, peer, body)
	}
}

// runVersionCheck compares the versions of the servers every interval while this
// server is the manager leader (alert versionMismatch).
func runVersionCheck(ctx context.Context, members *membership.Manager, leaders *leader.Resolver, self string, every time.Duration, log *slog.Logger) {
	refreshed := false
	for ctx.Err() == nil {
		lctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		id, err := leaders.Get(lctx)
		cancel()
		if err == nil && id == self {
			if !refreshed {
				members.RefreshDirectory(ctx)
				refreshed = true
			}
			cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			if err := members.CheckVersions(cctx); err != nil && ctx.Err() == nil {
				log.Warn("checking the versions of the servers", "error", err)
			}
			cancel()
		}
		select {
		case <-ctx.Done():
		case <-time.After(every):
		}
	}
}

// assertionChecker returns the check of the assertion that comes with a gather
// call: the caller (the server named by its certificate) is the asking server.
func assertionChecker(certs fwdproof.PeerVerifier, leader func() string, self string) func(context.Context, string, internalapi.ForwardRequest) error {
	v := &fwdproof.AssertionVerifier{Certs: certs, Leader: leader}
	return func(ctx context.Context, peer string, req internalapi.ForwardRequest) error {
		if req.Assertion == nil {
			return fwdproof.ErrInvalid
		}
		return v.Check(ctx, req.ProofMessage(fwdproof.KindGather, peer, self), *req.Assertion)
	}
}

// skipWhile returns check for the forwarded operations, except that it accepts
// them while skip reports true. Only the kind forward is skipped: the leader
// must never sign a gather assertion for a proof it could not check.
func skipWhile(skip func() bool, check func(context.Context, fwdproof.Kind, string, internalapi.ForwardRequest) error) func(context.Context, fwdproof.Kind, string, internalapi.ForwardRequest) error {
	return func(ctx context.Context, kind fwdproof.Kind, peer string, req internalapi.ForwardRequest) error {
		if (kind == fwdproof.KindForward || kind == fwdproof.KindForwardStream) && skip() {
			return nil
		}
		return check(ctx, kind, peer, req)
	}
}

// forwardGate wraps the forward call: the forwarding server must be a member of the
// cluster (a server that holds a certificate but was not admitted yet may not
// forward), except while the local instance is stopped, when the pipeline answers
// system_database_stopped and runs nothing.
func forwardGate(instanceDown func() bool, member func(context.Context, string) (bool, error),
	next func(context.Context, string, internalapi.ForwardRequest) (internalapi.ForwardResponse, error),
) func(context.Context, string, internalapi.ForwardRequest) (internalapi.ForwardResponse, error) {
	return func(ctx context.Context, peer string, req internalapi.ForwardRequest) (internalapi.ForwardResponse, error) {
		if !instanceDown() {
			ok, err := member(ctx, peer)
			if err != nil {
				return internalapi.ForwardResponse{}, fmt.Errorf("checking whether %q is a member: %w", peer, err)
			}
			if !ok {
				return internalapi.ForwardResponse{}, fmt.Errorf("%q is not a member of the cluster", peer)
			}
		}
		return next(ctx, peer, req)
	}
}

// forwardStreamGate is forwardGate for the streaming relay: the calling server must be a member of the cluster, except while the local
// instance is stopped (the pipeline then answers system_database_stopped and runs nothing).
func forwardStreamGate(instanceDown func() bool, member func(context.Context, string) (bool, error),
	next func(context.Context, string, internalapi.ForwardRequest, io.Reader, http.ResponseWriter) error,
) func(context.Context, string, internalapi.ForwardRequest, io.Reader, http.ResponseWriter) error {
	if next == nil {
		return nil
	}
	return func(ctx context.Context, peer string, req internalapi.ForwardRequest, body io.Reader, w http.ResponseWriter) error {
		if !instanceDown() {
			ok, err := member(ctx, peer)
			if err != nil {
				return fmt.Errorf("checking whether %q is a member: %w", peer, err)
			}
			if !ok {
				return fmt.Errorf("%q is not a member of the cluster", peer)
			}
		}
		return next(ctx, peer, req, body, w)
	}
}

// newIdentityChecker returns the check of the proof that comes with a forwarded
// or gathered request. Without a key source nothing can be proven and every
// such request is refused.
func newIdentityChecker(keys fwdproof.KeySource, self string) func(context.Context, fwdproof.Kind, string, internalapi.ForwardRequest) error {
	if keys == nil {
		return func(context.Context, fwdproof.Kind, string, internalapi.ForwardRequest) error {
			return fwdproof.ErrInvalid
		}
	}
	c := fwdproof.NewChecker(keys, 0, nil)
	return func(ctx context.Context, kind fwdproof.Kind, peer string, req internalapi.ForwardRequest) error {
		if req.Proof == nil {
			return fwdproof.ErrInvalid
		}
		return c.Check(ctx, req.ProofMessage(kind, peer, self), *req.Proof)
	}
}

// internalCertificate chooses the certificate of a handshake of the internal API: the cluster
// certificate once the server has one, before that (an uninitialized server) the bootstrap
// certificate, which a joining or adding server pins or records. A server that is a member and has no
// certificate presents nothing: it must not offer a certificate that nobody can pin. The exception is
// a server that is resetting itself: it has deleted its certificates and is about to say so in its
// state; for that moment it already presents the bootstrap certificate, so that a call of the leader
// that arrives in between meets "not a member of this cluster" and not a handshake failure that it
// would treat as a server that cannot be reached.
func internalCertificate(dir string, names func() pki.Names, state func() setup.State, resetting func() bool,
	onBootstrap func(fingerprint string)) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		if pair, err := tls.LoadX509KeyPair(filepath.Join(dir, cluster.ServerCertFile), filepath.Join(dir, cluster.ServerKeyFile)); err == nil {
			return &pair, nil
		}
		if state() != setup.Uninitialized && !resetting() {
			return nil, errors.New("no server certificate")
		}
		pair, fp, err := pki.EnsureBootstrapCert(dir, names(), time.Now())
		if err != nil {
			return nil, err
		}
		onBootstrap(fp)
		return &pair, nil
	}
}
