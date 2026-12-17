// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package archmon is the monitor of the WAL archive and of the WAL summarizer (design 9.1a, 9.4, 9.5). One pass looks at every instance of this server that has the
// backup block: it keeps summarize_wal on only where the role file says primary (so that no promotion ever waits for a summarizer), measures the archive against the
// settings, raises and clears the alerts, writes the local alarm file that exists when the leader cannot record anything, and, when the administrator allowed it, takes
// the automatic exit before the WAL file system fills. The monitor never changes the archive by itself except through that exit, and it needs no system database.
package archmon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/abandon"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
)

// The alert kinds the monitor owns (design 23). archiveAbandoned and summarizerStopped belong to the journal (package abandon).
const (
	AlertArchiveBehind      = "archiveBehind"
	AlertArchiveBehindCrit  = "archiveBehindCritical"
	AlertArchiveFailing     = "archiveFailing"
	AlertArchiveWalDiskLow  = "archiveWalDiskLow"
	AlertArchiveStuck       = "archiveStuck"
	AlertSummarizerBehind   = "summarizerBehind"
	AlertSummarizerCritical = "summarizerBehindCritical"
	AlertSummarizerStandby  = "summarizerOnStandby"
	AlertRestartPending     = "backupRestartPending"
	AlertAwaitingGroup      = "archiveAwaitingGroup"
)

// Kinds are the alert kinds a pass raises and clears.
var Kinds = []string{AlertArchiveBehind, AlertArchiveBehindCrit, AlertArchiveFailing, AlertArchiveWalDiskLow, AlertArchiveStuck, AlertSummarizerBehind, AlertSummarizerCritical, AlertSummarizerStandby, AlertRestartPending, AlertAwaitingGroup}

// FailingCriticalPasses is how many passes in a row the archiver must have been failing for the alert archiveFailing to become critical.
const FailingCriticalPasses = 3

// Instances is what the monitor needs of the instance manager.
type Instances interface {
	RoleOf(id int) (instance.Role, bool, error)
	Settings(id int) (instance.ManagedSettings, error)
	UpdateManaged(ctx context.Context, id int, f func(*instance.ManagedSettings) error) error
	Reload(ctx context.Context, id int) error
	DataDir(id int) (string, error)
}

// Finding is one condition a pass found.
type Finding struct {
	Kind, Severity, Subject, Message string
}

// Action is something the pass did to an instance.
type Action struct {
	Instance int
	// What is "summarizer-on", "summarizer-off", "abandon" or "summaries-off".
	What string
}

// RestartItem is the pending restart of one instance.
type RestartItem struct {
	Instance int
	Group    int32
	Role     string
	// ArchivePending is true while archive_mode waits for the restart; Pending lists every setting that waits.
	ArchivePending bool
	Pending        []string
	// BehindSegments and LastSuccessUnix are the numbers of the archive of the instance (see restartcard.Item).
	BehindSegments  int
	LastSuccessUnix int64
}

// Report is the result of one pass.
type Report struct {
	Findings []Finding
	Actions  []Action
	// Restarts says, for every running instance, what waits for its restart (design 9.3): the restart card is built from them.
	Restarts []RestartItem
	// Unread lists the instances whose state could not be read in this pass: their alerts are left as they are.
	Unread []int
	// Errors are the problems of the pass that did not stop it.
	Errors []error
}

// Monitor runs the passes of one server.
type Monitor struct {
	// Host names the server in the subjects of the alerts.
	Host string
	// DataDir is the data directory of kingresd (the state files, the journal and the alarm file).
	DataDir   string
	Instances Instances
	Reader    Reader
	// IDs lists the instances of this server.
	IDs func() []int
	// Settings gives the settings in force on this server (the document with the server's overrides).
	Settings func(ctx context.Context) (settings.Settings, error)
	// Alerts may be nil: the pass then writes only the local alarm.
	Alerts partsched.Alerts
	// Disk measures the file system of a path (default repo.StatFS); Helpers lists the ages of the running helpers of an instance (default HelperAges).
	Disk    func(path string) (total, free uint64, err error)
	Helpers func(id int, now time.Time) []time.Duration
	Now     func() time.Time
	Log     *slog.Logger

	mu   sync.Mutex
	memo map[int]*memo
}

// AwaitGroupCriticalAfter is how long an archive may wait for its group (state awaitGroup) before its alert is critical.
var AwaitGroupCriticalAfter = 15 * time.Minute

