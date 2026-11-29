// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgeraudit

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerreport"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerround"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

// Alert kinds of the audit (contract 0.37.0; ledgerPublicationBehind is the kind of contract 0.11.0 that no code raised before).
const (
	AlertAltered    = "ledgerPublicationAltered"
	AlertBehind     = "ledgerPublicationBehind"
	AlertUnreadable = "ledgerPublicationUnreadable"
)

// Timings and bounds.
const (
	// Tick is how often the job looks at the clock and at the work in progress.
	Tick = 10 * time.Second
	// DefaultBudget is the most leaves one pass reads and compares (tile audit and comparison with the database together): bounded work per pass.
	DefaultBudget = 200000
	// MaxOlderCheckpoints is how many older stored checkpoints of a log are compared with the tiles in one audit of the log.
	MaxOlderCheckpoints = 16
	// UnreadableCritical is how many cycles in a row a log must be unreadable before the alert is critical.
	UnreadableCritical = 3
	// BehindFactor is how many publication intervals the newest checkpoint may be old while the database's head has advanced.
	BehindFactor = 5
	// PassTimeout bounds one pass.
	PassTimeout = 5 * time.Minute
)

// OpenAlert is an open alert of one of the kinds of this package.
type OpenAlert struct{ Kind, Subject, Severity string }

// Config configures a Service.
type Config struct {
	Store Store
	// Pub is the publication that the audit re-reads (the store that the publication listener serves from).
	Pub interface {
		Logs(ctx context.Context) ([]ledgerpub.LogRow, error)
		LatestCheckpoint(ctx context.Context, logID int64) (ledgerpub.Checkpoint, error)
		Checkpoints(ctx context.Context, logID, before int64, limit int) ([]ledgerpub.Checkpoint, error)
		Tiles(logID int64, term scheduler.Term) ledgerlog.Store
	}
	// Source reads the database's own chain (the groups and their blocks), as the collector does.
	Source  ledgerround.Source
	Reports ledgerreport.Store
	// Databases lists the databases that have ledger tables.
	Databases func(ctx context.Context) ([]string, error)
	// Pubs returns the public keys that may sign a checkpoint (every key of the key set); nil or an error means the signatures are not checked.
	Pubs func(ctx context.Context) ([]ed25519.PublicKey, error)
	// PublishInterval returns the interval of the publication (zero: 60 seconds).
	PublishInterval func(ctx context.Context) (time.Duration, error)
	// Term returns the term of this server's scheduler, false when it holds none.
	Term       func() (scheduler.Term, bool)
	Clock      func() time.Time
	Log        *slog.Logger
	Alert      func(ctx context.Context, kind, severity, subject, message string, raise bool)
	OpenAlerts func(ctx context.Context) ([]OpenAlert, error)
	// Budget replaces DefaultBudget (tests).
	Budget int64
}

// Service is the audit on this server.
type Service struct {
	cfg Config
	log *slog.Logger

	cycles   atomic.Int64
	altered  atomic.Int64
	behind   atomic.Int64
	unread   atomic.Int64
	failures atomic.Int64
}

