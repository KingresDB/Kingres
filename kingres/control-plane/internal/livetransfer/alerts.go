// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// The alerts of the outgoing push (design section 18; contract 0.49.0). The decisions are a pure function of a snapshot that the keeper of the leader
// reads each pass, so that they are tested without a server; Reconcile applies them to the alert table through a sink.

// The kinds of alert of the live transfer.
const (
	AlertBehind         = "liveTransferBehind"
	AlertSlotBehind     = "liveTransferSlotBehind"
	AlertBroken         = "liveTransferBroken"
	AlertWaiting        = "liveTransferWaiting"
	AlertCleanupLeft    = "liveTransferCleanupLeft"
	AlertExpiring       = "liveTransferExpiring"
	AlertUnusedLogin    = "liveTransferUnusedLogin"
	AlertSecretUnsealed = "liveTransferSecretUnsealed"
	// The alerts that read the slots of whole servers (rule R18, T-e, design section 12) and the structure of the published tables.
	AlertSlotMissing      = "clusterSlotMissing"
	AlertSlotHeadroom     = "slotHeadroomLow"
	AlertForeignSlot      = "foreignSlotRetainsWal"
	AlertSlotUntracked    = "transferSlotUntracked"
	AlertStructureChanged = "liveTransferStructureChanged"
	AlertConnectionHint   = "liveTransferConnectionHint"
	// AlertSequencesFailed: the last setting of the sequences of the target failed (design section 27.17, F4): the target could hand out a value that the cluster gave.
	AlertSequencesFailed = "liveTransferSequencesFailed"
)

// AlertKinds are the alerts this feature raises and clears; a switch that goes off or a pass that read everything closes them.
var AlertKinds = []string{AlertBehind, AlertSlotBehind, AlertBroken, AlertWaiting, AlertCleanupLeft, AlertExpiring, AlertUnusedLogin, AlertSecretUnsealed,
	AlertSlotMissing, AlertSlotHeadroom, AlertForeignSlot, AlertSlotUntracked, AlertStructureChanged, AlertConnectionHint, AlertSequencesFailed}

// Thresholds that the design fixes (the settings that move them are in the snapshot).
const (
	// ExpiringPercent of the life of an outgoing transfer after which liveTransferExpiring is a warning.
	ExpiringPercent = 80
	// CleanupPasses of the janitor after which an object that is still left raises liveTransferCleanupLeft.
	CleanupPasses = 3
	// UnusedLoginDays after which a target connection that no transfer used raises liveTransferUnusedLogin.
	UnusedLoginDays = 30
	// CriticalLagFactor times lagWarnSeconds is the critical lag.
	CriticalLagFactor = 10
)

// Condition is one alert that must be open now (the same shape as monitor.Condition; this package does not import the monitor).
type Condition struct {
	Kind, Severity, Subject, Message string
}

// TransferFacts is what the keeper read of one active outgoing transfer.
type TransferFacts struct {
	ID    int64
	State string
	// StateSince is when the transfer entered State (updated_at of the record).
	StateSince time.Time
	// CreatedAt and ExpiresAt bound the life of the transfer role (zero ExpiresAt: no end).
	CreatedAt, ExpiresAt time.Time
	// LagSeconds is the lag of the stream, per group (a negative value: not measured). Group 0 with a single entry is the stream as a whole.
	LagSeconds map[int]float64
	// RetainedBytes is the WAL that each slot of the transfer holds, keyed by group (the largest of the main slot and the tablesync slots of the group).
	RetainedBytes map[int]int64
	// CleanupLeft counts the recorded objects that are still left, and CleanupPasses the passes of the janitor that did not remove them.
	CleanupLeft, CleanupPassCount int
	// SequencesFailed is the text of the last failed setting of the sequences (empty when it worked).
	SequencesFailed string
	// StructureChanged lists the published tables whose structure changed after the transfer began (design section 13).
	StructureChanged []TableRef
	// ConnectionHintStale says that the instances of a group changed after the subscriptions were made and the target was not updated.
	ConnectionHintStale bool
}

// TableRef names a table.
type TableRef struct{ Schema, Name string }

// SlotFacts is a slot that the cluster itself needs to exist on a server: the physical slot of a standby, the slot of a running bucket move, a slot of a
// transfer other than the one being judged. MissingSince is zero while the slot is there.
type SlotFacts struct {
	Server, Name string
	MissingSince time.Time
}

// HeadroomFacts is what a primary has free in replication slots and walsenders, and what a standby build and a move need.
type HeadroomFacts struct {
	Server                 string
	FreeSlots, FreeSenders int
	NeedSlots, NeedSenders int
}

// SlotRef names a slot on a server.
type SlotRef struct{ Server, Name string }

// ForeignSlot is a logical slot that is neither a bucket move's nor a transfer's, with the WAL it holds (T-e: watched, never dropped).
type ForeignSlot struct {
	SlotRef
	RetainedBytes int64
}