type memo struct {
	failStreak int
	prevReady  int
	awaitSince time.Time // since when the archive of the instance waits for its group (zero: it does not)
	seen       bool
}

func (mo *Monitor) now() time.Time {
	if mo.Now != nil {
		return mo.Now()
	}
	return time.Now()
}

func (mo *Monitor) log() *slog.Logger {
	if mo.Log != nil {
		return mo.Log
	}
	return slog.Default()
}

func (mo *Monitor) subject(id int) string {
	return SubjectOf(mo.Host, id)
}

func (mo *Monitor) memoOf(id int) *memo {
	if mo.memo == nil {
		mo.memo = map[int]*memo{}
	}
	m := mo.memo[id]
	if m == nil {
		m = &memo{}
		mo.memo[id] = m
	}
	return m
}

// WantSummarize is the one rule of design 9.1a: the summarizer runs only in the instance whose role file says primary, whose archive is active, and for which the
// administrator has not switched the summaries off.
func WantSummarize(role instance.Role, st archive.State) bool {
	return role.Role == instance.RolePrimary && st.State == archive.StateActive && !st.SummariesOff
}

// Pass runs one pass over the instances of this server and returns what it found and did.
func (mo *Monitor) Pass(ctx context.Context) (Report, error) {
	mo.mu.Lock()
	defer mo.mu.Unlock()
	var rep Report
	cfg, err := mo.Settings(ctx)
	if err != nil {
		return rep, fmt.Errorf("the backup settings: %w", err)
	}
	ids := mo.IDs()
	sort.Ints(ids)
	for _, id := range ids {
		blk, err := mo.Instances.Settings(id)
		if err != nil {
			rep.Errors = append(rep.Errors, fmt.Errorf("instance %d: %w", id, err))
			continue
		}
		if blk.Backup == nil || blk.Backup.Off {
			continue
		}
		mo.instance(ctx, cfg, id, blk.Backup, &rep)
	}
	if err := mo.alarm(rep); err != nil {
		rep.Errors = append(rep.Errors, err)
	}
	if mo.Alerts != nil {
		if err := mo.publish(ctx, rep); err != nil {
			rep.Errors = append(rep.Errors, err)
		}
	}
	return rep, nil
}