// New builds a Service.
func New(cfg Config) (*Service, error) {
	if cfg.Store == nil || cfg.Pub == nil || cfg.Source == nil || cfg.Reports == nil || cfg.Databases == nil || cfg.Term == nil {
		return nil, errors.New("ledgeraudit: Store, Pub, Source, Reports, Databases and Term are required")
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.Budget <= 0 {
		cfg.Budget = DefaultBudget
	}
	log := cfg.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Service{cfg: cfg, log: log}, nil
}

// Jobs returns the job of the audit for the scheduler (design 6.7: ledger.publication.audit).
func (s *Service) Jobs() []scheduler.Job {
	return []scheduler.Job{{Name: "ledger.publication.audit", Every: Tick, Run: s.Pass}}
}

// Metrics writes the counters of this server's audit work as the leader (Prometheus text format).
func (s *Service) Metrics(w io.Writer) {
	fmt.Fprintf(w, "# HELP kingres_ledger_audit_cycles_total Audit cycles of the ledger publication finished by this server as the leader.\n# TYPE kingres_ledger_audit_cycles_total counter\nkingres_ledger_audit_cycles_total %d\n", s.cycles.Load())
	fmt.Fprintf(w, "# HELP kingres_ledger_audit_findings_total Logs found altered, behind or unreadable by the audit.\n# TYPE kingres_ledger_audit_findings_total counter\n")
	fmt.Fprintf(w, "kingres_ledger_audit_findings_total{finding=\"altered\"} %d\nkingres_ledger_audit_findings_total{finding=\"behind\"} %d\nkingres_ledger_audit_findings_total{finding=\"unreadable\"} %d\n", s.altered.Load(), s.behind.Load(), s.unread.Load())
	fmt.Fprintf(w, "# HELP kingres_ledger_audit_pass_failures_total Passes of the audit that ended with an error.\n# TYPE kingres_ledger_audit_pass_failures_total counter\nkingres_ledger_audit_pass_failures_total %d\n", s.failures.Load())
}

func (s *Service) now() time.Time { return s.cfg.Clock().UTC() }

func rank(f string) int {
	switch f {
	case FindingAltered:
		return 3
	case FindingUnreadable:
		return 2
	case FindingBehind:
		return 1
	}
	return 0
}

// Pass is one pass of the job: it starts the cycles that are due, works on the cycles in progress within the budget, and reconciles the alerts.
func (s *Service) Pass(ctx context.Context, term scheduler.Term) error {
	ctx, cancel := context.WithTimeout(ctx, PassTimeout)
	defer cancel()
	err := s.pass(ctx, term)
	if err != nil && !errors.Is(err, scheduler.ErrDeposed) && ctx.Err() == nil {
		s.failures.Add(1)
	}
	return err
}

func (s *Service) pass(ctx context.Context, term scheduler.Term) error {
	set, err := s.cfg.Store.Setting(ctx)
	if err != nil {
		return err
	}
	dbs, err := s.cfg.Databases(ctx)
	if err != nil {
		return err
	}
	sort.Strings(dbs)
	cycles, err := s.cfg.Store.Cycles(ctx)
	if err != nil {
		return err
	}
	by := map[string]Cycle{}
	for _, c := range cycles {
		by[c.Database] = c
	}
	logs, err := s.cfg.Pub.Logs(ctx)
	if err != nil {
		return err
	}
	now := s.now()
	budget := s.cfg.Budget
	first := true
	for _, db := range dbs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var dbLogs []ledgerpub.LogRow
		for _, l := range logs {
			if l.Database == db {
				dbLogs = append(dbLogs, l)
			}
		}
		if len(dbLogs) == 0 {
			continue
		}
		cy := by[db]
		if !cy.Running() {
			requested := set.RunRequestedAt != nil && (cy.StartedAt == nil || set.RunRequestedAt.After(*cy.StartedAt))
			due := set.Enabled && (cy.StartedAt == nil || now.Sub(*cy.StartedAt) >= set.Interval)
			if !due && !requested {
				continue
			}
			src := api.CheckSourceScheduled
			if requested {
				src = api.CheckSourceRequested
			}
			if cy, err = s.cfg.Store.StartCycle(ctx, term, db, src, now); err != nil {
				return err
			}
		}
		var spent bool
		if spent, err = s.runCycle(ctx, term, cy, dbLogs, &budget, first); err != nil {
			return err
		}
		first = false
		if spent {
			break
		}
	}
	return s.reconcile(ctx, dbs, logs)
}

