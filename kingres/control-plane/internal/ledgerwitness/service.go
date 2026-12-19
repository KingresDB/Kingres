// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerwitness

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgeranchor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerround"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

// Timings.
const (
	// Every is how often the job looks for checkpoints that a witness has not cosigned.
	Every = 30 * time.Second
	// CallTimeout bounds one request to a witness.
	CallTimeout = 20 * time.Second
	// MaxParallel is how many witnesses one pass asks at the same time.
	MaxParallel = 8
	// BackoffMax is the longest wait after a witness failed to answer.
	BackoffMax = 10 * time.Minute
	// RefusedBackoff is how long a witness that refused a checkpoint is left alone before the next try; the second refusal waits
	// RefusedBackoffSlow and every later one RefusedBackoffMax, so that a witness is not flooded with the same fork (each one is evidence it
	// keeps, once: the witness deduplicates it). The cap is low, so that a witness that was fixed or replaced is noticed within a quarter of
	// an hour (finding N12); a change of the witness's row (its URL, its key, enabling it) clears the wait at once.
	RefusedBackoff     = time.Minute
	RefusedBackoffSlow = 5 * time.Minute
	RefusedBackoffMax  = 15 * time.Minute
)

// Alert kinds of this package (contract 0.51.0).
const (
	AlertRefused        = "ledgerWitnessRefused"
	AlertBelowThreshold = "ledgerWitnessBelowThreshold"
	AlertStale          = "ledgerWitnessStale"
	// AlertEpochStartFrozen: an epoch start froze the aggregate log of a database and has not completed or been abandoned (finding N13).
	AlertEpochStartFrozen = "ledgerEpochStartFrozen"
)

// Kinds lists the alert kinds of this package.
var Kinds = []string{AlertRefused, AlertBelowThreshold, AlertStale, AlertEpochStartFrozen}

// FrozenAlertAfter is how long a freeze may last before it is an alert: a start that completes takes seconds.
const FrozenAlertAfter = 5 * time.Minute

// OpenAlert is an open alert of one of the kinds of this package.
type OpenAlert struct{ Kind, Subject, Severity string }

// Config configures a Service.
type Config struct {
	Store Store
	// Pub is the store of the logs and checkpoints (the publication).
	Pub ledgerpub.Store
	// Term returns the term of the scheduler on this server, false when it holds none (a follower never works).
	Term  func() (scheduler.Term, bool)
	Clock func() time.Time
	Log   *slog.Logger
	// Alert raises (raise true) or clears an alert; OpenAlerts lists the open alerts of the kinds of this package. Without them no alert is raised.
	Alert      func(ctx context.Context, kind, severity, subject, message string, raise bool)
	OpenAlerts func(ctx context.Context) ([]OpenAlert, error)
	// Doer replaces the client of a witness (tests); the default reaches the hosts of the witness and no other and follows no redirect.
	Doer func(r Row) (witness.Doer, error)
	// Resolve and Dial replace the lookup and the connection of the egress rule (tests).
	Resolve func(context.Context, string) ([]netip.Addr, error)
	Dial    func(ctx context.Context, network, addr string) (net.Conn, error)
	// AllowPrivate lets a witness URL name a loopback, private or link-local address and use http for a loopback one (the environment
	// variable KINGRES_LEDGER_WITNESS_ALLOW_PRIVATE of the daemon; tests). Off, an admin cannot point the leader at services inside the network.
	AllowPrivate bool
	// Interval replaces Every for the "recent" rules of the alerts (tests).
	Interval time.Duration
	// Hook is called at named points of a pass ("before-store", "after-store"); an error it returns ends the step as a crash would (tests).
	Hook func(point string) error
}

// Service is the witnessing of the aggregate checkpoints on this server.
type Service struct {
	cfg Config
	log *slog.Logger

	mu      sync.Mutex
	backoff map[int64]backoffState
	// lastSeen is the newest size of each aggregate log that the pass saw (for the lag of a witness shown by the API).
}

