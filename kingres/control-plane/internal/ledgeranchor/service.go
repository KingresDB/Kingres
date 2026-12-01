// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgeranchor

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

// Timings of the jobs and of a call.
const (
	// Tick is how often the enqueue job and the monitor look at the clock; the interval of anchoring is a setting
	// that the console changes, so the job is woken often and decides for itself.
	Tick = 10 * time.Second
	// SubmitEvery and UpgradeEvery are the periods of the jobs of design 6.7.
	SubmitEvery  = 30 * time.Second
	UpgradeEvery = 60 * time.Second
	// SubmitTimeout bounds one call of Submit, Resume or Upgrade (the library bounds its own steps too).
	SubmitTimeout = 90 * time.Second
	// UpgradeTimeout is the bound of one Upgrade (correction 90: a few minutes of its own).
	UpgradeTimeout = 5 * time.Minute
	// TestTimeout is the limit of the Test button (6.8).
	TestTimeout = 30 * time.Second
	// BatchSize is the most records one pass of a job takes.
	BatchSize = 100
	// MaxParallelTargets is how many targets one pass works on at the same time: a target that hangs for its
	// timeout holds one place, not the pass.
	MaxParallelTargets = 8
	// PassWait is the longest a pass of the submit or upgrade job waits for its workers: a target that takes longer keeps its worker and the
	// pass returns (P7A-04), so that one calendar or bucket that hangs does not hold the others.
	PassWait = 20 * time.Second
	// CredentialsEvery is the period of the job that brings the credentials files of the holders to the state of the targets (P7A-03).
	CredentialsEvery = 60 * time.Second
)

// OpenAlert is an open alert of one of the kinds of this package.
type OpenAlert struct {
	Kind, Subject, Severity string
}

// Config configures a Service.
type Config struct {
	Store Store
	Creds *CredStore
	// Term returns the term of the scheduler on this server, false when it holds none (a follower never works).
	Term func() (scheduler.Term, bool)
	// Clock is the clock of this server (default time.Now).
	Clock func() time.Time
	Log   *slog.Logger
	// Alert raises (raise true) or clears an alert of the table kingres_cp.alert; OpenAlerts lists the open alerts of
	// the kinds of this package. Without them no alert is raised.
	Alert      func(ctx context.Context, kind, severity, subject, message string, raise bool)
	OpenAlerts func(ctx context.Context) ([]OpenAlert, error)
	// Databases lists the databases that have ledger tables.
	Databases func(ctx context.Context) ([]string, error)
	// DatabaseExists tells whether a database exists (404 otherwise).
	DatabaseExists func(ctx context.Context, db string) (bool, error)
	// Distribute hands the credentials file of a target to the other servers that may become the leader, and
	// Undistribute takes it away; both are best effort and their errors are logged (correction 181).
	Distribute   func(ctx context.Context, id int64, kind string, file []byte) error
	Undistribute func(ctx context.Context, id int64) error
	// Fetch asks the other holders for the credentials file of a target that this server has none of (a server that became the leader
	// without it, a host restored without its key directory) and returns the first one it gets, ErrNoCredentials when no holder has it.
	// Holders asks every other holder which files it has and returns, for the targets in ids, the holders that lack the file, and the files
	// that a holder has for a target that no longer exists. Both are what the job "ledger.anchor.credentials" uses (P7A-03); without them
	// that job only looks at this server.
	Fetch   func(ctx context.Context, id int64) ([]byte, error)
	Holders func(ctx context.Context, ids []int64) (HolderReport, error)
	// FetchFrom asks one named holder for its file of a target (P7F-01: the holder that says its file is newer than the one of this server).
	FetchFrom func(ctx context.Context, host string, id int64) ([]byte, error)
	// PassWait replaces the constant of that name (tests).
	PassWait time.Duration
	// Limits bound the retries of a record (the settings anchor.maxRetryAttempts and anchor.maxRetryAgeHours of the
	// wiring; zero fields mean the defaults of the library).
	Limits anchor.Limits
	// Rand returns a uniform value in [0,1) (the jitter of the backoff).
	Rand func() float64
	// Resolve and Dial replace the lookup and the connection of the egress rule (tests).
	Resolve func(context.Context, string) ([]netip.Addr, error)
	Dial    func(ctx context.Context, network, addr string) (net.Conn, error)
	// Roots replaces the roots of the system for a store that names no CA bundle (tests).
	Roots func() (*x509.CertPool, error)
	// SubmitTimeout and UpgradeTimeout replace the bounds of one call (tests; zero means the constants).
	SubmitTimeout, UpgradeTimeout time.Duration
	// Hook is called at named points of a job ("after-begin", "before-apply", ...); an error it returns ends the
	// step as a crash would (tests of the crash points).
	Hook func(point string) error
}