// runCycle works on a cycle of one database; it returns true when the budget of the pass is used up.
func (s *Service) runCycle(ctx context.Context, term scheduler.Term, cy Cycle, logs []ledgerpub.LogRow, budget *int64, first bool) (bool, error) {
	states, err := s.cfg.Store.LogStates(ctx, cy.Database)
	if err != nil {
		return false, err
	}
	byLog := map[int64]LogState{}
	for _, st := range states {
		byLog[st.LogID] = st
	}
	done := true
	for _, l := range logs {
		st, ok := byLog[l.ID]
		if !ok || st.Cycle != cy.Cycle {
			// the first look at this log in this cycle: its progress starts again, its last finding stays until it is audited
			st.LogID, st.Database, st.Origin, st.Kind, st.Group = l.ID, l.Database, l.Origin, l.Kind, l.ShardGroupID
			st.Cycle, st.StageADone, st.NextHeight, st.Compared, st.Done, st.Document = cy.Cycle, false, 0, 0, false, nil
		}
		if st.Done {
			byLog[l.ID] = st
			continue
		}
		if *budget <= 0 {
			done = false
			byLog[l.ID] = st
			continue
		}
		st, deferred, err := s.auditLog(ctx, term, l, st, budget, first)
		if err != nil {
			return false, err
		}
		first = false
		byLog[l.ID] = st
		if deferred || !st.Done {
			done = false
		}
	}
	if !done {
		return *budget <= 0, nil
	}
	// every log has been audited in this cycle: the report
	rep := api.LedgerCheckReport{DatabaseName: cy.Database, Kind: api.CheckKindPublication, Source: cy.Source, Result: api.CheckOK,
		StartedAt: *cy.StartedAt, FinishedAt: s.now(), Publication: &api.LedgerPublicationCheck{Logs: []api.LedgerPublicationLogCheck{}, NotProved: NotProvedByAudit}}
	worst := FindingNone
	counts := map[string]int{}
	for _, l := range logs {
		st := byLog[l.ID]
		var lc api.LedgerPublicationLogCheck
		if json.Unmarshal(st.Document, &lc) != nil {
			lc = api.LedgerPublicationLogCheck{Origin: l.Origin, Kind: l.Kind, ShardGroupID: l.ShardGroupID, Result: api.CheckOK, Checked: []string{}, NotChecked: []string{}, Problems: []api.LedgerCheckProblem{}}
		}
		rep.Publication.Logs = append(rep.Publication.Logs, lc)
		counts[st.Finding]++
		if rank(st.Finding) > rank(worst) {
			worst = st.Finding
		}
	}
	switch worst {
	case FindingAltered:
		rep.Result = api.CheckFailed
	case FindingUnreadable, FindingBehind:
		rep.Result = api.CheckIncomplete
	}
	rep.Summary = fmt.Sprintf("%d log(s) audited: %d intact, %d altered, %d behind the database, %d could not be read", len(logs), counts[FindingNone], counts[FindingAltered], counts[FindingBehind], counts[FindingUnreadable])
	stored, err := s.cfg.Reports.Put(ctx, term, rep)
	if err != nil {
		return false, err
	}
	if err := s.cfg.Store.FinishCycle(ctx, term, cy.Database, cy.Cycle, s.now(), rep.Result, stored.ID); err != nil {
		return false, err
	}
	s.cycles.Add(1)
	return *budget <= 0, nil
}

// NotProvedByAudit is what no result of the audit proves.
var NotProvedByAudit = []string{
	"that the signer shows the same history to everyone, or that no other history was published elsewhere: only a mirror or a monitor outside the cluster sees that (kingres-verify monitor)",
	"the signature on a checkpoint as the auditor would check it: the audit uses the cluster's own key set; kingres-verify checks it under the key the auditor pinned",
	"the contents of the aggregate log against the chain logs: kingres-verify aggregate and bundle verify do that",
	"that this server is honest: the audit runs on the server that publishes; a superuser who controls the cluster and its key files can change the publication, the key set and the audit together, which anchors and mirrors tell",
}

