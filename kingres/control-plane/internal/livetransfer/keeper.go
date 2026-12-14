// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// The keeper pass of the outgoing push (design sections 12 and 18, rules R8 and R18). One pass reads the records, the slots of the groups, the lag, the
// structure and the servers through the interfaces below, applies the caps (a slot that holds more than maxRetainedWalBytes, or that no walsender used for
// maxIdleSlotMinutes, is dropped and its transfer is broken), lets the janitor remove what an ended transfer left behind, and hands the facts to the pure
// decision (EvaluateAlerts) and to Reconcile. It runs on the manager leader, as a goroutine of the term; it holds in memory only what may be lost with a
// change of the leader (the time since which a slot is missing, the passes of the janitor).

// The codes that the keeper gives to a transfer it breaks.
const (
	CodeRetentionCap    = "retention_cap"
	CodeTargetNeverCame = "target_never_connected"
	CodeSlotLost        = "slot_lost"
	CodeRestoreEpoch    = "restore_epoch_changed"
	// CodeChangeNotCarried is the detail of a transfer that paused because a change of the source cannot be carried (the same on every try).
	CodeChangeNotCarried = "change_not_carried"
)

// TransferRow is an outgoing transfer as the records hold it.
type TransferRow struct {
	ID         int64
	State      string
	StateSince time.Time
	CreatedAt  time.Time
	ExpiresAt  time.Time
	// Left counts the recorded objects in the state left.
	Left int
	// SequencesFailed is the text of the last setting of the sequences when it failed (empty: it worked or none was made yet), review F4.
	SequencesFailed string
}

// Ended says whether the transfer is over: nothing of it runs and only the janitor still has work.
func (t TransferRow) Ended() bool {
	for _, s := range EndStates {
		if t.State == s {
			return true
		}
	}
	return false
}

// SlotInfo is a replication slot of a group primary, as pg_replication_slots says.
type SlotInfo struct {
	Server, Name  string
	Group         int
	Logical       bool
	Active        bool
	RetainedBytes int64
	// IdleSince is when the slot last had no walsender (zero while it is active or when it is not known).
	IdleSince time.Time
}

// KeeperStore is the record side: the settings, the transfers, what each made, the saved connections, and the one write that the keeper makes (break).
type KeeperStore interface {
	Settings(ctx context.Context) (api.LiveTransferSettings, error)
	// Transfers lists the outgoing transfers that are active, and the ended ones that still have objects in the state left.
	Transfers(ctx context.Context) ([]TransferRow, error)
	Objects(ctx context.Context, transferID int64) ([]Object, error)
	Connections(ctx context.Context) ([]ConnectionFacts, error)
	// Break sets the state broken with a code (and does nothing for a transfer that is not in an active state any more).
	Break(ctx context.Context, transferID int64, code string) error
}

// GroupReader reads the groups of the cluster. A group that cannot be read is an error of the pass, never an empty answer.
type GroupReader interface {
	Slots(ctx context.Context) ([]SlotInfo, error)
	Headroom(ctx context.Context) ([]HeadroomFacts, error)
	// Lag is the lag of the stream per group in seconds (a negative value: not measured).
	Lag(ctx context.Context, transferID int64) (map[int]float64, error)
	StructureChanged(ctx context.Context, transferID int64) ([]TableRef, error)
	HintStale(ctx context.Context, transferID int64) (bool, error)
	DropSlot(ctx context.Context, server, name string) error
}

// ClusterNeeds names the slots that the cluster needs besides those of transfers: the physical slot of every standby and the slot of every running bucket move.
type ClusterNeeds interface {
	RequiredSlots(ctx context.Context) ([]SlotRef, error)
}

// ServerReader says which servers cannot hold or open a secret of this feature (the key of the credential store cannot be opened, or the server does not answer).
type ServerReader interface {
	UnsealedServers(ctx context.Context) ([]string, error)
}

// Janitor removes the objects that an ended transfer left, and says how many are still left.
type Janitor interface {
	Pass(ctx context.Context, transferID int64) (left int, err error)
}

// Dropped is a slot that the keeper dropped, with the reason (an event for the audit log: liveTransfer.slotDropped).
type Dropped struct {
	TransferID   int64
	Server, Slot string
	Code         string
}

// PassResult is what one pass did.
type PassResult struct {
	Dropped []Dropped
	Broken  []int64
	// Conditions are the alerts that are open after the pass.
	Conditions []Condition
}