// Service is the anchoring of the aggregate checkpoints on this server.
type Service struct {
	cfg Config
	log *slog.Logger

	mu          sync.Mutex
	lastEnqueue time.Time
	inflight    map[int64]bool
	dutyLogged  map[int64]time.Time
	exporters   map[string]exporter
	// working has the workers of a pass that have not ended (one for a set of records and a target); sem bounds the workers; fatal is the
	// error that ends the term, found by a worker that ended after its pass did.
	working map[[2]int64]bool
	sem     chan struct{}
	fatal   error
	// fatalTerm is the term of the worker that found the error in fatal: another term never returns it (P7R-03).
	fatalTerm scheduler.Term
	// credProblems are the targets whose credentials this server or a holder lacks, by target id (see credsync.go).
	credProblems map[int64]CredProblem
	// credGate is when each target was last checked against the holders in each term (see ensureCurrent).
	credGate map[credGateKey]time.Time
	// credNotice is the alert of a file that was replaced by the newer file of a holder, by target (see noteReplaced).
	credNotice map[int64]credNote
	// rotLocks serialize the changes of the credentials of one target (see lockRotation).
	rotLocks map[int64]*sync.Mutex
	// credStaleSince is when the newer file of a target first could not be taken (see staleFailure).
	credStaleSince map[int64]time.Time
	// check holds the inputs of CheckAnchors (check.go).
	check CheckSources
}