// isIntegrity tells whether an error of reading the tiles says that the stored data is not what it must be (as opposed to the store being unreadable).
func isIntegrity(err error) bool {
	for _, target := range []error{ledgerlog.ErrNotFound, ledgerlog.ErrTilesMismatch, ledgerlog.ErrTileMalformed, ledgerlog.ErrLeaf, ledgerlog.ErrProof, ledgerlog.ErrFrontierRoot, ledgerlog.ErrFrontierMalformed} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

type logWork struct {
	doc     api.LedgerPublicationLogCheck
	finding string
	detail  string
}

func (w *logWork) note(finding, code, detail string) {
	result := api.CheckIncomplete
	if finding == FindingAltered {
		result = api.CheckFailed
	}
	w.doc.Problems = append(w.doc.Problems, api.LedgerCheckProblem{Code: code, Result: result, Detail: detail})
	if rank(finding) > rank(w.finding) {
		w.finding, w.detail = finding, detail
	}
}

func (w *logWork) checked(format string, a ...any) {
	w.doc.Checked = append(w.doc.Checked, fmt.Sprintf(format, a...))
}
func (w *logWork) notChecked(format string, a ...any) {
	w.doc.NotChecked = append(w.doc.NotChecked, fmt.Sprintf(format, a...))
}

// auditLog advances the audit of one log within the budget. It returns deferred true when the log was left for the next pass because the budget
// could not carry its first stage. The state is saved after every stage and every chunk.
func (s *Service) auditLog(ctx context.Context, term scheduler.Term, l ledgerpub.LogRow, st LogState, budget *int64, first bool) (LogState, bool, error) {
	w := &logWork{doc: api.LedgerPublicationLogCheck{Origin: l.Origin, Kind: l.Kind, ShardGroupID: l.ShardGroupID, Checked: []string{}, NotChecked: []string{}, Problems: []api.LedgerCheckProblem{}}}
	if len(st.Document) > 0 {
		_ = json.Unmarshal(st.Document, &w.doc)
		// the finding of this cycle so far (the stored finding of the log is the worse of it and the finding of the cycle before, until the log is finished)
		w.finding = w.doc.Finding
		if n := len(w.doc.Problems); w.finding != "" && n > 0 {
			w.detail = w.doc.Problems[n-1].Detail
		}
	}
	save := func() error {
		w.doc.Finding = w.finding
		if rank(w.finding) > rank(st.Finding) {
			st.Finding, st.Detail = w.finding, w.detail
		}
		b, _ := json.Marshal(w.doc)
		st.Document, st.CheckedAt = b, ptr(s.now())
		return s.cfg.Store.SaveLog(ctx, term, st)
	}
	if !st.StageADone {
		if cost := l.Size; !first && cost > *budget {
			return st, true, nil
		}
		*budget -= l.Size
		if err := s.stageA(ctx, l, w); err != nil {
			return st, false, err
		}
		st.StageADone = true
		if w.finding == FindingAltered || w.finding == FindingUnreadable || l.Kind != ledgerpub.KindChain {
			if l.Kind != ledgerpub.KindChain {
				w.notChecked("the leaves of the aggregate against the chain logs: kingres-verify aggregate does that")
			}
			return s.finish(ctx, term, st, w)
		}
		if err := save(); err != nil {
			return st, false, err
		}
	}
	// stage B: the database's own chain, block by block from block 0
	if err := s.stageB(ctx, term, l, &st, w, budget, save); err != nil {
		return st, false, err
	}
	if st.NextHeight >= l.Size || w.finding == FindingAltered || w.finding == FindingUnreadable || l.State != ledgerpub.StateActive {
		return s.finish(ctx, term, st, w)
	}
	if err := save(); err != nil {
		return st, false, err
	}
	return st, false, nil
}

func ptr[T any](v T) *T { return &v }

// finish ends the audit of a log in this cycle.
func (s *Service) finish(ctx context.Context, term scheduler.Term, st LogState, w *logWork) (LogState, bool, error) {
	w.doc.Finding = w.finding
	switch w.finding {
	case FindingNone:
		w.doc.Result = api.CheckOK
	case FindingAltered:
		w.doc.Result = api.CheckFailed
		s.altered.Add(1)
	case FindingBehind:
		w.doc.Result, _ = api.CheckIncomplete, s.behind.Add(1)
	default:
		w.doc.Result, _ = api.CheckIncomplete, s.unread.Add(1)
	}
	w.doc.BlocksCompared = st.Compared
	st.Done, st.Finding, st.Detail = true, w.finding, w.detail
	if w.finding == FindingUnreadable {
		st.UnreadableCycles++
	} else {
		st.UnreadableCycles = 0
	}
	b, _ := json.Marshal(w.doc)
	st.Document, st.CheckedAt = b, ptr(s.now())
	if err := s.cfg.Store.SaveLog(ctx, term, st); err != nil {
		return st, false, err
	}
	return st, false, nil
}

// stageA audits the stored publication of a log by itself: the tiles against the root of the newest checkpoint, the note of the checkpoint, its
// signature, and the older stored checkpoints against the tiles.
func (s *Service) stageA(ctx context.Context, l ledgerpub.LogRow, w *logWork) error {
	if l.Size == 0 {
		w.checked("the log is empty (size 0): there is nothing stored to re-read")
		return nil
	}
	cp, err := s.cfg.Pub.LatestCheckpoint(ctx, l.ID)
	switch {
	case errors.Is(err, ledgerpub.ErrNotFound):
		w.note(FindingBehind, "no_checkpoint", fmt.Sprintf("the log %s has %d leaves and no signed checkpoint yet", l.Origin, l.Size))
		return nil
	case err != nil:
		if ctx.Err() != nil {
			return ctx.Err()
		}
		w.note(FindingUnreadable, "checkpoint_unreadable", "the newest checkpoint of the log could not be read: "+clean(err.Error()))
		return nil
	}
	w.doc.CheckedSize = cp.Size
	tiles := s.cfg.Pub.Tiles(l.ID, 0)
	var root ledgerlog.Hash
	copy(root[:], cp.Root)
	if err := ledgerlog.Audit(ctx, tiles, uint64(cp.Size), root); err != nil { //nolint:gosec // a stored size
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if isIntegrity(err) {
			w.note(FindingAltered, "tiles_altered", fmt.Sprintf("the stored tiles of %s do not give the root of the checkpoint of size %d: %s", l.Origin, cp.Size, clean(err.Error())))
		} else {
			w.note(FindingUnreadable, "tiles_unreadable", fmt.Sprintf("the stored tiles of %s could not be read: %s", l.Origin, clean(err.Error())))
		}
		return nil
	}
	w.checked("every tile and entry bundle up to size %d was re-read: each entry has the leaf hash of its tile, each tile above hashes the tiles below it, and the root is the root of the checkpoint", cp.Size)
	n, err := ledgerlog.ParseNote(cp.Note)
	var c ledgerlog.Checkpoint
	if err == nil {
		c, err = ledgerlog.ParseCheckpoint(n.Text)
	}
	if err != nil || c.Origin != l.Origin || int64(c.Size) != cp.Size || !bytes.Equal(c.Root[:], cp.Root) { //nolint:gosec // a parsed size
		w.note(FindingAltered, "checkpoint_note_mismatch", fmt.Sprintf("the stored note of %s does not say the origin, the size and the root that are stored for size %d", l.Origin, cp.Size))
		return nil
	}
	w.checked("the stored note of the checkpoint of size %d says the origin, the size and the root that are stored", cp.Size)
	s.signature(ctx, l, cp, w)
	if w.finding == FindingAltered {
		return nil
	}
	older, err := s.cfg.Pub.Checkpoints(ctx, l.ID, cp.Size, MaxOlderCheckpoints)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		w.note(FindingUnreadable, "checkpoint_unreadable", "the older checkpoints of the log could not be read: "+clean(err.Error()))
		return nil
	}
	for _, o := range older {
		if o.Size >= cp.Size || o.Size <= 0 {
			continue
		}
		r, err := ledgerlog.NewReader(ctx, tiles, uint64(o.Size)) //nolint:gosec // a stored size
		var got ledgerlog.Hash
		if err == nil {
			got, err = r.Root()
		}
		switch {
		case err != nil && ctx.Err() != nil:
			return ctx.Err()
		case err != nil && !isIntegrity(err):
			w.note(FindingUnreadable, "tiles_unreadable", fmt.Sprintf("the tiles for the older checkpoint of size %d could not be read: %s", o.Size, clean(err.Error())))
			return nil
		case err != nil || !bytes.Equal(got[:], o.Root):
			w.note(FindingAltered, "older_checkpoint_mismatch", fmt.Sprintf("the stored checkpoint of size %d has another root than the tiles give for that size", o.Size))
			return nil
		}
	}
	if len(older) > 0 {
		w.checked("%d older stored checkpoint(s) have the root that the tiles give for their size", len(older))
	}
	return nil
}