func (mo *Monitor) instance(ctx context.Context, cfg settings.Settings, id int, blk *instance.BackupBlock, rep *Report) {
	now := mo.now()
	subj := mo.subject(id)
	role, _, err := mo.Instances.RoleOf(id)
	if err != nil {
		// an unreadable role file is never read as primary (FO-09): the summarizer is turned off, which can never hold a promotion
		role = instance.Role{Role: instance.RoleUnknown}
		rep.Errors = append(rep.Errors, fmt.Errorf("instance %d: %w", id, err))
	}
	st, serr := archive.ReadState(archive.StatePath(mo.DataDir, false, id))
	if serr != nil {
		rep.Errors = append(rep.Errors, fmt.Errorf("instance %d: the state file: %w", id, serr))
		rep.Unread = append(rep.Unread, id)
		return
	}
	mm := mo.memoOf(id)
	want := WantSummarize(role, st)

	rd, rerr := mo.Reader.Read(ctx, id, role.Role == instance.RolePrimary)
	running := rerr == nil
	if rerr != nil {
		if !errors.Is(rerr, ErrNotRunning) {
			rep.Errors = append(rep.Errors, fmt.Errorf("instance %d: %w", id, rerr))
		}
		rep.Unread = append(rep.Unread, id) // nothing was measured: what is open stays open
	}

	// the flip: the file first, then the running value (a reload is a signal, not a restart)
	wasOn := blk.Summarize || (running && rd.SummarizeOn)
	if blk.Summarize != want || (running && rd.SummarizeOn != want) {
		if blk.Summarize != want {
			err := mo.Instances.UpdateManaged(ctx, id, func(s *instance.ManagedSettings) error {
				if s.Backup != nil {
					b := *s.Backup
					b.Summarize = want
					s.Backup = &b
				}
				return nil
			})
			if err != nil {
				rep.Errors = append(rep.Errors, fmt.Errorf("instance %d: the managed settings: %w", id, err))
			}
		}
		if err := mo.Instances.Reload(ctx, id); err != nil && !errors.Is(err, instance.ErrNotRunning) {
			rep.Errors = append(rep.Errors, fmt.Errorf("instance %d: reload: %w", id, err))
		}
		what := "summarizer-off"
		if want {
			what = "summarizer-on"
		}
		rep.Actions = append(rep.Actions, Action{Instance: id, What: what})
	}
	if !want && wasOn && role.Role != instance.RolePrimary {
		rep.Findings = append(rep.Findings, Finding{AlertSummarizerStandby, "warning", subj,
			fmt.Sprintf("Instance %d on server %s is not a primary and had the WAL summarizer on; it was reloaded off, so that a promotion never waits for the summarizer.", id, mo.Host)})
	}
	if !running {
		// a stopped instance is not waiting for its group: the wait starts again when it runs (review of pull request #93)
		mm.awaitSince = time.Time{}
		return
	}

	archivePending := slices.Contains(rd.PendingRestart, "archive_mode")
	rep.Restarts = append(rep.Restarts, RestartItem{Instance: id, Group: role.Group, Role: role.Role, ArchivePending: archivePending, Pending: rd.PendingRestart})
	if archivePending {
		rep.Findings = append(rep.Findings, Finding{AlertRestartPending, "info", subj,
			fmt.Sprintf("Archiving of instance %d on server %s waits for a restart of the instance (archive_mode is read at a restart); the restart also takes: %s. Nothing restarts by itself.", id, mo.Host, otherNames(rd.PendingRestart))})
	}

	dataDir, derr := mo.Instances.DataDir(id)
	if derr != nil {
		rep.Errors = append(rep.Errors, fmt.Errorf("instance %d: %w", id, derr))
		return
	}
	ready, rerr2 := ReadyCount(dataDir)
	if rerr2 != nil {
		rep.Errors = append(rep.Errors, fmt.Errorf("instance %d: %w", id, rerr2))
		ready = 0
	}
	// the numbers of the metrics: what waits, and when the archiver last succeeded
	if n := len(rep.Restarts); n > 0 && rep.Restarts[n-1].Instance == id {
		rep.Restarts[n-1].BehindSegments = ready
		if rd.Archiver.LastArchivedTime != nil {
			rep.Restarts[n-1].LastSuccessUnix = rd.Archiver.LastArchivedTime.Unix()
		}
	}
	used := mo.walPercent(dataDir, ready, rep, id)
	a := cfg.Archive
	if st.State == archive.StateAwaitGroup && ready > 0 {
		// the state awaitGroup refuses every segment until the catalog names the group of the instance (archive.StateAwaitGroup): the WAL stays in pg_wal, which is why
		// the archive does not move, and it ends by itself at the next lease round once the group is known. A group that is never named would fill pg_wal until PostgreSQL
		// stops, so the alert becomes critical after AwaitGroupCriticalAfter or when the WAL file system passes the critical level of the archive.
		if mm.awaitSince.IsZero() {
			mm.awaitSince = now
		}
		sev, why := "warning", ""
		if now.Sub(mm.awaitSince) >= AwaitGroupCriticalAfter {
			sev, why = "critical", fmt.Sprintf(" It has waited for %s.", now.Sub(mm.awaitSince).Round(time.Minute))
		} else if used >= a.BehindCritPercent {
			sev, why = "critical", fmt.Sprintf(" The WAL file system is %d%% full.", used)
		}
		rep.Findings = append(rep.Findings, Finding{AlertAwaitingGroup, sev, subj,
			fmt.Sprintf("The archive of instance %d on server %s waits for its shard group (state awaitGroup): the catalog has not named the group yet, so %d WAL segments stay in pg_wal and nothing is archived.%s It goes on by itself when the group is known; if it does not, check that the instance is in the catalog (kingres.node) and that this server holds a lease round (kingresd asks again every few minutes and at its start).", id, mo.Host, ready, why)})
	} else {
		mm.awaitSince = time.Time{}
	}

	switch {
	case ready >= a.BehindCritSegments || (ready > 0 && used >= a.BehindCritPercent):
		rep.Findings = append(rep.Findings, Finding{AlertArchiveBehindCrit, "critical", subj,
			fmt.Sprintf("The archive of instance %d on server %s is far behind: %d segments wait to be archived and the WAL file system is %d%% full. %s", id, mo.Host, ready, used, failureText(rd.Archiver))})
	case ready >= a.BehindWarnSegments || (ready > 0 && used >= a.BehindWarnPercent):
		rep.Findings = append(rep.Findings, Finding{AlertArchiveBehind, "warning", subj,
			fmt.Sprintf("The archive of instance %d on server %s is behind: %d segments wait to be archived and the WAL file system is %d%% full. %s", id, mo.Host, ready, used, failureText(rd.Archiver))})
	}
	if ready > 0 && used >= a.BehindCritPercent {
		rep.Findings = append(rep.Findings, Finding{AlertArchiveWalDiskLow, "critical", subj,
			fmt.Sprintf("The WAL file system of instance %d on server %s is %d%% full and %d segments wait to be archived: the archive explains it.", id, mo.Host, used, ready)})
	}
	if rd.Archiver.Failing() {
		mm.failStreak++
		sev := "warning"
		if mm.failStreak >= FailingCriticalPasses {
			sev = "critical"
		}
		rep.Findings = append(rep.Findings, Finding{AlertArchiveFailing, sev, subj,
			fmt.Sprintf("The archiver of instance %d on server %s is failing (%d failures so far). %s", id, mo.Host, rd.Archiver.FailedCount, failureText(rd.Archiver))})
	} else {
		mm.failStreak = 0
	}
	hf := mo.Helpers
	if hf == nil {
		hf = HelperAges
	}
	limit := time.Duration(a.HelperDeadlineSecs) * time.Second
	for _, age := range hf(id, now) {
		if age > limit {
			rep.Findings = append(rep.Findings, Finding{AlertArchiveStuck, "warning", subj,
				fmt.Sprintf("A helper process of instance %d on server %s has run for %s, longer than its deadline: a mount that does not answer is the usual cause.", id, mo.Host, age.Round(time.Second))})
			break
		}
	}
	summBehind := 0
	if rd.Summarizer != nil && rd.SegmentBytes > 0 {
		summBehind = int(rd.Summarizer.BehindBytes / rd.SegmentBytes)
		switch {
		case summBehind >= cfg.Summarizer.BehindCritSegments:
			rep.Findings = append(rep.Findings, Finding{AlertSummarizerCritical, "critical", subj,
				fmt.Sprintf("The WAL summarizer of instance %d on server %s is %d segments behind: WAL is not removed until it is summarized, so it fills pg_wal.", id, mo.Host, summBehind)})
		case summBehind >= cfg.Summarizer.BehindWarnSegments:
			rep.Findings = append(rep.Findings, Finding{AlertSummarizerBehind, "warning", subj,
				fmt.Sprintf("The WAL summarizer of instance %d on server %s is %d segments behind.", id, mo.Host, summBehind)})
		}
	}

	// the optional automatic exit (B-k): the file system of pg_wal is at the level, and the backlog is not shrinking
	if a.AutoAbandonPercent > 0 && used >= a.AutoAbandonPercent && ready > 0 && mm.seen && ready >= mm.prevReady {
		mo.autoExit(ctx, id, st, used, rd.Summarizer != nil && summBehind >= cfg.Summarizer.BehindCritSegments, rep)
	}
	mm.prevReady, mm.seen = ready, true
}

