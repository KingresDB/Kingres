// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgernotary

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerround"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/verifier/notaryproof"
)

// Timings.
const (
	// Every is how often the job looks at the notary.
	Every = 30 * time.Second
	// CallTimeout bounds one call that waits for a block (a submission is answered when it is in a block).
	CallTimeout = 60 * time.Second
	// ProofWait is how long a fresh submission waits for its proof (the proof exists one block after the registration).
	ProofWait = 20 * time.Second
	// ProofRefresh is how old the stored proof of an unchanged head may get before a newer one is fetched: the age that a verifier judges is the age
	// of the block of the proof (max_notary_age of its trust file), so a log that does not grow still needs fresh proofs.
	ProofRefresh = 10 * time.Minute
	// StallAfter is how long the notary may be unreachable, catching up or without a new block before the alert ledgerNotaryStalled.
	StallAfter = 5 * time.Minute
	// RefusedAfter is how long a log may go without being taken before the alert ledgerNotaryRefused.
	RefusedAfter = 10 * time.Minute
	// BackoffMax is the longest wait before a log whose submission was refused is submitted again.
	BackoffMax = 10 * time.Minute
)

// Alert kinds of this package (contract 0.51.0).
const (
	AlertStalled      = "ledgerNotaryStalled"
	AlertEquivocation = "ledgerNotaryEquivocation"
	AlertRefused      = "ledgerNotaryRefused"
)

// Kinds lists the alert kinds of this package.
var Kinds = []string{AlertStalled, AlertEquivocation, AlertRefused}

// Phases of one log at the notary.
const (
	PhaseCurrent       = "current"
	PhaseBehind        = "behind"
	PhaseNotRegistered = "notRegistered"
	PhaseAhead         = "ahead"
	PhaseDiverged      = "diverged"
	PhaseEquivocating  = "equivocating"
	PhaseClosed        = "closed"
)

// Statement is the sentence the console shows next to the notary: what it proves and what it does not (design 18, 23).
const Statement = "The notary is a network of validators that agrees on one ordered record of the signed checkpoints of ledger logs, so that a history that was " +
	"rewritten, restored from an old backup or shown differently to different people is refused and the refusal is recorded. Validators run by the operator of " +
	"this cluster or by the project are one trust domain with the operator: they show that the mechanism works under faulty and conflicting participants, and " +
	"they do not protect against that operator. Only validators of other organisations, more than two thirds of them honest, give an auditor that protection."

// OpenAlert is an open alert of one of the kinds of this package.
type OpenAlert struct{ Kind, Subject, Severity string }

// Config configures a Service.
type Config struct {
	Store Store
	// Pub is the store of the logs and checkpoints (the publication).
	Pub ledgerpub.Store
	// Client returns the client of the notary node of this server, nil when none is configured.
	Client func() *Client
	// Supervisor is the process kept running on this server, nil when this server does not run a validator.
	Supervisor *Supervisor
	// Term returns the term of the scheduler on this server, false when it holds none (a follower never works).
	Term  func() (scheduler.Term, bool)
	Clock func() time.Time
	Log   *slog.Logger
	// Alert raises (raise true) or clears an alert; OpenAlerts lists the open alerts of the kinds of this package. Without them no alert is raised.
	Alert      func(ctx context.Context, kind, severity, subject, message string, raise bool)
	OpenAlerts func(ctx context.Context) ([]OpenAlert, error)
	// Interval replaces Every (tests).
	Interval time.Duration
}

// LogState is what the leader knows of one aggregate log at the notary.
type LogState struct {
	LogID          int64
	Database       string
	Origin         string
	Size           int64
	RegisteredSize int64
	Phase          string
	LastSubmitAt   *time.Time
	LastError      string
	ProofSize      int64
	ProofAt        *time.Time
	// since is when the log first had a problem that is not resolved (the grace of the refused alert); zero when it has none.
	since time.Time
}