// signature checks the signature of the newest checkpoint under the key set of the cluster.
func (s *Service) signature(ctx context.Context, l ledgerpub.LogRow, cp ledgerpub.Checkpoint, w *logWork) {
	if s.cfg.Pubs == nil {
		w.notChecked("the signature of the checkpoint (no key set is available to this audit)")
		return
	}
	pubs, err := s.cfg.Pubs(ctx)
	if err != nil || len(pubs) == 0 {
		w.notChecked("the signature of the checkpoint (the key set could not be read)")
		return
	}
	if _, _, err := ledgerlog.VerifyCheckpoint(cp.Note, l.Origin, pubs...); err != nil {
		w.note(FindingAltered, "checkpoint_signature_invalid", fmt.Sprintf("the note of the checkpoint of size %d of %s is not signed by a key of the cluster's key set: %s", cp.Size, l.Origin, clean(err.Error())))
		return
	}
	w.checked("the checkpoint of size %d is signed by a key of the cluster's key set", cp.Size)
}

// stageB compares the blocks of the database's own chain with the published leaves, from where the last pass stopped.
func (s *Service) stageB(ctx context.Context, term scheduler.Term, l ledgerpub.LogRow, st *LogState, w *logWork, budget *int64, save func() error) error {
	if l.State != ledgerpub.StateActive {
		w.notChecked("the blocks of the database: the log is %s, and a stopped log is reported by its own alert (ledgerChainDiverged)", l.State)
		return nil
	}
	if l.ShardGroupID == nil {
		w.notChecked("the blocks of the database: the log names no shard group")
		return nil
	}
	group, err := s.groupOf(ctx, l)
	if err != nil {
		w.note(FindingUnreadable, "group_unreadable", clean(err.Error()))
		return nil
	}
	head, err := s.cfg.Source.Read(ctx, group, ledgerround.ReadRequest{Op: ledgerround.OpHead, Database: l.Database})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		w.note(FindingUnreadable, "group_unreadable", fmt.Sprintf("shard group %d could not be read: %s", group.ID, clean(err.Error())))
		return nil
	}
	published := l.Size
	if head.Empty {
		if published > 0 {
			w.note(FindingAltered, "chain_rolled_back", fmt.Sprintf("the ledger of shard group %d has no block, and %d blocks were published (a restore of an older state, or a lost tail)", group.ID, published))
		}
		return nil
	}
	if chain, err := hex.DecodeString(head.ChainID); err != nil || !bytes.Equal(chain, l.ChainID) {
		w.note(FindingAltered, "chain_replaced", fmt.Sprintf("shard group %d answers another chain than the one published for it", group.ID))
		return nil
	}
	headLen := head.Height + 1
	if headLen < published {
		w.note(FindingAltered, "chain_rolled_back", fmt.Sprintf("the head of the chain of shard group %d is block %d, below the %d blocks that were published (a restore of an older state, or a lost tail)", group.ID, head.Height, published))
		return nil
	}
	if headLen > published && st.NextHeight == 0 {
		s.behindCheck(ctx, l, headLen, w)
	}
	r, err := ledgerlog.NewReader(ctx, s.cfg.Pub.Tiles(l.ID, 0), uint64(published)) //nolint:gosec // a stored size
	if err != nil {
		w.note(FindingUnreadable, "tiles_unreadable", clean(err.Error()))
		return nil
	}
	for st.NextHeight < published && *budget > 0 {
		n := int64(ledgerround.MaxEntries)
		if rest := published - st.NextHeight; rest < n {
			n = rest
		}
		if *budget < n {
			n = *budget
		}
		resp, err := s.cfg.Source.Read(ctx, group, ledgerround.ReadRequest{Op: ledgerround.OpEntries, Database: l.Database, From: st.NextHeight, Max: int(n)})
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			w.note(FindingUnreadable, "group_unreadable", fmt.Sprintf("the blocks %d to %d of shard group %d could not be read: %s", st.NextHeight, st.NextHeight+n-1, group.ID, clean(err.Error())))
			return nil
		}
		if len(resp.Entries) == 0 {
			w.note(FindingUnreadable, "group_unreadable", fmt.Sprintf("shard group %d returned no block at height %d", group.ID, st.NextHeight))
			return nil
		}
		for i, e := range resp.Entries {
			idx := st.NextHeight + int64(i)
			if e.Height != idx {
				w.note(FindingAltered, "block_mismatch", fmt.Sprintf("block %d was returned where block %d was asked for", e.Height, idx))
				return nil
			}
			pub, err := r.Entry(uint64(idx)) //nolint:gosec // not negative
			switch {
			case err != nil && ctx.Err() != nil:
				return ctx.Err()
			case err != nil && !isIntegrity(err):
				w.note(FindingUnreadable, "tiles_unreadable", clean(err.Error()))
				return nil
			case err != nil || !bytes.Equal(pub, e.Entry):
				w.note(FindingAltered, "block_mismatch", fmt.Sprintf("block %d of shard group %d is not what was published at that height (%s)", idx, group.ID, l.Origin))
				return nil
			}
		}
		st.NextHeight += int64(len(resp.Entries))
		st.Compared += int64(len(resp.Entries))
		*budget -= int64(len(resp.Entries))
		w.doc.BlocksCompared = st.Compared
		if err := save(); err != nil {
			return err
		}
	}
	if st.NextHeight >= published {
		w.checked("every block of shard group %d from block 0 to block %d was read from the database and is, byte for byte, the leaf that was published at its height", group.ID, published-1)
		w.notChecked("blocks after %d, which were written after the audit read the head", published-1)
	}
	return nil
}