type backoffState struct {
	fails int
	// refusals counts the checkpoints this witness refused since it last accepted one: each refusal waits longer (finding N7)
	refusals int
	until    time.Time
	// rev is the revision of the witness's row when the wait began: a row that was changed since is asked at once (finding N12)
	rev int64
}

// New builds a Service.
func New(cfg Config) (*Service, error) {
	if cfg.Store == nil || cfg.Pub == nil || cfg.Term == nil {
		return nil, errors.New("ledgerwitness: Store, Pub and Term are required")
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
	return &Service{cfg: cfg, log: log, backoff: map[int64]backoffState{}}, nil
}

// Jobs returns the job of the witnesses for the scheduler.
func (s *Service) Jobs() []scheduler.Job {
	return []scheduler.Job{{Name: "ledger.witness", Every: s.cfg.Interval, Jitter: 0.1, Run: s.jobPass}}
}

func (s *Service) now() time.Time { return s.cfg.Clock().UTC() }

func (s *Service) hook(point string) error {
	if s.cfg.Hook != nil {
		return s.cfg.Hook(point)
	}
	return nil
}

func (s *Service) term() (scheduler.Term, error) {
	t, ok := s.cfg.Term()
	if !ok {
		return 0, problem.New(problem.ServiceUnavailable, "This server holds no term as the manager leader now; try again.").WithRetryAfter(5)
	}
	return t, nil
}

// cosigner reads the key of a witness row.
func cosigner(r Row) (witness.Cosigner, error) {
	c, err := witness.ParseVKey(r.VKey)
	if err != nil {
		return c, err
	}
	c.Operator, c.Independent = r.Operator, r.Independent
	return c, nil
}

// logWork is an aggregate log with its newest checkpoint.
type logWork struct {
	log  ledgerpub.LogRow
	cp   ledgerpub.Checkpoint
	text []byte
}

// aggregates lists the active aggregate logs that have a checkpoint.
func (s *Service) aggregates(ctx context.Context) ([]logWork, error) {
	logs, err := s.cfg.Pub.Logs(ctx)
	if err != nil {
		return nil, err
	}
	var out []logWork
	for _, l := range logs {
		if l.Kind != ledgerpub.KindAggregate || l.State != ledgerpub.StateActive {
			continue
		}
		if ledgerround.Frozen(l) {
			// an epoch start froze the log at the head the witnesses hold: no witness is taken past it (finding N9)
			continue
		}
		cp, err := s.cfg.Pub.LatestCheckpoint(ctx, l.ID)
		if errors.Is(err, ledgerpub.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		text, err := witness.NoteText(cp.Note)
		if err != nil {
			s.log.Warn("the checkpoint of an aggregate log does not parse", "origin", l.Origin, "error", err.Error())
			continue
		}
		out = append(out, logWork{log: l, cp: cp, text: text})
	}
	return out, nil
}

// jobPass is one pass of ledger.witness: every enabled witness is asked for the cosignature of the newest checkpoint of every aggregate log it
// has not cosigned (or whose cosignature has become old, so that it is refreshed before a verifier calls it stale), the witnesses side by side, the
// logs of one witness one after the other. Then the alerts are made to match the state.
func (s *Service) jobPass(ctx context.Context, term scheduler.Term) error {
	rows, err := s.cfg.Store.Witnesses(ctx)
	if err != nil {
		return err
	}
	set, err := s.cfg.Store.Settings(ctx)
	if err != nil {
		return err
	}
	works, err := s.aggregates(ctx)
	if err != nil {
		return err
	}
	states, err := s.cfg.Store.States(ctx)
	if err != nil {
		return err
	}
	have := map[[2]int64]State{}
	for _, st := range states {
		have[[2]int64{st.WitnessID, st.LogID}] = st
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, MaxParallel)
	var mu sync.Mutex
	var fatal error
	for _, r := range rows {
		if !r.Enabled || len(works) == 0 {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(r Row) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := s.askWitness(ctx, term, r, set, works, have); err != nil && errors.Is(err, scheduler.ErrDeposed) {
				mu.Lock()
				fatal = err
				mu.Unlock()
			}
		}(r)
	}
	wg.Wait()
	if fatal != nil {
		return fatal
	}
	return s.reconcileAlerts(ctx)
}

func (s *Service) due(r Row) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.backoff[r.ID]
	if ok && b.rev != r.Revision {
		delete(s.backoff, r.ID) // the row changed: whatever made it fail may be gone
		return true
	}
	return !ok || !s.now().Before(b.until)
}

func (s *Service) failed(r Row, wait time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.backoff[r.ID]
	b.rev = r.Revision
	b.fails++
	if wait <= 0 {
		wait = s.cfg.Interval
		for i := 1; i < b.fails && wait < BackoffMax; i++ {
			wait *= 2
		}
		if wait > BackoffMax {
			wait = BackoffMax
		}
	}
	b.until = s.now().Add(wait)
	s.backoff[r.ID] = b
}

func (s *Service) succeeded(r Row) {
	s.mu.Lock()
	delete(s.backoff, r.ID)
	s.mu.Unlock()
}

// askWitness works on one witness: the logs one after the other. An error that is not the deposition of this leader is the witness's own and is
// recorded in its state; the pass goes on with the other witnesses.
func (s *Service) askWitness(ctx context.Context, term scheduler.Term, r Row, set Settings, works []logWork, have map[[2]int64]State) error {
	if !s.due(r) {
		return nil
	}
	cs, err := cosigner(r)
	if err != nil {
		s.log.Warn("a witness has a key that does not parse", "witness", r.ID, "error", err.Error())
		return nil
	}
	doer, err := s.doerFor(r)
	if err != nil {
		s.log.Warn("a witness has a URL that cannot be used", "witness", r.ID, "error", err.Error())
		return nil
	}
	cl := &witness.Client{Submission: r.SubmissionURL, HTTP: doer}
	if r.MonitorURL != nil {
		cl.Monitoring = *r.MonitorURL
	}
	for _, w := range works {
		st := have[[2]int64{r.ID, w.log.ID}]
		if !s.needs(st, w, set) {
			continue
		}
		if err := s.askOne(ctx, term, r, cs, cl, w, st); err != nil {
			if errors.Is(err, scheduler.ErrDeposed) {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// the rest of the logs of this witness wait for the next pass: it failed to answer
			return nil
		}
	}
	return nil
}

// needs tells whether the witness must be asked about the checkpoint: it has not cosigned that size, or the cosignature is a quarter of the maximum
// age old (a refresh of the time, so that a verifier that checks the age finds a recent one on a log that does not grow), or it refused last time
// and is to be asked again.
func (s *Service) needs(st State, w logWork, set Settings) bool {
	if st.CosignedSize != w.cp.Size || st.Refused {
		return true
	}
	refresh := time.Duration(set.MaxAgeSeconds) * time.Second / 4
	// a witness answers the stored cosignature of an unchanged head for witness.RefreshInterval: asking sooner gets the old time again (finding
	// N10). So the refresh waits longer than that, and a maximum age below about four times the interval cannot be kept fresh (see
	// MinUsefulMaxAge).
	if floor := witness.RefreshInterval + s.cfg.Interval; refresh < floor {
		refresh = floor
	}
	return s.now().Sub(time.Unix(st.CosignedAt, 0)) >= refresh
}

// errRollback is the error of the proof function when the witness holds a larger tree than the checkpoint: nothing can prove consistency.
var errRollback = errors.New("the witness says it holds a larger tree than this checkpoint")

func (s *Service) askOne(ctx context.Context, term scheduler.Term, r Row, cs witness.Cosigner, cl *witness.Client, w logWork, st State) error {
	now := s.now()
	attempt := now
	st.WitnessID, st.LogID = r.ID, w.log.ID
	st.LastAttemptAt = &attempt
	rd, err := ledgerlog.NewReader(ctx, s.cfg.Pub.Tiles(w.log.ID, 0), uint64(w.cp.Size)) //nolint:gosec // a stored size
	if err != nil {
		return err
	}
	goneBack := false // the witness reported a size below the one it cosigned before (L2)
	proof := func(old, size uint64) ([][32]byte, error) {
		if old > size {
			return nil, errRollback
		}
		p, err := rd.ConsistencyProof(old)
		if err != nil {
			return nil, err
		}
		out := make([][32]byte, len(p))
		for i, h := range p {
			out[i] = [32]byte(h)
		}
		return out, nil
	}
	callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	cl.OnSize = func(size uint64) {
		if size < uint64(st.CosignedSize) { //nolint:gosec // not negative
			goneBack = true
		}
	}
	sigs, err := cl.AddCheckpoint(callCtx, w.cp.Note, uint64(st.CosignedSize), proof) //nolint:gosec // not negative
	if err != nil {
		return s.recordFailure(ctx, term, r, st, w, err)
	}
	// What the witness answered is data until it verifies, under its key, over the text of the checkpoint that was sent.
	full, err := witness.Attach(w.cp.Note, sigs)
	if err != nil {
		return s.recordFailure(ctx, term, r, st, w, fmt.Errorf("the answer cannot be added to the checkpoint: %w", err))
	}
	valid, _, err := witness.VerifyNote(full, []witness.Cosigner{cs})
	if err != nil || len(valid) != 1 {
		return s.recordFailure(ctx, term, r, st, w, errors.New("the answer holds no cosignature that verifies under the key of the witness over this checkpoint"))
	}
	if valid[0].Time > now.Add(witness.FutureSkew).Unix() {
		return s.recordFailure(ctx, term, r, st, w, errors.New("the cosignature is dated in the future; the clock of the witness is wrong"))
	}
	var keep *witness.Cosignature
	for i := range sigs {
		if sigs[i].Name == cs.Name && sigs[i].ID == cs.ID() && sigs[i].Time == valid[0].Time {
			keep = &sigs[i]
		}
	}
	if keep == nil {
		return s.recordFailure(ctx, term, r, st, w, errors.New("the cosignature that verified is not in the answer"))
	}
	if err := s.hook("before-store"); err != nil {
		return err
	}
	c := Cosignature{WitnessID: r.ID, LogID: w.log.ID, Size: w.cp.Size, Name: keep.Name, KeyID: keep.ID, Time: keep.Time, Sig: keep.Sig}
	st.CosignedSize, st.CosignedAt = w.cp.Size, keep.Time
	st.LastError, st.Refused, st.Refusal, st.Evidence = "", false, "", ""
	if goneBack {
		// not a refusal and not an alert of its own (the contract has no kind for it): it is shown as the last problem of the witness and logged
		st.LastError = "the witness reported a smaller tree than it cosigned before: its state may have been lost or restored, and such a witness can cosign a fork from before that point; replace it with a new key"
		s.log.Warn("a witness holds a smaller tree than it cosigned before", "witness", r.Name, "origin", w.log.Origin)
	}
	if err := s.cfg.Store.PutCosignature(ctx, term, c, st, r.Revision); err != nil {
		if errors.Is(err, ErrConflict) || errors.Is(err, ErrNotFound) {
			return err // the witness was changed or removed while it was asked: the next pass decides again
		}
		return err
	}
	s.succeeded(r)
	return s.hook("after-store")
}

// recordFailure writes the state of a request that did not give a cosignature and returns the error that ends the work on this witness for this pass
// (nil is never returned: the caller stops).
func (s *Service) recordFailure(ctx context.Context, term scheduler.Term, r Row, st State, w logWork, cause error) error {
	var ref *witness.Refused
	wait := time.Duration(0)
	switch {
	case errors.Is(cause, errRollback):
		st.Refused, st.Evidence = true, "rollback"
		st.Refusal = fmt.Sprintf("the witness says it holds a larger tree than the checkpoint of size %d: if that is true, the log published here is smaller than what the witness cosigned (the witness is believed here, not proved)", w.cp.Size)
		st.LastError = ""
		wait = s.refusedWait(r)
	case errors.As(cause, &ref) && (ref.Status == http.StatusUnprocessableEntity || ref.Status == http.StatusBadRequest):
		st.Refused = true
		st.Evidence = "fork"
		if ref.Status == http.StatusBadRequest {
			st.Evidence = "rollback"
		}
		// the text of the answer is the witness's (or of whatever answers at the address) and is not shown to the users of the console: it is in the log of the daemon only
		s.log.Info("the answer of a witness that refused", "witness", r.Name, "status", ref.Status, "text", ref.Text)
		st.Refusal = fmt.Sprintf("the witness answered %d to the checkpoint of size %d: it says the checkpoint does not extend what it holds", ref.Status, w.cp.Size)
		st.LastError = ""
		wait = s.refusedWait(r)
	default:
		if errors.As(cause, &ref) {
			s.log.Info("the answer of a witness", "witness", r.Name, "status", ref.Status, "text", ref.Text)
			st.LastError = fmt.Sprintf("the witness answered %d (the text of the answer is in the log of the daemon)", ref.Status)
		} else {
			st.LastError = clip(cause.Error(), 300)
		}
		// a transient failure does not clear a refusal that an earlier request got
	}
	if err := s.cfg.Store.PutState(ctx, term, st, r.Revision); err != nil && !errors.Is(err, ErrConflict) && !errors.Is(err, ErrNotFound) {
		return err
	}
	s.failed(r, wait)
	if st.Refused {
		s.log.Warn("a witness refused a checkpoint", "witness", r.Name, "origin", w.log.Origin, "size", w.cp.Size, "kind", st.Evidence)
	} else {
		s.log.Info("a witness did not cosign", "witness", r.Name, "origin", w.log.Origin, "error", st.LastError)
	}
	return cause
}

func clip(text string, n int) string {
	text = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, text)
	if len(text) > n {
		text = text[:n]
	}
	return text
}

// doerFor builds the client of a witness: it reaches the hosts that the URLs of the witness name and no other, and it follows no redirect.
func (s *Service) doerFor(r Row) (witness.Doer, error) {
	if s.cfg.Doer != nil {
		return s.cfg.Doer(r)
	}
	urls := []string{r.SubmissionURL}
	if r.MonitorURL != nil {
		urls = append(urls, *r.MonitorURL)
	}
	eg, err := ledgeranchor.NewEgress(urls)
	if err != nil {
		return nil, err
	}
	eg.Resolve, eg.Dial = s.cfg.Resolve, s.cfg.Dial
	if !s.cfg.AllowPrivate {
		eg.AlsoBad = PrivateAddr
	}
	tr := &http.Transport{DialContext: eg.DialContext, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: CallTimeout, MaxIdleConns: 2, IdleConnTimeout: time.Minute}
	return &http.Client{Transport: tr, Timeout: CallTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

// policyOf builds the policy of the settings over the enabled witnesses.
func policyOf(rows []Row, set Settings) (witness.Policy, error) {
	p := witness.Policy{Threshold: set.Threshold, MaxAge: time.Duration(set.MaxAgeSeconds) * time.Second, MaxSkew: time.Duration(set.MaxSkewSeconds) * time.Second, AssumedColluding: set.AssumedColluding}
	for _, r := range rows {
		if !r.Enabled {
			continue
		}
		c, err := cosigner(r)
		if err != nil {
			return p, err
		}
		p.Witnesses = append(p.Witnesses, c)
	}
	sort.Slice(p.Witnesses, func(i, j int) bool { return p.Witnesses[i].Name < p.Witnesses[j].Name })
	return p, nil
}

// refusedWait is how long to leave a witness alone after it refused a checkpoint: a minute, then five minutes, then fifteen. The count is in
// memory and is cleared by an acceptance (succeeded); a restart or a change of leader begins again at a minute.
func (s *Service) refusedWait(r Row) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.backoff[r.ID]
	n := b.refusals
	b.refusals++
	s.backoff[r.ID] = b
	switch n {
	case 0:
		return RefusedBackoff
	case 1:
		return RefusedBackoffSlow
	}
	return RefusedBackoffMax
}
