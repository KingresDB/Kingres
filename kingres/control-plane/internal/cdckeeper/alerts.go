// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package cdckeeper is the keeper of the permanent mirror (design phase 25, sections 18 and 21): the pass of the manager leader that audits the guard of every mirror, raises
// and clears the alerts, counts what it saw, and the operations that make the guard again (the repair, and the making of it on a server that was added). It reads the
// records and the nodes through small interfaces, so that it is tested without a cluster. A pass never calls a source: that is the observer of the source's own goroutine
// (a later increment), which publishes its result in the facts.
package cdckeeper

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcguard"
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
)

// AlertKinds are the kinds that Reconcile closes when the pass does not say them.
var AlertKinds = []string{AlertBehind, AlertRetentionLost, AlertBroken, AlertTableBlocked, AlertGuardBroken, AlertReferenceWritable, AlertSecretUnsealed}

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
}

// Snapshot is the input of a pass.
type Snapshot struct {
	Mirrors         []MirrorFacts
	UnsealedServers []string
	LagWarnSeconds  int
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
		for _, b := range m.Blocked {
			add(AlertTableBlocked, "warning", TableSubject(m.ID, b.Schema+"."+b.Name), fmt.Sprintf("The table %s.%s of the mirror %s is blocked (%s).", b.Schema, b.Name, m.Name, b.Code))
		}
		if m.LagSeconds >= 0 && s.LagWarnSeconds > 0 && m.LagSeconds > float64(s.LagWarnSeconds) {
			sev := "warning"
			if m.LagSeconds > float64(s.LagWarnSeconds*CriticalLagFactor) {
				sev = "critical"
			}
			add(AlertBehind, sev, ms, fmt.Sprintf("The mirror %s is %.0f seconds behind its source.", m.Name, m.LagSeconds))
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
	if o.Kind != AlertGuardBroken && o.Kind != AlertReferenceWritable {
		return false
	}
	var id int64
	if _, err := fmt.Sscanf(o.Subject, "mirror:%d", &id); err != nil {
		return false
	}
	return unread[id]
}