// behindCheck notes that the publication is behind: the head of the database has advanced and the newest checkpoint is older than BehindFactor intervals.
func (s *Service) behindCheck(ctx context.Context, l ledgerpub.LogRow, headLen int64, w *logWork) {
	iv := time.Minute
	if s.cfg.PublishInterval != nil {
		if d, err := s.cfg.PublishInterval(ctx); err == nil && d > 0 {
			iv = d
		}
	}
	cp, err := s.cfg.Pub.LatestCheckpoint(ctx, l.ID)
	if err != nil {
		return
	}
	if age := s.now().Sub(cp.SignedAt); age > BehindFactor*iv {
		w.note(FindingBehind, "publication_behind", fmt.Sprintf("the database has %d blocks and %d are published; the newest checkpoint was signed %s ago", headLen, l.Size, age.Round(time.Second)))
	}
}

func (s *Service) groupOf(ctx context.Context, l ledgerpub.LogRow) (ledgerround.Group, error) {
	groups, err := s.cfg.Source.Groups(ctx, l.Database)
	if err != nil {
		return ledgerround.Group{}, fmt.Errorf("the shard groups of the database could not be listed: %w", err)
	}
	for _, g := range groups {
		if g.ID == *l.ShardGroupID {
			return g, nil
		}
	}
	return ledgerround.Group{}, fmt.Errorf("no server runs the primary of shard group %d now", *l.ShardGroupID)
}

