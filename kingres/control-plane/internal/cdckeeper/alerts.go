// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package cdckeeper is the keeper of the permanent mirror (design phase 25, sections 18 and 21): the pass of the manager leader that audits the guard of every mirror, raises
// and clears the alerts, counts what it saw, and the operations that make the guard again (the repair, and the making of it on a server that was added). It reads the
// records and the nodes through small interfaces, so that it is tested without a cluster. A pass never calls a source: that is the observer of the source's own goroutine
// (a later increment), which publishes its result in the facts.
package cdckeeper

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

// The alerts the keeper raises (a subset of section 21: the others need the runner and the observers, which come with them).
const (
	AlertBehind            = "cdcBehind"
	AlertRetentionLost     = "cdcRetentionLost"
	AlertBroken            = "cdcBroken"
	AlertTableBlocked      = "cdcTableBlocked"
	AlertGuardBroken       = "mirrorGuardBroken"
	AlertReferenceWritable = "cdcReferenceWritable"
	AlertSecretUnsealed    = "cdcSecretUnsealed"
	AlertSlotBehind        = "cdcSlotBehind"
	AlertRetentionRisk     = "cdcRetentionRisk"
	AlertConnectionHint    = "cdcConnectionHint"
	AlertStructureChanged  = "cdcStructureChanged"
	AlertRunnerFailing     = "cdcRunnerFailing"
	AlertCutoverBlocked    = "cdcCutoverBlocked"
	AlertPackageMissing    = "cdcPackageMissing"
)

// AlertKinds are the kinds that Reconcile closes when the pass does not say them.
var AlertKinds = []string{AlertBehind, AlertRetentionLost, AlertBroken, AlertTableBlocked, AlertGuardBroken, AlertReferenceWritable, AlertSecretUnsealed, AlertSlotBehind, AlertRetentionRisk, AlertConnectionHint, AlertStructureChanged, AlertRunnerFailing, AlertCutoverBlocked, AlertPackageMissing}

// FailingCodes are the codes of a paused mirror that the system set because something failed and no restart cures it (cdcrun.Classify, the restart limit); the keeper raises
// cdcRunnerFailing for them. A pause that an administrator asked for, or the pause before a blocked table, is not among them.
var FailingCodes = map[string]bool{
	"runner_failing": true, "target_data_error": true, "target_structure_error": true, "plan_error": true, "schema_history_failed": true, "unrepresentable_value": true, "conversion_failed": true, "zero_date_in_key": true,
	"row_too_large": true, "bad_start": true, "property_rejected": true, "runner_incompatible": true, "conversion_selftest_failed": true, "driver_digest_mismatch": true,
	"peer_refused": true, "signal_refused": true, "unknown_frame": true, "bad_frame": true, "anonymous_transaction": true,
}

// CriticalLagFactor times lagWarnSeconds is the critical lag.
const CriticalLagFactor = 10

// Condition is one alert that must be open now.
type Condition struct{ Kind, Severity, Subject, Message string }

// BlockedTable is a table that is blocked, with the code.
type BlockedTable struct{ Schema, Name, Code string }

// MirrorFacts is what the pass read of one mirror.
type MirrorFacts struct {
	ID          int64
	Name        string
	State       string
	StateDetail string
	Blocked     []BlockedTable
	// Guard are the findings of the audit; the reference tables' are in the table list of ReferenceTables.
	Guard []cdcguard.Finding
	// ReferenceTables are the "schema.name" of the mirror's reference tables (P25-16).
	ReferenceTables []string
	// GuardRead is false when the audit could not read a node: no guard alert is changed for the mirror then.
	GuardRead bool
	// LagSeconds is negative while it is not measured.
	LagSeconds float64
	// CutoverCode is the code that the open cutover of the mirror stopped with (cutover_not_level, verification_failed, fk_unresolved, ...); empty when it waits for nothing.
	CutoverCode string
	// Observed is what the observer of the source read (PostgreSQL: its slot); nil: the source was not observed in this pass, and no observer alert is changed.
	Observed *Observation
}

// Observation is what an observer of a source publishes for the keeper (design sections 11 and 21). A negative number is "not measured".
type Observation struct {
	// SlotRetainedBytes is the WAL that the slot holds back at the source, and MaxRetainedBytes is cdc.maxRetainedWalBytes (the cap of phase 24's R8).
	SlotRetainedBytes, MaxRetainedBytes int64
	// HeadroomPercent is the headroom of the retention in percent of the source's retention (section 11); negative: not measured.
	HeadroomPercent float64
	// ConnectionHint is set when a server was added after the mirror started, so the source's firewall may need the address of the new server (section 22).
	ConnectionHint bool
}

// Levels of the observer alerts, from design section 21.
const (
	SlotWarnPercent      = 50
	SlotCriticalPercent  = 100
	RetentionWarnPercent = 50.0 // headroom under this: warning
	RetentionCritPercent = 20.0 // headroom under this: critical
)