// ConnectionFacts is what the keeper read of one saved connection.
type ConnectionFacts struct {
	ID      int64
	Purpose string // "source" or "target"
	// LastUsedAt is zero when no transfer has used it.
	LastUsedAt, CreatedAt time.Time
}

// AlertSnapshot is the input of one pass.
type AlertSnapshot struct {
	Now         time.Time
	Transfers   []TransferFacts
	Connections []ConnectionFacts
	// UnsealedServers are the servers that cannot open the key of the shared credential store, or do not answer (only meaningful while a secret of the feature is stored).
	UnsealedServers []string
	// Slots are the slots the cluster needs; Headroom, Foreign and Untracked are read from the primaries by the keeper pass.
	Slots     []SlotFacts
	Headroom  []HeadroomFacts
	Foreign   []ForeignSlot
	Untracked []SlotRef
	// SlotGraceSeconds is liveTransfer.slotGraceSeconds: a slot that is missing for less than this is not reported yet.
	SlotGraceSeconds int
	// The settings in force.
	LagWarnSeconds      int
	MaxRetainedWalBytes int64
	MaxIdleSlotMinutes  int
}

func slotSubject(server, slot string) string { return "server:" + server + "|slot:" + slot }

func transferSubject(id int64) string { return fmt.Sprintf("transfer:%d", id) }

// EvaluateAlerts returns the alerts that must be open for the snapshot, sorted by kind and subject. Everything not returned is closed by Reconcile for
// the kinds in AlertKinds.
func EvaluateAlerts(s AlertSnapshot) []Condition {
	var out []Condition
	add := func(kind, sev, subject, msg string) { out = append(out, Condition{kind, sev, subject, msg}) }
	for _, t := range s.Transfers {
		subj := transferSubject(t.ID)
		if t.State == StateBroken {
			add(AlertBroken, "critical", subj, fmt.Sprintf("Live transfer %d is broken: its slot is lost or its stream cannot go on.", t.ID))
		}
		if t.State == StateExpired {
			add(AlertExpiring, "critical", subj, fmt.Sprintf("Live transfer %d has expired: the role of the transfer ended and its slots were dropped.", t.ID))
		} else if !t.ExpiresAt.IsZero() && t.ExpiresAt.After(t.CreatedAt) {
			life := t.ExpiresAt.Sub(t.CreatedAt)
			if s.Now.Sub(t.CreatedAt) >= life/100*ExpiringPercent {
				add(AlertExpiring, "warning", subj, fmt.Sprintf("Live transfer %d is past %d percent of its life and ends at %s unless it is extended.", t.ID, ExpiringPercent, t.ExpiresAt.UTC().Format(time.RFC3339)))
			}
		}
		if t.State == StateWaitingTarget && s.MaxIdleSlotMinutes > 0 && s.Now.Sub(t.StateSince) > time.Duration(s.MaxIdleSlotMinutes)*time.Minute/2 {
			add(AlertWaiting, "warning", subj, fmt.Sprintf("The target of live transfer %d has not connected for %d minutes; the slots are dropped at %d minutes.", t.ID, int(s.Now.Sub(t.StateSince)/time.Minute), s.MaxIdleSlotMinutes))
		}
		if t.SequencesFailed != "" {
			add(AlertSequencesFailed, "warning", subj, fmt.Sprintf("The sequences of the target of live transfer %d could not be set: %s. Fix it and call setLiveTransferSequences before the application is switched over.", t.ID, t.SequencesFailed))
		}
		if t.CleanupLeft > 0 && t.CleanupPassCount >= CleanupPasses {
			add(AlertCleanupLeft, "warning", subj, fmt.Sprintf("%d object(s) of live transfer %d are still left after %d passes of the janitor.", t.CleanupLeft, t.ID, t.CleanupPassCount))
		}
		for _, tb := range t.StructureChanged {
			add(AlertStructureChanged, "warning", fmt.Sprintf("%s|tableschema:%s|tablename:%s", subj, api.SubjectEscape(tb.Schema), api.SubjectEscape(tb.Name)),
				fmt.Sprintf("The structure of a published table of live transfer %d changed; the target stalls until its administrator applies the same change.", t.ID))
		}
		if t.ConnectionHintStale {
			add(AlertConnectionHint, "info", subj, fmt.Sprintf("The instances of a group changed after the subscriptions of live transfer %d were made; their connection needs the new host list.", t.ID))
		}
		for _, g := range sortedKeys(t.RetainedBytes) {
			switch CheckRetention(t.RetainedBytes[g], s.MaxRetainedWalBytes) {
			case CapStop:
				add(AlertSlotBehind, "critical", groupSubject(t.ID, g), fmt.Sprintf("A slot of live transfer %d on group %d holds %d bytes of WAL, the cap is %d; the keeper drops it.", t.ID, g, t.RetainedBytes[g], s.MaxRetainedWalBytes))
			case CapWarn:
				add(AlertSlotBehind, "warning", groupSubject(t.ID, g), fmt.Sprintf("A slot of live transfer %d on group %d holds %d bytes of WAL, more than half of the cap of %d.", t.ID, g, t.RetainedBytes[g], s.MaxRetainedWalBytes))
			}
		}
		if s.LagWarnSeconds > 0 {
			for _, g := range sortedFloatKeys(t.LagSeconds) {
				lag := t.LagSeconds[g]
				if lag < 0 {
					continue
				}
				sev := ""
				switch {
				case lag >= float64(s.LagWarnSeconds)*CriticalLagFactor:
					sev = "critical"
				case lag > float64(s.LagWarnSeconds):
					sev = "warning"
				}
				if sev != "" {
					add(AlertBehind, sev, groupSubject(t.ID, g), fmt.Sprintf("The stream of live transfer %d lags by %d seconds (the limit is %d).", t.ID, int(lag), s.LagWarnSeconds))
				}
			}
		}
	}
	for _, c := range s.Connections {
		if c.Purpose != "target" {
			continue
		}
		last := c.LastUsedAt
		if last.IsZero() {
			last = c.CreatedAt
		}
		if !last.IsZero() && s.Now.Sub(last) >= UnusedLoginDays*24*time.Hour {
			add(AlertUnusedLogin, "info", fmt.Sprintf("connection:%d", c.ID), fmt.Sprintf("The target connection %d has not been used for %d days; remove it if no push needs it.", c.ID, UnusedLoginDays))
		}
	}
	for _, srv := range s.UnsealedServers {
		add(AlertSecretUnsealed, "warning", "server:"+srv, fmt.Sprintf("Server %s cannot open the key of the credential store, so a secret of the live transfer cannot be used there.", srv))
	}
	for _, sl := range s.Slots {
		if !sl.MissingSince.IsZero() && s.Now.Sub(sl.MissingSince) >= time.Duration(s.SlotGraceSeconds)*time.Second {
			add(AlertSlotMissing, "critical", slotSubject(sl.Server, sl.Name), fmt.Sprintf("The slot %s that the cluster needs is missing on server %s (a standby, a bucket move or a transfer depends on it).", sl.Name, sl.Server))
		}
	}
	for _, h := range s.Headroom {
		if h.FreeSlots < h.NeedSlots || h.FreeSenders < h.NeedSenders {
			add(AlertSlotHeadroom, "warning", "server:"+h.Server, fmt.Sprintf("Server %s has %d free replication slots and %d free senders; a standby build and a move need %d and %d.", h.Server, h.FreeSlots, h.FreeSenders, h.NeedSlots, h.NeedSenders))
		}
	}
	for _, f := range s.Foreign {
		if s.MaxRetainedWalBytes > 0 && f.RetainedBytes > s.MaxRetainedWalBytes {
			add(AlertForeignSlot, "warning", slotSubject(f.Server, f.Name), fmt.Sprintf("The slot %s on server %s is not the cluster's own and holds %d bytes of WAL, more than %d; the cluster never drops it.", f.Name, f.Server, f.RetainedBytes, s.MaxRetainedWalBytes))
		}
	}
	for _, u := range s.Untracked {
		add(AlertSlotUntracked, "critical", slotSubject(u.Server, u.Name), fmt.Sprintf("The slot %s on server %s looks like a tablesync slot of a transfer but no recorded subscription owns it; it is dropped only on an explicit confirmation.", u.Name, u.Server))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Subject < out[j].Subject
	})
	return out
}

