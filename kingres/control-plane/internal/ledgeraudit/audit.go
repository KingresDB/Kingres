// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgeraudit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerkeys"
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
	// MaxReports is how many reports of each kind of a database are kept.
	MaxReports = 200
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
	// DatabaseExists tells whether a database exists in the catalogue of the cluster (nil: every database exists). The state of the logs of a database that does
	// not is deleted; that of a log that vanished from a database that does is kept and reported.
	DatabaseExists func(ctx context.Context, db string) (bool, error)
	// Keys returns the keys of the cluster as the trust file lists them (with their state: revoked, activation, bound). An error or an empty list means the
	// signatures cannot be verified, which is not a pass: the log is reported unreadable.
	Keys func(ctx context.Context) ([]ledgerkeys.TrustKey, error)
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
	timeouts atomic.Int64
	schemaOK atomic.Bool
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
	fmt.Fprintf(w, "# HELP kingres_ledger_audit_pass_timeouts_total Passes of the audit that were cut by their deadline or cancelled (the progress is kept).\n# TYPE kingres_ledger_audit_pass_timeouts_total counter\nkingres_ledger_audit_pass_timeouts_total %d\n", s.timeouts.Load())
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
	switch {
	case err == nil || errors.Is(err, scheduler.ErrDeposed):
	case ctx.Err() != nil:
		// a pass that was cut by its deadline is counted and logged, never silent; the progress of every chunk is saved, so the next pass goes on
		s.timeouts.Add(1)
		s.log.Warn("a pass of the audit of the ledger publication was cut", "error", err)
	default:
		s.failures.Add(1)
	}
	return err
}

func (s *Service) pass(ctx context.Context, term scheduler.Term) error {
	if err := s.checkSchema(ctx); err != nil {
		return err
	}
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
	if err := s.handleVanished(ctx, term, logs); err != nil {
		return err
	}
	if err := s.repairAckReports(ctx, term); err != nil {
		return err
	}
	now := s.now()
	// Fairness: the cycles in progress go first, the one that started longest ago first; then the databases that are due, the one audited longest ago first.
	// A database whose cycle takes longer than the interval therefore cannot keep the others from being audited.
	order := append([]string(nil), dbs...)
	sort.SliceStable(order, func(i, j int) bool {
		a, b := by[order[i]], by[order[j]]
		if a.Running() != b.Running() {
			return a.Running()
		}
		switch {
		case a.StartedAt == nil && b.StartedAt != nil:
			return true
		case a.StartedAt != nil && b.StartedAt == nil:
			return false
		case a.StartedAt != nil && b.StartedAt != nil:
			return a.StartedAt.Before(*b.StartedAt)
		}
		return false
	})
	type job struct {
		cy   Cycle
		logs []ledgerpub.LogRow
	}
	var jobs []job
	met := true // every database with logs has a cycle that started after the request
	for _, db := range order {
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
		if set.RunRequestedAt != nil && (cy.StartedAt == nil || cy.StartedAt.Before(*set.RunRequestedAt)) {
			met = false
		}
		jobs = append(jobs, job{cy, dbLogs})
	}
	// the budget is shared by the databases that have work, so that a large one cannot keep the others from being audited
	for _, j := range jobs {
		share := s.cfg.Budget / int64(len(jobs))
		if share < 1 {
			share = 1
		}
		if err := s.runCycle(ctx, term, j.cy, j.logs, &share); err != nil {
			return err
		}
	}
	if set.RunRequestedAt != nil && met {
		// the cycles that the request asked for have started: the request is met
		if err := s.cfg.Store.ClearRequest(ctx, term, *set.RunRequestedAt); err != nil {
			return err
		}
	}
	return s.reconcile(ctx, dbs, logs)
}