// Snapshot is the input of a pass.
type Snapshot struct {
	Mirrors         []MirrorFacts
	UnsealedServers []string
	// PackageMissing are the servers that lack the package of change data capture while a mirror of a kind that needs it is active.
	PackageMissing []string
	LagWarnSeconds int
}

// MirrorSubject is the subject of an alert of a mirror.
func MirrorSubject(id int64) string { return fmt.Sprintf("mirror:%d", id) }

// TableSubject is the subject of an alert of a table of a mirror.
func TableSubject(id int64, table string) string { return fmt.Sprintf("mirror:%d|table:%s", id, table) }

func code(detail string) string {
	if i := strings.IndexAny(detail, " :"); i > 0 {
		return detail[:i]
	}
	return detail
}

// IsReferenceFinding says whether a finding is the one that decision P25-16 turns into cdcReferenceWritable: a write-capable grant on a reference table, or a member of
// pg_write_all_data on a mirror that has one (the privileges are all that binds a reference table).
func IsReferenceFinding(f cdcguard.Finding, referenceTables []string) bool {
	if len(referenceTables) == 0 {
		return false
	}
	switch f.Code {
	case cdcguard.FWriteAllDataMember:
		return true
	case cdcguard.FOtherCanWrite, cdcguard.FOwnerCanWrite, cdcguard.FPublicPrivilege:
		for _, r := range referenceTables {
			if f.Table == r {
				return true
			}
		}
	}
	return false
}

// EvaluateAlerts returns the alerts that must be open, sorted by kind and subject.
func EvaluateAlerts(s Snapshot) []Condition {
	var out []Condition
	add := func(kind, sev, subject, msg string) { out = append(out, Condition{kind, sev, subject, msg}) }
	for _, m := range s.Mirrors {
		ms := MirrorSubject(m.ID)
		if m.State == "broken" {
			c := code(m.StateDetail)
			if c == "position_lost" {
				add(AlertRetentionLost, "critical", ms, fmt.Sprintf("The mirror %s lost its position at the source: the tables have to be copied again.", m.Name))
			}
			add(AlertBroken, "critical", ms, fmt.Sprintf("The mirror %s is broken (%s).", m.Name, c))
		}
		if m.State == "cutover" && m.CutoverCode != "" {
			add(AlertCutoverBlocked, "warning", ms, fmt.Sprintf("The cutover of the mirror %s waits (%s); the page of the cutover says what to do.", m.Name, m.CutoverCode))
		}
		if m.State == "paused" && FailingCodes[code(m.StateDetail)] {
			add(AlertRunnerFailing, "warning", ms, fmt.Sprintf("The mirror %s is paused (%s) and does not go on by itself: %s", m.Name, code(m.StateDetail), strings.TrimSpace(strings.TrimPrefix(m.StateDetail, code(m.StateDetail)))))
		}
		for _, b := range m.Blocked {
			add(AlertTableBlocked, "warning", TableSubject(m.ID, b.Schema+"."+b.Name), fmt.Sprintf("The table %s.%s of the mirror %s is blocked (%s).", b.Schema, b.Name, m.Name, b.Code))
			if b.Code == "structure_changed" {
				add(AlertStructureChanged, "warning", TableSubject(m.ID, b.Schema+"."+b.Name), fmt.Sprintf("The table %s.%s of the source of the mirror %s changed its structure; re-snapshot it or exclude it.", b.Schema, b.Name, m.Name))
			}
		}
		if m.LagSeconds >= 0 && s.LagWarnSeconds > 0 && m.LagSeconds > float64(s.LagWarnSeconds) {
			sev := "warning"
			if m.LagSeconds > float64(s.LagWarnSeconds*CriticalLagFactor) {
				sev = "critical"
			}
			add(AlertBehind, sev, ms, fmt.Sprintf("The mirror %s is %.0f seconds behind its source.", m.Name, m.LagSeconds))
		}
		if o := m.Observed; o != nil {
			if o.MaxRetainedBytes > 0 && o.SlotRetainedBytes >= 0 {
				pct := o.SlotRetainedBytes * 100 / o.MaxRetainedBytes
				switch {
				case pct >= SlotCriticalPercent:
					add(AlertSlotBehind, "critical", ms, fmt.Sprintf("The slot of the mirror %s holds back %d percent of the allowed WAL at the source; at 100 percent the slot is dropped and the mirror is lost.", m.Name, pct))
				case pct >= SlotWarnPercent:
					add(AlertSlotBehind, "warning", ms, fmt.Sprintf("The slot of the mirror %s holds back %d percent of the allowed WAL at the source.", m.Name, pct))
				}
			}
			if o.HeadroomPercent >= 0 {
				switch {
				case o.HeadroomPercent < RetentionCritPercent:
					add(AlertRetentionRisk, "critical", ms, fmt.Sprintf("The mirror %s has %.0f percent of the source's log retention left; resume it or raise the retention at the source.", m.Name, o.HeadroomPercent))
				case o.HeadroomPercent < RetentionWarnPercent:
					add(AlertRetentionRisk, "warning", ms, fmt.Sprintf("The mirror %s has %.0f percent of the source's log retention left.", m.Name, o.HeadroomPercent))
				}
			}
			if o.ConnectionHint {
				add(AlertConnectionHint, "info", ms, fmt.Sprintf("A server was added after the mirror %s started: allow its address at the source's firewall.", m.Name))
			}
		}
		for _, f := range m.Guard {
			if IsReferenceFinding(f, m.ReferenceTables) {
				subj, what := ms, "a member of pg_write_all_data can write to the reference tables"
				if f.Table != "" {
					subj, what = TableSubject(m.ID, f.Table), "a role other than the applier can write to the reference table "+f.Table
				}
				add(AlertReferenceWritable, "warning", subj, fmt.Sprintf("Mirror %s: %s. A reference table is protected only by its privileges (no trigger can be made on it).", m.Name, what))
				if f.Code != cdcguard.FWriteAllDataMember {
					continue
				}
			}
			subj := ms
			if f.Table != "" {
				subj = TableSubject(m.ID, f.Table)
			}
			add(AlertGuardBroken, "critical", subj, fmt.Sprintf("The write guard of the mirror %s is broken: %s.", m.Name, f.Code))
		}
	}
	for _, srv := range s.PackageMissing {
		add(AlertPackageMissing, "warning", "server:"+srv, fmt.Sprintf("The server %s lacks the package kingres-cdc that a mirror of a Debezium kind needs; a leader change to it would stop the mirror.", srv))
	}
	for _, srv := range s.UnsealedServers {
		add(AlertSecretUnsealed, "warning", "server:"+srv, fmt.Sprintf("The server %s cannot open the key of the credential store, so a mirror could not use the secret of its source from it.", srv))
	}
	// one alert per kind and subject: the first message stays, the worst severity wins
	rank := map[string]int{"info": 0, "warning": 1, "critical": 2}
	best := map[string]Condition{}
	for _, c := range out {
		k := c.Kind + "\x00" + c.Subject
		if o, ok := best[k]; !ok || rank[c.Severity] > rank[o.Severity] {
			best[k] = c
		}
	}
	out = out[:0]
	for _, c := range best {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Subject < out[j].Subject
	})
	return out
}