// groupSubject is the subject of an alert of one group of a transfer; the group is a typed member of the subject of the contract.
func groupSubject(id int64, group int) string {
	if group <= 0 {
		return transferSubject(id)
	}
	return fmt.Sprintf("%s|group:%d", transferSubject(id), group)
}

func sortedKeys(m map[int]int64) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

func sortedFloatKeys(m map[int]float64) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

// AlertSink raises and clears alerts (the alert table of the leader), the shape that the keeper of phase 20 uses.
type AlertSink interface {
	Raise(ctx context.Context, kind, severity, subject, message string) error
	Clear(ctx context.Context, kind, subject string) error
	// Open lists the open alerts of the given kinds.
	Open(ctx context.Context, kinds []string) ([]OpenAlert, error)
}

// OpenAlert is an alert that is not cleared.
type OpenAlert struct{ Kind, Subject string }

// Reconcile opens what the conditions say and closes every open alert of this feature's kinds that they do not say. A failed Open means that nothing is
// cleared (an alert that could not be read is not taken for gone); a failed Raise or Clear does not stop the others, and the first error is returned.
func Reconcile(ctx context.Context, sink AlertSink, conds []Condition) error {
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
		if keep[o.Kind+"\x00"+o.Subject] {
			continue
		}
		if err := sink.Clear(ctx, o.Kind, o.Subject); err != nil && first == nil {
			first = err
		}
	}
	return first
}