// Keeper is the keeper of the leader.
type Keeper struct {
	Store   KeeperStore
	Groups  GroupReader
	Needs   ClusterNeeds
	Servers ServerReader
	Janitor Janitor
	Sink    AlertSink
	// Now is the clock (default time.Now).
	Now func() time.Time
	// Audit records the events of the keeper (liveTransfer.slotDropped, liveTransfer.broken, liveTransfer.cleanup) with the transfer id and codes, never a
	// secret or a text of another server; nil records none.
	Audit func(ctx context.Context, action string, details map[string]any)
	// Extra gives the facts of the transfers that this keeper does not read itself (the incoming ones, whose runtime lives in the daemon), so that their alerts are
	// judged by the same rules and are not closed by the pass of the outgoing ones; nil adds none.
	Extra func(ctx context.Context) []TransferFacts
	// Metrics counts what the passes did and keeps the last picture of the transfers; the zero value is ready.
	Metrics KeeperMetrics

	mu            sync.Mutex
	missingSince  map[SlotRef]time.Time
	inactiveSince map[SlotRef]time.Time
	janitorPasses map[int64]int
}

func (k *Keeper) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}
	return time.Now()
}

// Pass runs one pass. A read that fails ends the pass with the error and changes no alert (an alert that could not be read about is not taken for gone); a
// drop that fails is reported and the pass goes on with the others. With the feature off and no transfer the pass only closes the alerts.
func (k *Keeper) Pass(ctx context.Context) (PassResult, error) {
	res, err := k.pass(ctx)
	if err != nil {
		k.Metrics.errors.Add(1)
	}
	return res, err
}