// AlertSink raises and clears alerts (the alert table of the leader).
type AlertSink interface {
	Raise(ctx context.Context, kind, severity, subject, message string) error
	Clear(ctx context.Context, kind, subject string) error
	Open(ctx context.Context, kinds []string) ([]OpenAlert, error)
}

// OpenAlert is an alert that is not cleared.
type OpenAlert struct{ Kind, Subject string }

// Reconcile opens what the conditions say and closes every open alert of the keeper's kinds that they do not say, except those of the mirrors in keep (a mirror whose
// guard could not be read keeps the alerts it has). A failed Open clears nothing; a failed Raise or Clear does not stop the others and the first error is returned.
func Reconcile(ctx context.Context, sink AlertSink, conds []Condition, keepMirrors map[int64]bool) error {
	var first error
	keep := map[string]bool{}
	for _, c := range conds {
		keep[c.Kind+"\x00"+c.Subject] = true
		if err := sink.Raise(ctx, c.Kind, c.Severity, c.Subject, c.Message); err != nil && first == nil {
			first = err
		}
	}
	open, err := sink.Open(ctx, AlertKinds)
	if err != nil {
		if first == nil {
			first = err
		}
		return first
	}
	for _, o := range open {
		if keep[o.Kind+"\x00"+o.Subject] || heldByUnread(o, keepMirrors) {
			continue
		}
		if err := sink.Clear(ctx, o.Kind, o.Subject); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// heldByUnread: a guard alert of a mirror whose nodes could not all be read is kept.
func heldByUnread(o OpenAlert, unread map[int64]bool) bool {
	switch o.Kind {
	case AlertGuardBroken, AlertReferenceWritable, AlertSlotBehind, AlertRetentionRisk, AlertConnectionHint:
	default:
		return false
	}
	var id int64
	if _, err := fmt.Sscanf(o.Subject, "mirror:%d", &id); err != nil {
		return false
	}
	return unread[id]
}

// lagFromSummary is the lag that the running mirror wrote to its record (cdcrun summarizer); negative while the mirror does not run or has written none, so a stale value of a
// paused mirror never raises cdcBehind.
func lagFromSummary(m cdcstore.Mirror) float64 {
	switch m.State {
	case "streaming", "degraded", "cutover":
	default:
		return -1
	}
	var p struct {
		Lag *float64 `json:"lagSeconds"`
	}
	if len(m.Progress) == 0 || json.Unmarshal(m.Progress, &p) != nil || p.Lag == nil {
		return -1
	}
	return *p.Lag
}