// autoExit takes the exit of the automatic level: the summaries first when the summarizer is the one that holds the WAL back, the abandon of the archive otherwise.
func (mo *Monitor) autoExit(ctx context.Context, id int, st archive.State, used int, summarizerHolds bool, rep *Report) {
	req := abandon.Request{Instance: id, Actor: "kingresd", Auto: true, Percent: used}
	now := mo.now()
	if summarizerHolds && !st.SummariesOff {
		req.Reason = fmt.Sprintf("the WAL file system reached %d%% and the WAL summarizer holds the WAL back", used)
		if _, did, err := abandon.SummariesOff(ctx, mo.Instances, mo.DataDir, req, now); err != nil {
			rep.Errors = append(rep.Errors, fmt.Errorf("instance %d: the automatic exit: %w", id, err))
		} else if did {
			rep.Actions = append(rep.Actions, Action{Instance: id, What: "summaries-off"})
		}
		return
	}
	req.Reason = fmt.Sprintf("the WAL file system reached %d%% and the archive does not drain", used)
	if _, did, err := abandon.Archive(ctx, mo.Instances, mo.DataDir, req, now); err != nil {
		rep.Errors = append(rep.Errors, fmt.Errorf("instance %d: the automatic exit: %w", id, err))
	} else if did {
		rep.Actions = append(rep.Actions, Action{Instance: id, What: "abandon"})
	}
}