func (k *Keeper) pass(ctx context.Context) (PassResult, error) {
	var res PassResult
	set, err := k.Store.Settings(ctx)
	if err != nil {
		return res, fmt.Errorf("the settings: %w", err)
	}
	rows, err := k.Store.Transfers(ctx)
	if err != nil {
		return res, fmt.Errorf("the transfers: %w", err)
	}
	snap := AlertSnapshot{Now: k.now(), LagWarnSeconds: set.LagWarnSeconds, MaxRetainedWalBytes: set.MaxRetainedWalBytes,
		MaxIdleSlotMinutes: set.MaxIdleSlotMinutes, SlotGraceSeconds: set.SlotGraceSeconds}
	if !set.Enabled && len(rows) == 0 {
		return k.finish(ctx, res, snap)
	}

	slots, err := k.Groups.Slots(ctx)
	if err != nil {
		return res, fmt.Errorf("the slots: %w", err)
	}
	bySlot := map[SlotRef]SlotInfo{}
	for i, s := range slots {
		bySlot[SlotRef{s.Server, s.Name}] = s
		slots[i].IdleSince = k.idleOf(s)
	}
	k.forgetIdle(slots)
	for _, s := range slots {
		bySlot[SlotRef{s.Server, s.Name}] = s
	}

	type recorded struct {
		slots []Object // source slots in the state created
		oids  []uint32
	}
	records := map[int64]recorded{}
	var allOIDs []uint32
	owned := map[SlotRef]bool{} // slots that belong to a transfer (recorded or tablesync)
	for _, t := range rows {
		objs, err := k.Store.Objects(ctx, t.ID)
		if err != nil {
			return res, fmt.Errorf("the objects of transfer %d: %w", t.ID, err)
		}
		var r recorded
		for _, o := range objs {
			switch {
			case o.Side == "source" && o.Kind == "slot" && o.State != "dropped":
				r.slots = append(r.slots, o)
			case o.Kind == "subscription" && o.OID != 0:
				r.oids = append(r.oids, o.OID)
			}
		}
		records[t.ID] = r
		allOIDs = append(allOIDs, r.oids...)
	}

	var required []SlotRef
	for _, t := range rows {
		if t.Ended() {
			continue
		}
		r := records[t.ID]
		facts := TransferFacts{ID: t.ID, State: t.State, StateSince: t.StateSince, CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt, RetainedBytes: map[int]int64{}, SequencesFailed: t.SequencesFailed}
		broken := false
		breakWith := func(code string) {
			if broken {
				return
			}
			broken = true
			if err := k.Store.Break(ctx, t.ID, code); err != nil {
				return // the next pass tries again; the alert is raised from the state that the store holds
			}
			res.Broken = append(res.Broken, t.ID)
			facts.State = StateBroken
			k.Metrics.broken.Add(1)
			k.audit(ctx, "liveTransfer.broken", map[string]any{"transferId": t.ID, "code": code})
		}
		drop := func(s SlotInfo, code string) {
			if err := k.Groups.DropSlot(ctx, s.Server, s.Name); err != nil {
				return // the slot keeps holding WAL and the next pass finds it again; the alert says so
			}
			res.Dropped = append(res.Dropped, Dropped{TransferID: t.ID, Server: s.Server, Slot: s.Name, Code: code})
			k.Metrics.dropped.Add(1)
			k.audit(ctx, "liveTransfer.slotDropped", map[string]any{"transferId": t.ID, "server": s.Server, "slot": s.Name, "reason": code})
			breakWith(code)
		}
		mine := map[SlotRef]SlotInfo{}
		for _, o := range r.slots {
			// The recorded slots name the group, not the server: the slot is found by name among the slots that the groups report.
			for _, s := range slots {
				if s.Name == o.Name && s.Group == o.Group {
					mine[SlotRef{s.Server, s.Name}] = s
				}
			}
		}
		for _, s := range slots {
			if s.Logical && IsTablesyncSlot(s.Name, r.oids) {
				mine[SlotRef{s.Server, s.Name}] = s
			}
		}
		for ref, s := range mine {
			owned[ref] = true
			if s.RetainedBytes > facts.RetainedBytes[s.Group] {
				facts.RetainedBytes[s.Group] = s.RetainedBytes
			}
			required = append(required, ref)
		}
		// The slots that a transfer in these states must have: a recorded slot that is not there ends the stream (F6): it is not made again.
		live := t.State == StateWaitingTarget || t.State == StateStreaming || t.State == StateCutover
		if live {
			for _, o := range r.slots {
				if o.State != "created" {
					continue
				}
				found := false
				for _, s := range mine {
					if s.Name == o.Name {
						found = true
					}
				}
				if !found {
					breakWith(CodeSlotLost)
				}
			}
		}
		for _, ref := range sortedSlotRefs(mine) {
			s := mine[ref]
			if CheckRetention(s.RetainedBytes, set.MaxRetainedWalBytes) == CapStop {
				drop(s, CodeRetentionCap)
				continue
			}
			idle := s.IdleSince
			if t.State == StateWaitingTarget && !t.StateSince.IsZero() && (idle.IsZero() || t.StateSince.Before(idle)) {
				idle = t.StateSince // counted for a push from the moment the subscriptions were made, not from the first look of this leader
			}
			if !s.Active && !idle.IsZero() && set.MaxIdleSlotMinutes > 0 && k.now().Sub(idle) >= time.Duration(set.MaxIdleSlotMinutes)*time.Minute &&
				(t.State == StateWaitingTarget || t.State == StateStreaming) {
				drop(s, CodeTargetNeverCame)
			}
		}
		if lag, err := k.Groups.Lag(ctx, t.ID); err != nil {
			return res, fmt.Errorf("the lag of transfer %d: %w", t.ID, err)
		} else {
			facts.LagSeconds = lag
		}
		// A reading of the structure or of the instances that fails is not measured, for this transfer only (review N3): it counts as an error, and the pass goes on
		// with the other transfers and ends with the alerts, so that one dropped table or one dump that waits behind a lock never stops the care of the rest.
		if ch, err := k.Groups.StructureChanged(ctx, t.ID); err != nil {
			k.Metrics.errors.Add(1)
		} else {
			facts.StructureChanged = ch
		}
		if h, err := k.Groups.HintStale(ctx, t.ID); err != nil {
			k.Metrics.errors.Add(1)
		} else {
			facts.ConnectionHintStale = h
		}
		snap.Transfers = append(snap.Transfers, facts)
	}

	// The janitor: an ended transfer that left objects behind.
	k.mu.Lock()
	if k.janitorPasses == nil {
		k.janitorPasses = map[int64]int{}
	}
	k.mu.Unlock()
	for _, t := range rows {
		if !t.Ended() || t.Left == 0 {
			continue
		}
		left, err := k.Janitor.Pass(ctx, t.ID)
		k.Metrics.janitor.Add(1)
		if err != nil {
			k.Metrics.errors.Add(1)
		} else {
			k.audit(ctx, "liveTransfer.cleanup", map[string]any{"transferId": t.ID, "left": left})
		}
		k.mu.Lock()
		if err == nil && left == 0 {
			delete(k.janitorPasses, t.ID)
		} else {
			k.janitorPasses[t.ID]++
		}
		n := k.janitorPasses[t.ID]
		k.mu.Unlock()
		if err != nil {
			left = t.Left
		}
		if left > 0 {
			snap.Transfers = append(snap.Transfers, TransferFacts{ID: t.ID, State: t.State, CleanupLeft: left, CleanupPassCount: n})
		}
	}

	// The cluster's own slots (R18) and the slots of nobody (T-e, section 12).
	needs, err := k.Needs.RequiredSlots(ctx)
	if err != nil {
		return res, fmt.Errorf("the slots that the cluster needs: %w", err)
	}
	required = append(required, needs...)
	k.mu.Lock()
	if k.missingSince == nil {
		k.missingSince = map[SlotRef]time.Time{}
	}
	seen := map[SlotRef]bool{}
	for _, ref := range required {
		seen[ref] = true
		fact := SlotFacts{Server: ref.Server, Name: ref.Name}
		if _, ok := bySlot[ref]; !ok {
			if k.missingSince[ref].IsZero() {
				k.missingSince[ref] = k.now()
			}
			fact.MissingSince = k.missingSince[ref]
		} else {
			delete(k.missingSince, ref)
		}
		snap.Slots = append(snap.Slots, fact)
	}
	for ref := range k.missingSince {
		if !seen[ref] {
			delete(k.missingSince, ref)
		}
	}
	k.mu.Unlock()
	sort.Slice(snap.Slots, func(i, j int) bool {
		if snap.Slots[i].Server != snap.Slots[j].Server {
			return snap.Slots[i].Server < snap.Slots[j].Server
		}
		return snap.Slots[i].Name < snap.Slots[j].Name
	})
	needSet := map[SlotRef]bool{}
	for _, n := range needs {
		needSet[n] = true
	}
	for _, s := range slots {
		ref := SlotRef{s.Server, s.Name}
		switch {
		case owned[ref] || needSet[ref] || !s.Logical || strings.HasPrefix(s.Name, "ks_move_"):
		case IsUntrackedTablesyncSlot(s.Name, allOIDs):
			snap.Untracked = append(snap.Untracked, ref)
		default:
			snap.Foreign = append(snap.Foreign, ForeignSlot{SlotRef: ref, RetainedBytes: s.RetainedBytes})
		}
	}
	if snap.Headroom, err = k.Groups.Headroom(ctx); err != nil {
		return res, fmt.Errorf("the headroom: %w", err)
	}
	if snap.UnsealedServers, err = k.Servers.UnsealedServers(ctx); err != nil {
		return res, fmt.Errorf("the servers: %w", err)
	}
	if snap.Connections, err = k.Store.Connections(ctx); err != nil {
		return res, fmt.Errorf("the connections: %w", err)
	}
	return k.finish(ctx, res, snap)
}