// New builds a Service.
func New(cfg Config) (*Service, error) {
	if cfg.Store == nil || cfg.Creds == nil || cfg.Term == nil {
		return nil, errors.New("ledgeranchor: Store, Creds and Term are required")
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.Rand == nil {
		cfg.Rand = rand.Float64
	}
	if cfg.Roots == nil {
		cfg.Roots = SystemRoots
	}
	log := cfg.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := &Service{cfg: cfg, log: log, inflight: map[int64]bool{}, exporters: map[string]exporter{},
		working: map[[2]int64]bool{}, sem: make(chan struct{}, MaxParallelTargets), credProblems: map[int64]CredProblem{}, credGate: map[credGateKey]time.Time{}, credStaleSince: map[int64]time.Time{}, credNotice: map[int64]credNote{}}
	warnHeaderTable(log, cfg.Clock())
	for _, k := range kinds {
		for f, fn := range k.Exports {
			s.exporters[f] = exporter{kind: k.Name, fn: fn}
		}
	}
	return s, nil
}

// Jobs returns the jobs of anchoring for the scheduler (design 6.7): enqueue, submit, upgrade and the monitor of
// the alerts of 6.9.
func (s *Service) Jobs() []scheduler.Job {
	return []scheduler.Job{
		{Name: "ledger.anchor.enqueue", Every: Tick, Run: s.jobEnqueue},
		{Name: "ledger.anchor.submit", Every: SubmitEvery, Jitter: 0.1, Run: s.jobSubmit},
		{Name: "ledger.anchor.upgrade", Every: UpgradeEvery, Jitter: 0.1, Run: s.jobUpgrade},
		{Name: "ledger.anchor.monitor", Every: Tick, Run: s.jobMonitor},
		{Name: "ledger.anchor.credentials", Every: CredentialsEvery, Run: s.jobCredentials},
	}
}

func (s *Service) now() time.Time { return s.cfg.Clock().UTC() }

func (s *Service) hook(point string) error {
	if s.cfg.Hook != nil {
		return s.cfg.Hook(point)
	}
	return nil
}

// term is the term this server holds, or the problem that an operation answers when it holds none.
func (s *Service) term() (scheduler.Term, error) {
	t, ok := s.cfg.Term()
	if !ok {
		return 0, problem.New(problem.ServiceUnavailable, "This server holds no term as the manager leader now; try again.").WithRetryAfter(5)
	}
	return t, nil
}

// claim takes the right to work on one record in this process (one Upgrade at a time per record, duty 4).
func (s *Service) claim(id int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight[id] {
		return false
	}
	s.inflight[id] = true
	return true
}

func (s *Service) release(id int64) {
	s.mu.Lock()
	delete(s.inflight, id)
	s.mu.Unlock()
}

// Built is a target made from its row: the library's target and what goes with it.
type Built struct {
	Target anchor.Target
	Kind   *Kind
	Red    anchor.Redactor
	Info   Info
	Config []byte
}

// build makes the target of a row: the configuration normalised again, the credentials read (the file of the
// target, or the operator's credentialsPath), the egress rule, the CA bundle and the client. The error is a text
// for the operator and holds no credential.
func (s *Service) build(row TargetRow) (*Built, error) {
	k, err := kindOf(row.Kind)
	if err != nil {
		return nil, err
	}
	cfg, credPath, err := splitConfig(row.Config)
	if err != nil {
		return nil, err
	}
	norm, info, err := k.Normalize(cfg)
	if err != nil {
		return nil, err
	}
	var creds Creds
	switch {
	case credPath != "":
		creds, err = ReadCredentialsFile(credPath, k.Name)
		if err != nil {
			return nil, fmt.Errorf("the credentials file named by credentialsPath cannot be used: %s", credFileProblem(err))
		}
	case row.CredentialsSet:
		creds, err = s.cfg.Creds.Get(row.ID, k.Name)
		switch {
		case errors.Is(err, ErrNoCredentials):
			return nil, noCredsError{}
		case err != nil:
			return nil, errors.New("the credentials file of the target cannot be opened with the passphrase file of this server")
		}
	}
	eg, err := NewEgress(info.URLs)
	if err != nil {
		return nil, err
	}
	if s.cfg.Resolve != nil {
		eg.Resolve = func(ctx context.Context, h string) ([]netip.Addr, error) { return s.cfg.Resolve(ctx, h) }
	}
	if s.cfg.Dial != nil {
		eg.Dial = func(ctx context.Context, n, a string) (net.Conn, error) { return s.cfg.Dial(ctx, n, a) }
	}
	var roots *x509.CertPool
	var capem []byte
	if info.CABundle != "" {
		if capem, err = ReadBundle(info.CABundle); err != nil {
			return nil, err
		}
		if k.CheckBundle != nil {
			if err := k.CheckBundle(capem); err != nil {
				return nil, err
			}
		}
	} else if k.CARequired {
		return nil, errors.New("a CA bundle is required")
	}
	if info.CABundle != "" && !info.TLSSystemRoots {
		if roots, err = LoadPool(info.CABundle); err != nil {
			return nil, err
		}
	} else if roots, err = s.cfg.Roots(); err != nil {
		return nil, errors.New("the system roots cannot be read: name a CA bundle (caBundlePath)")
	}
	hc := eg.Client(roots)
	t, err := k.Build(BuildEnv{Config: norm, Info: info, Creds: creds, Egress: eg, Client: hc, Clock: anchor.Clock(s.now), TargetID: row.ID, CAPEM: capem})
	if err != nil {
		return nil, redactErr(err, creds)
	}
	return &Built{Target: t, Kind: k, Red: anchor.NewRedactor(creds.Secrets()...), Info: info, Config: norm}, nil
}

// noCredsError is the build error of a target whose credentials file this server lacks.
type noCredsError struct{}

func (noCredsError) Error() string {
	return "this server has no credentials file for the target (it is not a holder, or the key directory was restored without it, and no other holder could give it): enter the credentials again"
}

func isNoCredentials(err error) bool {
	var n noCredsError
	return errors.As(err, &n)
}

// redactErr is err as a text with every credential value removed.
func redactErr(err error, creds Creds) error {
	return errors.New(anchor.NewRedactor(creds.Secrets()...).Clean(err.Error(), 400))
}

// exporter writes the file of a format of a kind from a record.
type exporter struct {
	kind string
	fn   func(Row) ([]byte, error)
}

func (s *Service) timeout(set, def time.Duration) time.Duration {
	if set > 0 {
		return set
	}
	return def
}

// credsUnreachedError is the build error of a target whose credentials file this server lacks, when the holders that might have it could
// not all be asked (P7R-08). Unlike noCredsError it is not final.
type credsUnreachedError struct{ notInstalled bool }

func (e credsUnreachedError) Error() string {
	if e.notInstalled {
		return "a holder gave the credentials file of the target and this server could not write it (the disk or the key directory): it is tried again"
	}
	return "this server has no credentials file for the target, and not every other holder could be asked for it: it is asked again"
}

func isCredsUnreached(err error) bool {
	var n credsUnreachedError
	return errors.As(err, &n)
}

// credsStaleError is the build error of a target whose credentials file on this server is known to be older than a holder's, when the newer
// one could not be taken (P7F-01). It is not final: the records wait and the check is made again.
type credsStaleError struct {
	cause error
	// final: the waiting is over (a file that does not open here, or a failure that lasted CredStaleLimit): the records fail for good
	final bool
}

func (e credsStaleError) Error() string {
	return "a holder has newer credentials for the target than this server and they could not be taken from it: the records wait (" + e.cause.Error() + ")"
}

func isCredsStale(err error) bool {
	var n credsStaleError
	return errors.As(err, &n)
}