func (mo *Monitor) walPercent(dataDir string, ready int, rep *Report, id int) int {
	dir, err := WalDir(dataDir)
	if err != nil {
		rep.Errors = append(rep.Errors, fmt.Errorf("instance %d: pg_wal: %w", id, err))
		return 0
	}
	disk := mo.Disk
	if disk == nil {
		disk = func(p string) (uint64, uint64, error) {
			fi, err := repo.StatFS(p)
			return fi.TotalBytes, fi.FreeBytes, err
		}
	}
	total, free, err := disk(dir)
	if err != nil || total == 0 {
		if err != nil {
			rep.Errors = append(rep.Errors, fmt.Errorf("instance %d: the WAL file system: %w", id, err))
		}
		return 0
	}
	return int((total - free) * 100 / total)
}

func failureText(a ArchiverStat) string {
	if a.LastFailedWAL == "" {
		return ""
	}
	return "The last failure was on " + a.LastFailedWAL + "."
}

// alarm writes <data-dir>/backup/alarm.json with the critical findings of the pass, or removes it when there are none: the local alarm exists when the leader cannot
// record anything (design 9.4).
func (mo *Monitor) alarm(rep Report) error {
	p := AlarmPath(mo.DataDir)
	var crit []Finding
	for _, f := range rep.Findings {
		if f.Severity == "critical" {
			crit = append(crit, f)
		}
	}
	if len(crit) == 0 {
		if len(rep.Unread) > 0 {
			return nil // the pass could not see everything: the alarm stays as it is
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	b, err := json.MarshalIndent(Alarm{At: mo.now().UTC(), Host: mo.Host, Findings: crit}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".alarm-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

// Alarm is the content of the local alarm file.
type Alarm struct {
	At       time.Time `json:"at"`
	Host     string    `json:"host"`
	Findings []Finding `json:"findings"`
}

// AlarmPath is the local alarm file that kingres-cli backup status --local prints.
func AlarmPath(dataDir string) string { return filepath.Join(dataDir, "backup", "alarm.json") }

// SubjectOf names the alert subject of an instance of a server (design 23).
func SubjectOf(host string, id int) string {
	return fmt.Sprintf("server:%s|aspect:instance:%d", api.SubjectEscape(host), id)
}

// publish raises what the pass found and clears the open alerts of its kinds that it no longer justifies, except for an instance that it could not read.
func (mo *Monitor) publish(ctx context.Context, rep Report) error {
	return Publish(ctx, mo.Alerts, mo.Host, mo.IDs(), rep)
}

// Publish is the rule of publish for the report of a server that is not this one: ids are all the instances of the server (an alert of any other subject is not the
// server's to clear).
func Publish(ctx context.Context, alerts partsched.Alerts, host string, ids []int, rep Report) error {
	want := map[partsched.OpenAlert]Finding{}
	for _, f := range rep.Findings {
		want[partsched.OpenAlert{Kind: f.Kind, Subject: f.Subject}] = f
	}
	open, err := alerts.Open(ctx, Kinds)
	if err != nil {
		return fmt.Errorf("reading the open alerts: %w", err)
	}
	unread := map[string]bool{}
	for _, id := range rep.Unread {
		unread[SubjectOf(host, id)] = true
	}
	keys := make([]partsched.OpenAlert, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Kind+keys[i].Subject < keys[j].Kind+keys[j].Subject })
	var first error
	for _, k := range keys {
		f := want[k]
		if err := alerts.Raise(ctx, f.Kind, f.Severity, f.Subject, f.Message); err != nil && first == nil {
			first = err
		}
	}
	mine := map[string]bool{}
	for _, id := range ids {
		mine[SubjectOf(host, id)] = true
	}
	for _, a := range open {
		if _, ok := want[a]; ok || unread[a.Subject] || !mine[a.Subject] {
			continue
		}
		if err := alerts.Clear(ctx, a.Kind, a.Subject); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// otherNames lists the settings that wait for a restart besides archive_mode, for the text of the alert and of the card.
func otherNames(pending []string) string {
	var o []string
	for _, n := range pending {
		if n != "archive_mode" {
			o = append(o, n)
		}
	}
	if len(o) == 0 {
		return "no other staged change"
	}
	return strings.Join(o, ", ")
}