// Status is what the leader knows of the notary.
type Status struct {
	Configured    bool
	Enabled       bool
	Node          *NodeStatus
	NodeError     string
	NodeCheckedAt *time.Time
	// Down is how long the notary has been unreachable, catching up or without a new block; zero when it is fine.
	Down       time.Duration
	Supervisor *SupervisorStatus
	Logs       []LogState
}

// Service is the submitter of the aggregate checkpoints on this server.
type Service struct {
	cfg Config
	log *slog.Logger

	mu       sync.Mutex
	status   Status
	downFrom time.Time
	lastH    int64
	backoff  map[int64]backoffState
	logs     map[int64]*LogState
	// verified says that the last pass read the notary and judged every log; only then may an alert of a disagreement or of a refusal be cleared (a pass on a
	// new leader, or against a notary that could not be reached, has seen nothing and must not close what an earlier leader raised).
	verified bool
	// keptWarned says that the log line about a kept disagreement alert was written for this stretch of time without a notary to read.
	keptWarned bool
}

type backoffState struct {
	fails int
	until time.Time
}

// New builds a Service.
func New(cfg Config) (*Service, error) {
	if cfg.Store == nil || cfg.Pub == nil || cfg.Term == nil || cfg.Client == nil {
		return nil, errors.New("ledgernotary: Store, Pub, Client and Term are required")
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.Interval <= 0 {
		cfg.Interval = Every
	}
	log := cfg.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Service{cfg: cfg, log: log, backoff: map[int64]backoffState{}, logs: map[int64]*LogState{}}, nil
}

// Jobs returns the job of the notary for the scheduler.
func (s *Service) Jobs() []scheduler.Job {
	return []scheduler.Job{{Name: "ledger.notary", Every: s.cfg.Interval, Jitter: 0.1, Run: s.jobPass}}
}

func (s *Service) now() time.Time { return s.cfg.Clock().UTC() }

// logWork is an aggregate log with its newest checkpoint.
type logWork struct {
	log ledgerpub.LogRow
	cp  ledgerpub.Checkpoint
}

// aggregates lists the active aggregate logs that have a checkpoint and are not frozen by an epoch start (a frozen log submits nothing).
func (s *Service) aggregates(ctx context.Context) ([]logWork, error) {
	logs, err := s.cfg.Pub.Logs(ctx)
	if err != nil {
		return nil, err
	}
	var out []logWork
	for _, l := range logs {
		if l.Kind != ledgerpub.KindAggregate || l.State != ledgerpub.StateActive || ledgerround.Frozen(l) {
			continue
		}
		cp, err := s.cfg.Pub.LatestCheckpoint(ctx, l.ID)
		if errors.Is(err, ledgerpub.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, logWork{log: l, cp: cp})
	}
	return out, nil
}

// jobPass is one pass of ledger.notary: with the switch on and a notary configured on this server, the status of the node is read, every aggregate
// log is brought to the head the notary holds (a submission with a consistency proof) and its proof is kept fresh, and the alerts are made to match.
func (s *Service) jobPass(ctx context.Context, term scheduler.Term) error {
	on, err := s.cfg.Store.Enabled(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.status.Enabled = on
	s.verified = false
	s.mu.Unlock()
	cl := s.cfg.Client()
	if !on || cl == nil {
		s.mu.Lock()
		s.status.Configured = cl != nil
		s.status.Node, s.status.NodeError, s.status.Down, s.downFrom = nil, "", 0, time.Time{}
		s.status.Logs, s.logs = nil, map[int64]*LogState{}
		s.verified = true // nothing is asked, so nothing is held against anybody
		s.mu.Unlock()
		return s.reconcileAlerts(ctx)
	}
	s.mu.Lock()
	s.status.Configured = true
	s.mu.Unlock()
	healthy := s.checkNode(ctx, cl)
	if healthy {
		if err := s.serveLogs(ctx, term, cl); err != nil {
			if errors.Is(err, scheduler.ErrDeposed) {
				return err
			}
			s.log.Warn("the notary pass failed", "error", err.Error())
		} else {
			s.mu.Lock()
			s.verified = true
			s.mu.Unlock()
		}
	}
	return s.reconcileAlerts(ctx)
}

// checkNode reads the status of the node and keeps the time since which it is not fine.
func (s *Service) checkNode(ctx context.Context, cl *Client) bool {
	cctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	st, err := cl.Status(cctx)
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.NodeCheckedAt = &now
	bad := ""
	switch {
	case err != nil:
		bad = err.Error()
		s.status.Node = nil
	default:
		s.status.Node = &st
		if st.CatchingUp {
			bad = "the validator is catching up"
		} else if s.lastH != 0 && st.Height == s.lastH {
			// the notary makes a block each second or so: the same height as half a minute ago is a halt
			bad = "no new block since the last check"
		}
		if st.Height != s.lastH {
			s.lastH = st.Height
		}
	}
	s.status.NodeError = clip(bad, 300)
	if bad == "" {
		s.downFrom, s.status.Down = time.Time{}, 0
		return true
	}
	if s.downFrom.IsZero() {
		s.downFrom = now
	}
	s.status.Down = now.Sub(s.downFrom)
	return err == nil && !st.CatchingUp
}

func (s *Service) serveLogs(ctx context.Context, term scheduler.Term, cl *Client) error {
	works, err := s.aggregates(ctx)
	if err != nil {
		return err
	}
	reg, err := cl.Logs(ctx)
	if err != nil {
		return err
	}
	byOrigin := map[string]RegisteredLog{}
	for _, r := range reg {
		byOrigin[r.Origin] = r
	}
	var outErr error
	seen := map[int64]bool{}
	// The aggregate logs that an epoch start closed are closed at the notary first, so that the successor they create is known when the active logs are
	// looked at below (choice I-9).
	kept, closedNow, err := s.closeLogs(ctx, cl, byOrigin)
	if err != nil {
		if errors.Is(err, scheduler.ErrDeposed) || ctx.Err() != nil {
			return err
		}
		outErr = err
	}
	for _, id := range kept {
		seen[id] = true
	}
	if closedNow {
		if reg, err = cl.Logs(ctx); err != nil {
			return err
		}
		byOrigin = map[string]RegisteredLog{}
		for _, r := range reg {
			byOrigin[r.Origin] = r
		}
	}
	for _, w := range works {
		seen[w.log.ID] = true
		if err := s.serveOne(ctx, term, cl, w, byOrigin); err != nil {
			if errors.Is(err, scheduler.ErrDeposed) {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			outErr = err
		}
	}
	s.mu.Lock()
	for id := range s.logs {
		if !seen[id] {
			delete(s.logs, id)
		}
	}
	list := make([]LogState, 0, len(s.logs))
	for _, l := range s.logs {
		list = append(list, *l)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Origin < list[j].Origin })
	s.status.Logs = list
	s.mu.Unlock()
	return outErr
}

func (s *Service) state(w logWork) *LogState {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.logs[w.log.ID]
	if l == nil {
		l = &LogState{LogID: w.log.ID, Database: w.log.Database, Origin: w.log.Origin}
		s.logs[w.log.ID] = l
	}
	l.Size = w.cp.Size
	return l
}

func (s *Service) setPhase(l *LogState, phase, problem string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l.Phase, l.LastError = phase, clip(problem, 300)
	if phase == PhaseCurrent || problem == "" && phase == PhaseBehind {
		l.since = time.Time{}
		return
	}
	if l.since.IsZero() {
		l.since = s.now()
	}
}

func (s *Service) due(id int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.backoff[id]
	return !ok || !s.now().Before(b.until)
}

func (s *Service) failed(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.backoff[id]
	b.fails++
	wait := s.cfg.Interval
	for i := 1; i < b.fails && wait < BackoffMax; i++ {
		wait *= 2
	}
	if wait > BackoffMax {
		wait = BackoffMax
	}
	b.until = s.now().Add(wait)
	s.backoff[id] = b
}

func (s *Service) succeeded(id int64) {
	s.mu.Lock()
	delete(s.backoff, id)
	s.mu.Unlock()
}

// serveOne brings one log to the notary.
func (s *Service) serveOne(ctx context.Context, term scheduler.Term, cl *Client, w logWork, reg map[string]RegisteredLog) error {
	l := s.state(w)
	r, ok := reg[w.log.Origin]
	if !ok {
		l.RegisteredSize = 0
		s.setPhase(l, PhaseNotRegistered, "the notary has no log with this origin: the members must register it (or have declared it as the successor of the previous epoch of this log, which the closing of that log then creates)")
		return nil
	}
	l.RegisteredSize = int64(r.Size) //nolint:gosec // bounded by the notary's tree size
	root := base64.StdEncoding.EncodeToString(w.cp.Root)
	switch {
	case r.Equivocating:
		s.setPhase(l, PhaseEquivocating, "the notary recorded two checkpoints of one size signed with the key of this log and froze it")
		return nil
	case r.Closed && (r.Size != uint64(w.cp.Size) || r.Root != root): //nolint:gosec // a stored size
		// A log the notary closed that this cluster still runs, at another head than the cluster's own: the closing did not come from this cluster's epoch
		// start, or the cluster's history is not the one that was closed. Critical, like any other disagreement (review of p8-int, M2b).
		phase := PhaseDiverged
		if r.Size > uint64(w.cp.Size) { //nolint:gosec // a stored size
			phase = PhaseAhead
		}
		s.setPhase(l, phase, fmt.Sprintf("the notary recorded the closing of this log at size %d, and this cluster still runs it at size %d with a different head: the closing is not this cluster's epoch change", r.Size, w.cp.Size))
		return nil
	case r.Closed:
		s.setPhase(l, PhaseClosed, "the notary recorded the closing of this log")
		return nil
	case l.RegisteredSize > w.cp.Size:
		s.setPhase(l, PhaseAhead, fmt.Sprintf("the notary holds a larger tree (%d) than this cluster's newest checkpoint (%d): this cluster's state may have been restored from an old backup", l.RegisteredSize, w.cp.Size))
		return nil
	case l.RegisteredSize == w.cp.Size && r.Root != root:
		s.setPhase(l, PhaseDiverged, fmt.Sprintf("the notary holds another root for size %d than this cluster's checkpoint: the histories differ", w.cp.Size))
		return nil
	case l.RegisteredSize == w.cp.Size:
		s.setPhase(l, PhaseCurrent, "")
		return s.keepProof(ctx, term, cl, w, l, false)
	}
	// the notary is behind: submit the checkpoint with the proof from the registered head
	s.setPhase(l, PhaseBehind, l.LastError)
	if !s.due(w.log.ID) {
		return nil
	}
	res, err := s.submitCheckpoint(ctx, cl, w, r.Size)
	now := s.now()
	if err != nil {
		s.failed(w.log.ID)
		s.setPhase(l, PhaseBehind, err.Error())
		return err
	}
	if !res.OK() {
		s.failed(w.log.ID)
		s.setPhase(l, PhaseBehind, fmt.Sprintf("the notary refused the checkpoint (code %d): %s", res.Code, res.Log))
		return nil
	}
	s.succeeded(w.log.ID)
	s.mu.Lock()
	l.LastSubmitAt = &now
	l.RegisteredSize = w.cp.Size
	s.mu.Unlock()
	s.setPhase(l, PhaseCurrent, "")
	return s.keepProof(ctx, term, cl, w, l, true)
}

// submitCheckpoint sends the checkpoint of w to the notary with the consistency proof from the registered size from.
func (s *Service) submitCheckpoint(ctx context.Context, cl *Client, w logWork, from uint64) (TxResult, error) {
	rd, err := ledgerlog.NewReader(ctx, s.cfg.Pub.Tiles(w.log.ID, 0), uint64(w.cp.Size)) //nolint:gosec // a stored size
	if err != nil {
		return TxResult{}, err
	}
	p, err := rd.ConsistencyProof(from)
	if err != nil {
		return TxResult{}, err
	}
	hashes := make([][32]byte, len(p))
	for i, h := range p {
		hashes[i] = [32]byte(h)
	}
	cctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	return cl.Submit(cctx, SubmitTx(from, hashes, w.cp.Note))
}

// keepProof stores the registration proof of the checkpoint: after a submission (waiting for the block that makes it available), when none is
// stored for this size, and when the stored one is older than ProofRefresh.
func (s *Service) keepProof(ctx context.Context, term scheduler.Term, cl *Client, w logWork, l *LogState, fresh bool) error {
	have, err := s.cfg.Store.Proof(ctx, w.log.ID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if err == nil {
		s.mu.Lock()
		at := have.StoredAt
		l.ProofSize, l.ProofAt = have.Size, &at
		s.mu.Unlock()
		if !fresh && have.Size == w.cp.Size && s.now().Sub(have.StoredAt) < ProofRefresh {
			return nil
		}
	}
	wait := time.Duration(0)
	if fresh {
		wait = ProofWait
	}
	cctx, cancel := context.WithTimeout(ctx, wait+30*time.Second)
	defer cancel()
	data, err := cl.Proof(cctx, w.log.Origin, uint64(w.cp.Size), wait) //nolint:gosec // a stored size
	if errors.Is(err, ErrNotYet) {
		return nil // one block later
	}
	if err != nil {
		return err
	}
	pr, err := notaryproof.Parse(data)
	if err != nil {
		return fmt.Errorf("the proof of the notary does not parse: %w", err)
	}
	if pr.Origin != w.log.Origin {
		return errors.New("the proof of the notary is for another log")
	}
	// The proof was asked for min_size = this checkpoint, but the notary answers with the registered head, which may be larger or of another history. It is
	// stored only when its entry says exactly this checkpoint (size, root, epoch) and the log is neither closed nor frozen by evidence at the notary: a
	// proof of another head must never be served beside this checkpoint. The entry is read unverified here; the auditor verifies the proof.
	claim, cerr := notaryproof.ClaimOf(pr)
	if cerr != nil {
		return fmt.Errorf("the proof of the notary has no readable entry: %w", cerr)
	}
	if claim.Size != uint64(w.cp.Size) || claim.Root != base64.StdEncoding.EncodeToString(w.cp.Root) || (w.log.Epoch > 0 && claim.Epoch != w.log.Epoch) || claim.Closed || claim.Equivocating { //nolint:gosec // a stored size
		return fmt.Errorf("the proof of the notary is not for this checkpoint (it says size %d, epoch %d, closed %v, evidence %v): it was not stored", claim.Size, claim.Epoch, claim.Closed, claim.Equivocating)
	}
	p := Proof{LogID: w.log.ID, Size: w.cp.Size, Height: pr.Header.Height, Data: data}
	if err := s.cfg.Store.PutProof(ctx, term, p); err != nil {
		return err
	}
	now := s.now()
	s.mu.Lock()
	l.ProofSize, l.ProofAt = p.Size, &now
	s.mu.Unlock()
	return nil
}

// Status returns a copy of what the leader knows of the notary.
func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.status
	st.Logs = append([]LogState(nil), s.status.Logs...)
	if s.cfg.Supervisor != nil {
		sv := s.cfg.Supervisor.Status()
		st.Supervisor = &sv
	}
	return st
}

// wanted is an alert that should be open.
type wanted struct{ Kind, Subject, Severity, Message string }

func dbSubject(db string) string { return "database:" + api.SubjectEscape(db) }

func (s *Service) wanted(open map[[2]string]string) []wanted {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.status.Enabled {
		return nil
	}
	if !s.status.Configured {
		// the switch is on and this leader has no notary node to submit to: nothing is sent and nothing would be said without this
		return []wanted{{AlertStalled, "cluster", "warning",
			"The submission to the notary is on, but this server (the manager leader) has no notary node configured (ledger-notary-api in the configuration of kingresd), so nothing is submitted."}}
	}
	var out []wanted
	if s.status.Down >= StallAfter {
		out = append(out, wanted{AlertStalled, "cluster", "warning",
			fmt.Sprintf("The notary has been unreachable, catching up or without a new block for %s (%s). New checkpoints are not recorded; the ledger keeps building and the clusters keep working.",
				s.status.Down.Round(time.Minute), s.status.NodeError)})
	}
	now := s.now()
	for _, l := range s.status.Logs {
		sub := dbSubject(l.Database)
		switch l.Phase {
		case PhaseEquivocating, PhaseDiverged, PhaseAhead:
			out = append(out, wanted{AlertEquivocation, sub, "critical",
				fmt.Sprintf("The aggregate log of database %s and the notary disagree: %s.", l.Database, l.LastError)})
		case PhaseNotRegistered, PhaseBehind, PhaseClosed:
			// an alert that is open stays while the problem stays: the grace of a new leader starts again from nothing and must not close it
			_, was := open[[2]string{AlertRefused, sub}]
			if was || (!l.since.IsZero() && now.Sub(l.since) >= RefusedAfter) {
				out = append(out, wanted{AlertRefused, sub, "warning",
					fmt.Sprintf("The notary does not take the checkpoints of the aggregate log of database %s: %s.", l.Database, l.LastError)})
			}
		}
	}
	return out
}

// noteKeptEquivocation records, once for each time the notary is off or has no node, that an open alert of a disagreement stays open (review of p8-int, M2a).
func (s *Service) noteKeptEquivocation(open []OpenAlert) {
	s.mu.Lock()
	blind := !s.status.Enabled || !s.status.Configured
	kept := 0
	for _, o := range open {
		if o.Kind == AlertEquivocation {
			kept++
		}
	}
	warn := blind && kept > 0 && !s.keptWarned
	s.keptWarned = blind && kept > 0
	s.mu.Unlock()
	if warn {
		s.log.Warn("the notary is off or has no node, and the alert of a disagreement with it stays open until a pass has read the notary", "alerts", kept)
	}
}

// mayClear says whether an open alert of this kind may be closed now. The switch off or no node configured closes everything of the notary;
// the stall closes when the node answers and is fine; a disagreement or a refusal closes only after a pass that read the notary and judged every log.
func (s *Service) mayClear(kind string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if kind == AlertEquivocation && (!s.status.Enabled || !s.status.Configured) {
		// A disagreement with the notary is not closed by switching the notary off (or by taking its node away): nothing was read, so nothing was
		// found to be fine. It stays until a pass has read the notary and judged every log (review of p8-int, M2a).
		return false
	}
	if !s.status.Enabled {
		return true
	}
	if kind == AlertStalled {
		return s.status.Configured && s.status.Node != nil && s.status.NodeError == ""
	}
	return s.status.Configured && s.verified
}

// reconcileAlerts makes the open alerts of the kinds of this package equal to the wanted ones.
func (s *Service) reconcileAlerts(ctx context.Context) error {
	if s.cfg.Alert == nil || s.cfg.OpenAlerts == nil {
		return nil
	}
	open, err := s.cfg.OpenAlerts(ctx)
	if err != nil {
		return err
	}
	have := map[[2]string]string{}
	for _, o := range open {
		have[[2]string{o.Kind, o.Subject}] = o.Severity
	}
	s.noteKeptEquivocation(open)
	want := s.wanted(have)
	wantSet := map[[2]string]bool{}
	cctx := context.WithoutCancel(ctx)
	for _, w := range want {
		k := [2]string{w.Kind, w.Subject}
		wantSet[k] = true
		if sev, ok := have[k]; !ok || sev != w.Severity {
			s.cfg.Alert(cctx, w.Kind, w.Severity, w.Subject, w.Message, true)
		}
	}
	for _, o := range open {
		if !wantSet[[2]string{o.Kind, o.Subject}] && s.mayClear(o.Kind) {
			s.cfg.Alert(cctx, o.Kind, o.Severity, o.Subject, "", false)
		}
	}
	return nil
}