// idleOf is the time since which a slot has had no walsender: the time the reader gives, or else the time of the pass that first saw it inactive (kept in
// memory, so a new leader counts again from its first pass, which only delays a drop and never causes one).
func (k *Keeper) idleOf(s SlotInfo) time.Time {
	if s.Active {
		k.mu.Lock()
		delete(k.inactiveSince, SlotRef{s.Server, s.Name})
		k.mu.Unlock()
		return time.Time{}
	}
	if !s.IdleSince.IsZero() {
		return s.IdleSince
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.inactiveSince == nil {
		k.inactiveSince = map[SlotRef]time.Time{}
	}
	ref := SlotRef{s.Server, s.Name}
	if k.inactiveSince[ref].IsZero() {
		k.inactiveSince[ref] = k.now()
	}
	return k.inactiveSince[ref]
}

// forgetIdle drops the memory of slots that are gone.
func (k *Keeper) forgetIdle(slots []SlotInfo) {
	k.mu.Lock()
	defer k.mu.Unlock()
	have := map[SlotRef]bool{}
	for _, s := range slots {
		have[SlotRef{s.Server, s.Name}] = true
	}
	for ref := range k.inactiveSince {
		if !have[ref] {
			delete(k.inactiveSince, ref)
		}
	}
}

func (k *Keeper) audit(ctx context.Context, action string, details map[string]any) {
	if k.Audit != nil {
		k.Audit(ctx, action, details)
	}
}

func (k *Keeper) finish(ctx context.Context, res PassResult, snap AlertSnapshot) (PassResult, error) {
	k.Metrics.passes.Add(1)
	if k.Extra != nil {
		snap.Transfers = append(snap.Transfers, k.Extra(ctx)...)
	}
	k.Metrics.record(snap)
	res.Conditions = EvaluateAlerts(snap)
	if k.Sink != nil {
		if err := Reconcile(ctx, k.Sink, res.Conditions); err != nil {
			return res, fmt.Errorf("the alerts: %w", err)
		}
	}
	return res, nil
}

func sortedSlotRefs(m map[SlotRef]SlotInfo) []SlotRef {
	out := make([]SlotRef, 0, len(m))
	for r := range m {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Server != out[j].Server {
			return out[i].Server < out[j].Server
		}
		return out[i].Name < out[j].Name
	})
	return out
}