// runCycle works on a cycle of one database within the budget of the pass; the cycle ends with its report when every log has been audited.
func (s *Service) runCycle(ctx context.Context, term scheduler.Term, cy Cycle, logs []ledgerpub.LogRow, budget *int64) error {
	states, err := s.cfg.Store.LogStates(ctx, cy.Database)
	if err != nil {
		return err
	}
	byLog := map[int64]LogState{}
	for _, st := range states {
		byLog[st.LogID] = st
	}
	done := true
	for _, l := range logs {
		st, ok := byLog[l.ID]
		if !ok || st.Cycle != cy.Cycle {
			// the first look at this log in this cycle: its progress starts again; its last finding, its high-water mark and its unacknowledged altered
			// finding stay
			st.LogID, st.Database, st.Origin, st.Kind, st.Group = l.ID, l.Database, l.Origin, l.Kind, l.ShardGroupID
			st.Cycle, st.StageADone, st.NextHeight, st.Compared, st.Done, st.Document = cy.Cycle, false, 0, 0, false, nil
			st.AuditSize, st.AuditRoot, st.AuditPos, st.AuditFrontier = 0, nil, 0, nil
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
		st, err := s.auditLog(ctx, term, l, st, budget)
		if err != nil {
			return err
		}
		byLog[l.ID] = st
		if !st.Done {
			done = false
		}
	}
	if !done {
		return nil
	}
	// every log has been audited in this cycle: the report
	rep := api.LedgerCheckReport{DatabaseName: cy.Database, Kind: api.CheckKindPublication, Source: cy.Source, Result: api.CheckOK,
		StartedAt: *cy.StartedAt, FinishedAt: s.now(), Publication: &api.LedgerPublicationCheck{Logs: []api.LedgerPublicationLogCheck{}, NotProved: NotProvedByAudit}}
	worst := FindingNone
	incomplete := false
	counts := map[string]int{}
	for _, l := range logs {
		st := byLog[l.ID]
		eff := st.Finding
		if st.AlteredDetail != "" {
			eff = FindingAltered
		}
		var lc api.LedgerPublicationLogCheck
		if json.Unmarshal(st.Document, &lc) != nil {
			lc = api.LedgerPublicationLogCheck{Origin: l.Origin, Kind: l.Kind, ShardGroupID: l.ShardGroupID, Result: api.CheckIncomplete, Finding: eff, Checked: []string{}, NotChecked: []string{},
				Problems: []api.LedgerCheckProblem{{Code: "report_unreadable", Result: api.CheckIncomplete, Detail: "the stored result of this log could not be read"}}}
		}
		rep.Publication.Logs = append(rep.Publication.Logs, lc)
		if lc.Result == api.CheckIncomplete {
			incomplete = true // a log that was audited incompletely (an acknowledgement overtook it) is not a pass, whatever its finding
		}
		counts[eff]++
		if rank(eff) > rank(worst) {
			worst = eff
		}
	}
	switch worst {
	case FindingAltered:
		rep.Result = api.CheckFailed
	case FindingUnreadable, FindingBehind:
		rep.Result = api.CheckIncomplete
	}
	if incomplete && rep.Result == api.CheckOK {
		rep.Result = api.CheckIncomplete
	}
	rep.Summary = fmt.Sprintf("%d log(s) audited: %d intact, %d altered, %d behind the database, %d could not be read", len(logs), counts[FindingNone], counts[FindingAltered], counts[FindingBehind], counts[FindingUnreadable])
	stored, err := s.cfg.Reports.Put(ctx, term, rep)
	if err != nil {
		return err
	}
	if err := s.cfg.Store.FinishCycle(ctx, term, cy.Database, cy.Cycle, s.now(), rep.Result, stored.ID); err != nil {
		return err
	}
	if err := s.cfg.Reports.Prune(ctx, term, cy.Database, MaxReports); err != nil {
		s.log.Warn("pruning the old reports of the audit failed", "database", cy.Database, "error", err)
	}
	s.cycles.Add(1)
	return nil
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
	// stop says that stage B has nothing to compare for this log (it is stopped, or names no shard group): the log is finished with what stage A found.
	stop bool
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
	s = (anchor.Redactor{}).Clean(s, 300)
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
		// an altered finding stays until it is acknowledged, whatever a later audit found; the other findings are those of the last audit and are raised beside it
		if st.AlteredDetail != "" {
			out = append(out, wanted{AlertAltered, subject(st), "critical", "The published ledger was altered: " + st.AlteredDetail + " The publication no longer matches the database or itself; do not trust it until the cause is known. The alert stays until an administrator acknowledges it."})
		}
		switch st.Finding {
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
func (s *Service) reconcile(ctx context.Context, _ []string, logs []ledgerpub.LogRow) error {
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
	var cur []LogState
	for _, st := range states {
		// the alerts follow the logs that exist (and a log that vanished with a finding), not the databases that have the ledger on now: switching the ledger
		// off does not clear an altered finding
		if live[st.LogID] || st.AlteredDetail != "" {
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
	acks, err := s.cfg.Store.Acks(ctx, 200)
	if err != nil {
		return out, err
	}
	lastAck := map[string]AckRecord{}
	for _, a := range acks {
		if _, ok := lastAck[a.Database]; !ok {
			lastAck[a.Database] = a
		}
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
		if a, ok := lastAck[db]; ok {
			at, by, why := a.At, a.By, a.Reason
			d.LastAcknowledgedAt, d.LastAcknowledgedBy, d.LastAcknowledgedReason = &at, &by, &why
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
			if st.AlteredDetail != "" {
				d.Altered++
			}
			switch st.Finding {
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
		if *in.IntervalSeconds < int(MinInterval/time.Second) || *in.IntervalSeconds > int(MaxInterval/time.Second) {
			return api.LedgerPublicationAudit{}, problem.Validation("The request is invalid.", problem.FieldError{Field: "/intervalSeconds", Message: "must be from 300 (5 minutes) to 604800 (7 days)", Code: "range"})
		}
		d := time.Duration(*in.IntervalSeconds) * time.Second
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

// Acknowledge is acknowledgeLedgerPublicationAlteration: an administrator accepts the publication of a database (of one chain log when group is given) as
// it is now. The unacknowledged altered findings are cleared, so their critical alerts end, and the high-water marks are reset, so the next audit takes the
// publication as it is then for the baseline. What was acknowledged (who, when, why, the finding and the old mark) is stored and written as a report, and the
// state shows the newest. It asks for an audit at once. It repairs nothing. For a database that was restored or whose chain was replaced it is the second
// step, after the new epoch (acknowledgeLedgerDivergence) closed the old log: the audit does not compare a stopped log with the database.
func (s *Service) Acknowledge(ctx context.Context, db string, group *int32, reason, by string) (api.LedgerPublicationAudit, error) {
	reason = strings.TrimSpace(reason)
	if n := utf8.RuneCountInString(reason); n < 1 || n > 200 {
		return api.LedgerPublicationAudit{}, problem.Validation("The request is invalid.", problem.FieldError{Field: "/reason", Message: "give a reason of 1 to 200 characters", Code: "range"})
	}
	term, ok := s.cfg.Term()
	if !ok {
		return api.LedgerPublicationAudit{}, problem.New(problem.ServiceUnavailable, "This server holds no term as the manager leader now; try again.").WithRetryAfter(5)
	}
	now := s.now()
	acks, err := s.cfg.Store.Acknowledge(ctx, term, db, group, by, reason, now)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return api.LedgerPublicationAudit{}, problem.New(problem.Conflict, "No log of this database has an altered finding that waits for an acknowledgement.")
		}
		return api.LedgerPublicationAudit{}, deposedProblem(err)
	}
	// a log that vanished from the publication has nothing left to audit once its finding is accepted
	logs, err := s.cfg.Pub.Logs(ctx)
	if err != nil {
		return api.LedgerPublicationAudit{}, err
	}
	live := map[int64]bool{}
	for _, l := range logs {
		live[l.ID] = true
	}
	var gone []int64
	for _, a := range acks {
		if !live[a.LogID] {
			gone = append(gone, a.LogID)
		}
	}
	if err := s.cfg.Store.DeleteLogs(ctx, term, gone); err != nil {
		return api.LedgerPublicationAudit{}, deposedProblem(err)
	}
	// The acknowledgement is recorded; its report is written now, and written again by the next pass when this fails (the records without a report are what a
	// pass looks for), so a failure between the two never leaves an acknowledgement that the history does not show.
	if err := s.reportAcks(ctx, term, acks); err != nil {
		s.log.Warn("the report of an acknowledgement could not be written; the next pass writes it", "error", err)
	}
	if err := s.cfg.Store.RequestRun(ctx, term, s.now()); err != nil {
		return api.LedgerPublicationAudit{}, deposedProblem(err)
	}
	return s.Status(ctx)
}

// reportAcks writes the report of each acknowledgement (the logs that one call acknowledged are one report) and links the records to it.
func (s *Service) reportAcks(ctx context.Context, term scheduler.Term, acks []AckRecord) error {
	type key struct {
		db, by, reason string
		at             time.Time
	}
	groups := map[key][]AckRecord{}
	var order []key
	for _, a := range acks {
		k := key{a.Database, a.By, a.Reason, a.At}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], a)
	}
	var first error
	for _, k := range order {
		list := groups[k]
		rep := api.LedgerCheckReport{DatabaseName: k.db, Kind: api.CheckKindPublication, Source: api.CheckSourceAcknowledged, Result: api.CheckIncomplete, StartedAt: k.at, FinishedAt: k.at,
			Summary:     fmt.Sprintf("%d altered finding(s) acknowledged by %s: %s (this is not an audit result; the next audit takes the publication as it is now for the baseline)", len(list), clean(k.by), clean(k.reason)),
			Publication: &api.LedgerPublicationCheck{Logs: []api.LedgerPublicationLogCheck{}, NotProved: NotProvedByAudit}}
		var ids []int64
		for _, a := range list {
			ids = append(ids, a.ID)
			rep.Publication.Acknowledgements = append(rep.Publication.Acknowledgements, api.LedgerAuditAcknowledgement{Origin: a.Origin, ShardGroupID: a.Group, By: a.By, At: a.At, Reason: a.Reason, Finding: a.Finding, OldHighSize: a.OldHighSize})
		}
		stored, err := s.cfg.Reports.Put(ctx, term, rep)
		if err == nil {
			err = s.cfg.Store.LinkAcks(ctx, term, ids, stored.ID)
		}
		if err != nil && first == nil {
			first = err
		}
	}
	return first
}

// repairAckReports writes the reports of the acknowledgements that have none.
func (s *Service) repairAckReports(ctx context.Context, term scheduler.Term) error {
	missing, err := s.cfg.Store.UnreportedAcks(ctx)
	if err != nil || len(missing) == 0 {
		return err
	}
	return s.reportAcks(ctx, term, missing)
}

// checkSchema makes a pass fail with a clear error, once per pass, when the tables are not in the form this version reads.
func (s *Service) checkSchema(ctx context.Context) error {
	if s.schemaOK.Load() {
		return nil
	}
	if err := s.cfg.Store.Check(ctx); err != nil {
		return err
	}
	s.schemaOK.Store(true)
	return nil
}

// handleVanished deals with the states of logs that are no longer in the publication. When the database itself is gone (it is not in the catalogue of
// databases, which is not a table of the publication), its state, its mark and its reports go with it. When the database still exists, a log that vanished
// is the wipe that the mark is there to catch: the state stays, with a sticky altered finding and the critical alert, until an administrator acknowledges it.
func (s *Service) handleVanished(ctx context.Context, term scheduler.Term, logs []ledgerpub.LogRow) error {
	live := map[int64]bool{}
	for _, l := range logs {
		live[l.ID] = true
	}
	states, err := s.cfg.Store.LogStates(ctx, "")
	if err != nil {
		return err
	}
	var gone []int64
	dropped := map[string]bool{}
	now := s.now()
	for _, st := range states {
		if live[st.LogID] {
			continue
		}
		exists := true
		if s.cfg.DatabaseExists != nil {
			if exists, err = s.cfg.DatabaseExists(ctx, st.Database); err != nil {
				return err
			}
		}
		if !exists {
			gone = append(gone, st.LogID)
			dropped[st.Database] = true
			continue
		}
		if st.AlteredDetail == "" {
			if _, err := s.cfg.Store.RaiseAltered(ctx, term, st.LogID, st.AckEpoch, fmt.Sprintf("the log %s is no longer in the publication: its row was deleted from kingres_cp%s (publication_log_missing)", st.Origin, verifiedText(st.HighSize)), now); err != nil {
				return err
			}
		}
	}
	if err := s.cfg.Store.DeleteLogs(ctx, term, gone); err != nil {
		return err
	}
	for db := range dropped {
		if err := s.cfg.Reports.Prune(ctx, term, db, 0); err != nil {
			s.log.Warn("removing the reports of a dropped database failed", "database", db, "error", err)
		}
	}
	return nil
}

func verifiedText(high int64) string {
	if high <= 0 {
		return ""
	}
	return fmt.Sprintf(", and an earlier audit had verified %d leaves of it", high)
}