func clean(s string) string {
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

// subject is the subject of the alert of a log: a chain log of a group, or the aggregate of a database.
func subject(st LogState) string {
	sub := "database:" + api.SubjectEscape(st.Database)
	if st.Kind == ledgerpub.KindChain && st.Group != nil {
		sub += "|group:" + strconv.Itoa(int(*st.Group))
	}
	return sub
}

type wanted struct{ Kind, Subject, Severity, Message string }

// Wanted derives the alerts that should be open from the findings of the logs (a function of the state: a restart or a leader change changes nothing).
func Wanted(states []LogState) []wanted {
	var out []wanted
	for _, st := range states {
		switch st.Finding {
		case FindingAltered:
			out = append(out, wanted{AlertAltered, subject(st), "critical", "The published ledger was altered: " + st.Detail + " The publication no longer matches the database or itself; do not trust it until the cause is known."})
		case FindingBehind:
			out = append(out, wanted{AlertBehind, subject(st), "warning", "The ledger publication is behind the database: " + st.Detail})
		case FindingUnreadable:
			sev := "warning"
			if st.UnreadableCycles >= UnreadableCritical {
				sev = "critical"
			}
			out = append(out, wanted{AlertUnreadable, subject(st), sev, "The audit of the ledger publication could not read what it audits (" + strconv.Itoa(st.UnreadableCycles) + " audit(s) in a row): " + st.Detail})
		}
	}
	return out
}

func ours(kind string) bool {
	return kind == AlertAltered || kind == AlertBehind || kind == AlertUnreadable
}

// reconcile raises, changes and clears the alerts so that the open ones are Wanted of the stored findings of the logs that still exist.
func (s *Service) reconcile(ctx context.Context, dbs []string, logs []ledgerpub.LogRow) error {
	if s.cfg.Alert == nil || s.cfg.OpenAlerts == nil {
		return nil
	}
	states, err := s.cfg.Store.LogStates(ctx, "")
	if err != nil {
		return err
	}
	live := map[int64]bool{}
	for _, l := range logs {
		live[l.ID] = true
	}
	inDB := map[string]bool{}
	for _, d := range dbs {
		inDB[d] = true
	}
	var cur []LogState
	for _, st := range states {
		if live[st.LogID] && inDB[st.Database] {
			cur = append(cur, st)
		}
	}
	want := Wanted(cur)
	open, err := s.cfg.OpenAlerts(ctx)
	if err != nil {
		return err
	}
	have := map[[2]string]string{}
	for _, o := range open {
		if ours(o.Kind) {
			have[[2]string{o.Kind, o.Subject}] = o.Severity
		}
	}
	cctx := context.WithoutCancel(ctx)
	set := map[[2]string]bool{}
	for _, w := range want {
		k := [2]string{w.Kind, w.Subject}
		set[k] = true
		if sev, ok := have[k]; !ok || sev != w.Severity {
			s.cfg.Alert(cctx, w.Kind, w.Severity, w.Subject, w.Message, true)
		}
	}
	for k, sev := range have {
		if !set[k] {
			s.cfg.Alert(cctx, k[0], sev, k[1], "", false)
		}
	}
	return nil
}

// Status is getLedgerPublicationAudit.
func (s *Service) Status(ctx context.Context) (api.LedgerPublicationAudit, error) {
	out := api.LedgerPublicationAudit{Databases: []api.LedgerAuditDatabase{}}
	set, err := s.cfg.Store.Setting(ctx)
	if err != nil {
		return out, err
	}
	out.Enabled, out.IntervalSeconds, out.RunRequestedAt = set.Enabled, int(set.Interval.Seconds()), set.RunRequestedAt
	dbs, err := s.cfg.Databases(ctx)
	if err != nil {
		return out, err
	}
	sort.Strings(dbs)
	cycles, err := s.cfg.Store.Cycles(ctx)
	if err != nil {
		return out, err
	}
	states, err := s.cfg.Store.LogStates(ctx, "")
	if err != nil {
		return out, err
	}
	logs, err := s.cfg.Pub.Logs(ctx)
	if err != nil {
		return out, err
	}
	by := map[string]Cycle{}
	for _, c := range cycles {
		by[c.Database] = c
	}
	var next *time.Time
	for _, db := range dbs {
		total := 0
		live := map[int64]bool{}
		for _, l := range logs {
			if l.Database == db {
				total++
				live[l.ID] = true
			}
		}
		c := by[db]
		d := api.LedgerAuditDatabase{DatabaseName: db, State: "idle", LastStartedAt: c.StartedAt, LastFinishedAt: c.FinishedAt, LastResult: c.LastResult, LogsTotal: total}
		if c.LastReport != 0 {
			id := c.LastReport
			d.LastReportID = &id
		}
		if !set.Enabled {
			d.State = "disabled"
		}
		if c.Running() {
			d.State = "running"
		}
		for _, st := range states {
			if st.Database != db || !live[st.LogID] {
				continue
			}
			if c.Running() && st.Cycle == c.Cycle && st.Done {
				d.LogsChecked++
			}
			switch st.Finding {
			case FindingAltered:
				d.Altered++
			case FindingBehind:
				d.Behind++
			case FindingUnreadable:
				d.Unreadable++
			}
		}
		out.Databases = append(out.Databases, d)
		if set.Enabled && !c.Running() && c.StartedAt != nil {
			t := c.StartedAt.Add(set.Interval)
			if next == nil || t.Before(*next) {
				next = &t
			}
		}
	}
	if set.Enabled && set.RunRequestedAt == nil {
		out.NextRunAt = next
	}
	return out, nil
}

// MinInterval and MaxInterval bound the setting.
const (
	MinInterval = 5 * time.Minute
	MaxInterval = 7 * 24 * time.Hour
)

// Update is updateLedgerPublicationAudit.
func (s *Service) Update(ctx context.Context, in api.LedgerPublicationAuditUpdate) (api.LedgerPublicationAudit, error) {
	var iv *time.Duration
	if in.IntervalSeconds != nil {
		d := time.Duration(*in.IntervalSeconds) * time.Second
		if d < MinInterval || d > MaxInterval {
			return api.LedgerPublicationAudit{}, problem.Validation("The request is invalid.", problem.FieldError{Field: "/intervalSeconds", Message: "must be from 300 (5 minutes) to 604800 (7 days)", Code: "range"})
		}
		iv = &d
	}
	term, ok := s.cfg.Term()
	if !ok {
		return api.LedgerPublicationAudit{}, problem.New(problem.ServiceUnavailable, "This server holds no term as the manager leader now; try again.").WithRetryAfter(5)
	}
	if _, err := s.cfg.Store.UpdateSetting(ctx, term, in.Enabled, iv); err != nil {
		return api.LedgerPublicationAudit{}, deposedProblem(err)
	}
	return s.Status(ctx)
}

// RunNow is runLedgerPublicationAudit: the job takes the request at its next tick and audits every database with a published ledger.
func (s *Service) RunNow(ctx context.Context) (api.LedgerPublicationAudit, error) {
	term, ok := s.cfg.Term()
	if !ok {
		return api.LedgerPublicationAudit{}, problem.New(problem.ServiceUnavailable, "This server holds no term as the manager leader now; try again.").WithRetryAfter(5)
	}
	if err := s.cfg.Store.RequestRun(ctx, term, s.now()); err != nil {
		return api.LedgerPublicationAudit{}, deposedProblem(err)
	}
	return s.Status(ctx)
}

func deposedProblem(err error) error {
	if errors.Is(err, scheduler.ErrDeposed) {
		return problem.New(problem.ServiceUnavailable, "This server is no longer the manager leader; try again.").WithRetryAfter(5)
	}
	return err
}
