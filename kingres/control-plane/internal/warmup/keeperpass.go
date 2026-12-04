// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The keeper (design section 12): a tick of the job warmup.keeper looks at every instance of a policy's scope and starts a pass, a goroutine of the leader
// bounded by the context of the term, where one is due. A pass is not a task: it keeps its result in warm_observed. This file holds the engine; the
// decisions that need no server are in keeperlogic.go.

// AlertSink raises and clears the alerts of the keeper (the leader's alert table).
type AlertSink interface {
	Raise(ctx context.Context, kind, severity, subject, message string) error
	Clear(ctx context.Context, kind, subject string) error
	Open(ctx context.Context, kinds []string) ([]OpenAlert, error)
}

// OpenAlert is an alert that is not cleared.
type OpenAlert struct{ Kind, Subject string }

// The kinds of alert of the keeper.
const (
	AlertBelowTarget    = "warmTableBelowTarget"
	AlertBudgetExceeded = "warmBudgetExceeded"
	AlertFailing        = "warmupFailing"
)

// KeeperAlertKinds are the alerts the keeper job raises and clears (a switch that goes off closes them).
var KeeperAlertKinds = []string{AlertBelowTarget, AlertBudgetExceeded, AlertFailing}

// ServerInspector is an Inspector that can also read one server alone (a server that is down must not stop the probe of the others).
type ServerInspector interface {
	Servers(ctx context.Context) []string
	InspectServer(ctx context.Context, server string, req wire.WarmInspectRequest) (ServerInspect, error)
}

// The event kinds of the keeper's tasks (design section 12, point 2).
var (
	moveEndKinds = []string{"rebalance", "bucket.split", "schema.move", "server.remove", "table.distribute", "table.undistribute", "table.alter"}
	newPartKinds = []string{"partition.maintain"}
)

// Reasons the keeper writes into warm_observed.reason.
const (
	reasonEvicted     = "evictedFasterThanWarmed"
	reasonLost        = "lost"
	reasonUnreachable = "unreachable"
)

// consecutive failed passes that raise warmupFailing.
const failingAfter = 3

// KeeperEngine is the keeper of the manager leader. It keeps in memory only what is allowed to be lost with a change of the leader: the last probe of each
// instance, the events not yet served, the time since which a policy is below its target, and the passes that run.
type KeeperEngine struct {
	Core    *Core
	Inspect Inspector
	Super   *Supervisor
	Alerts  AlertSink
	// Audit writes the audit event warmupKeeperPass; nil writes none.
	Audit func(ctx context.Context, action string, details map[string]any)
	// Expire ends the runs whose pause lasted too long (ExpireWarmupRuns); nil does nothing.
	Expire func(ctx context.Context) error
	Now    func() time.Time
	Log    func(msg string, kv ...any)
	// Metrics is registered by the leader's page of metrics.
	Metrics KeeperMetrics

	mu       sync.Mutex
	probes   map[Key]probeMemo
	events   map[Key]pendingEvent
	taskSeen time.Time
	lossAt   time.Time
	lossDue  map[Key]bool
	below    map[ObsKey]time.Time
	passes   map[string]*runningPass
	wg       sync.WaitGroup
}

type probeMemo struct {
	start      time.Time
	inRecovery bool
}

type pendingEvent struct {
	reason string
	since  time.Time
}

type runningPass struct {
	cancel context.CancelFunc
	reason string
	keys   map[Key]bool
}

// probeResult is what the light probe found on one instance.
type probeResult struct {
	Server      string
	Instance    int
	Port        int
	Role        string
	Group       int
	InRecovery  bool
	Start       time.Time
	Autoprewarm bool
	SharedBytes int64
	Reachable   bool
}

func (k *KeeperEngine) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}
	return time.Now()
}

func (k *KeeperEngine) log(msg string, kv ...any) {
	if k.Log != nil {
		k.Log(msg, kv...)
	}
}

// Wait waits for the passes that run (the tests; a stopped term ends them through its context).
func (k *KeeperEngine) Wait() { k.wg.Wait() }

// Preempt ends the passes of the keeper that run on the instances (O6: a run that starts or resumes stops the keeper's passes on its instances; the
// passes keep their cursors). It does not wait for them.
func (k *KeeperEngine) Preempt(ctx context.Context, keys []Key) {
	k.mu.Lock()
	var tokens []Key
	for _, p := range k.passes {
		for _, key := range keys {
			if p.keys[key] {
				p.cancel()
				tokens = append(tokens, key)
			}
		}
	}
	k.mu.Unlock()
	if k.Super != nil {
		for _, key := range tokens {
			k.Super.StopToken(ctx, key.ServerID, passToken(key))
		}
	}
}

func passToken(k Key) string { return "pass:" + k.ServerID + "/" + strconv.Itoa(k.InstanceID) }

// CloseAlerts closes the open alerts of the keeper's kinds with the reason "switched off" (a part that is switched off, or a keeper that is dormant).
func (k *KeeperEngine) CloseAlerts(ctx context.Context) {
	if k.Alerts == nil {
		return
	}
	open, err := k.Alerts.Open(ctx, KeeperAlertKinds)
	if err != nil {
		return
	}
	for _, a := range open {
		_ = k.Alerts.Clear(ctx, a.Kind, a.Subject)
	}
	k.mu.Lock()
	k.below = nil
	k.mu.Unlock()
}

// Job is the scheduler job of the keeper; every is the default of keeper.probeSeconds (the scheduler fixes it when a loop starts).
func (k *KeeperEngine) Job(r *Reader, every time.Duration, reconcile func(context.Context)) scheduler.Job {
	return KeeperJob(r, every, reconcile, k.Tick, k.ProbeOnly)
}

func (k *KeeperEngine) inspectServers(ctx context.Context, req wire.WarmInspectRequest) ([]ServerInspect, map[string]bool) {
	down := map[string]bool{}
	if si, ok := k.Inspect.(ServerInspector); ok {
		var out []ServerInspect
		servers := si.Servers(ctx)
		res := make([]ServerInspect, len(servers))
		errs := make([]error, len(servers))
		var wg sync.WaitGroup
		for i, s := range servers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				res[i], errs[i] = si.InspectServer(ctx, s, req)
			}()
		}
		wg.Wait()
		for i, s := range servers {
			if errs[i] != nil {
				down[s] = true
				continue
			}
			res[i].ServerID = s
			out = append(out, res[i])
		}
		return out, down
	}
	out, err := k.Inspect.Inspect(ctx, req)
	if err != nil {
		return nil, map[string]bool{"": true}
	}
	return out, down
}

// Tick is one tick of the job (design section 12): the housekeeping, the events, the decision per instance, and the start of the passes that are due. It
// returns within the time of the probe and never waits for a pass.
func (k *KeeperEngine) Tick(ctx context.Context, _ scheduler.Term, s Settings) error {
	now := k.now()
	if k.Expire != nil {
		if err := k.Expire(ctx); err != nil {
			k.log("warm-up: the runs that paused for too long could not be ended", "error", err)
		}
	}
	if _, err := k.Core.PruneRuns(ctx, s.RunRetentionDays); err != nil {
		k.log("warm-up: old runs could not be removed", "error", err)
	}
	ts, err := k.Core.targets(ctx, RunRequest{})
	if err != nil {
		return err
	}
	obs, err := k.Core.LoadObserved(ctx)
	if err != nil {
		return err
	}
	k.publishStates(ts, obs)
	k.sweepAlerts(ctx, ts, obs)
	if len(ts) == 0 {
		// No policy to look at: the light probe still runs, because the state of the automatic prewarm is shown from it.
		return k.ProbeOnly(ctx, 0, s)
	}
	probes := k.probeAll(ctx, s, ts, now)
	runs, err := k.Core.RunInstances(ctx)
	if err != nil {
		return err
	}
	rewarm, err := k.Core.LoadRewarm(ctx)
	if err != nil {
		return err
	}
	k.detectEvents(ctx, s, probes, obs, now)
	byInstance := map[Key][]Observed{}
	for _, o := range obs {
		byInstance[Key{o.ServerID, o.InstanceID}] = append(byInstance[Key{o.ServerID, o.InstanceID}], o)
	}
	hours := s.HoursOpen(now)
	type due struct {
		p      probeResult
		reason string
	}
	var dues []due
	for _, p := range probes {
		key := Key{p.Server, p.Instance}
		rows := byInstance[key]
		in := DueInput{Now: now, HoursOpen: hours, Reachable: p.Reachable, Autoprewarm: p.Autoprewarm, RunWorks: runs[key],
			Interval: time.Duration(s.Keeper.IntervalSeconds) * time.Second, AfterStartDelay: time.Duration(s.Keeper.AfterStartDelaySeconds) * time.Second}
		in.BelowRetry = in.Interval
		if in.BelowRetry > 5*time.Minute {
			in.BelowRetry = 5 * time.Minute
		}
		evicted := false
		for _, o := range rows {
			if o.LastPassAt != nil && o.LastPassAt.After(in.LastPass) {
				in.LastPass = *o.LastPassAt
			}
			if o.NextPassNotBefore != nil && o.NextPassNotBefore.After(in.NextPassNotBefore) {
				in.NextPassNotBefore = *o.NextPassNotBefore
			}
			if o.State == "belowTarget" {
				in.Below = true
				if o.Reason == reasonEvicted {
					evicted = true
				}
			}
		}
		in.RewarmSpent = evicted && RewarmLeft(s.Keeper.MaxRewarmMegabytesPerHour, rewarmRow(rewarm, key), now) == 0
		k.mu.Lock()
		if ev, ok := k.events[key]; ok {
			in.Event, in.EventSince = ev.reason, ev.since
		}
		if k.lossDue[key] {
			in.Below = true
		}
		k.mu.Unlock()
		if !p.Reachable {
			// An instance that cannot be read is not a failed pass (the monitor raises serverDown): its rows say it waits.
			k.markUnreachable(ctx, ts, obs, p)
		}
		if ok, reason := IsDue(in); ok {
			dues = append(dues, due{p, reason})
		}
	}
	if len(dues) == 0 {
		return nil
	}
	// The binding of every policy is read on the anchor before a pass uses the policies (the state tableMissing or tableChanged leaves no plan).
	if _, err := k.Core.CheckBindings(ctx, k.Inspect); err != nil {
		k.log("warm-up: the binding check failed", "error", err)
	}
	if ts, err = k.Core.targets(ctx, RunRequest{}); err != nil {
		return err
	}
	syncApply, err := k.Core.AnySyncApplyDatabase(ctx)
	if err != nil {
		return err
	}
	// One pass per server at a time; a server's instances go standbys first, then the primaries, the map group last.
	batches := map[string][]dueInstance{}
	for _, d := range dues {
		batches[d.p.Server] = append(batches[d.p.Server], dueInstance{d.p, d.reason})
	}
	for server, list := range batches {
		sort.SliceStable(list, func(i, j int) bool {
			a, b := RoleOrder(list[i].p.Role, list[i].p.Group), RoleOrder(list[j].p.Role, list[j].p.Group)
			if a != b {
				return a < b
			}
			return list[i].p.Instance < list[j].p.Instance
		})
		k.start(ctx, s, server, list, ts, syncApply)
	}
	return nil
}

type dueInstance struct {
	p      probeResult
	reason string
}

func rewarmRow(m map[Key]Rewarm, k Key) *Rewarm {
	if r, ok := m[k]; ok {
		return &r
	}
	return nil
}

func isEvent(reason string) bool {
	switch reason {
	case DueStart, DuePromotion, DueMoveEnd, DueNewPart:
		return true
	}
	return false
}

// start starts the pass of a server. A pass that runs there is left alone, except that an interval pass gives way to an event pass: it is stopped (it
// keeps its cursor at its next slice) and the event pass starts at the next tick.
func (k *KeeperEngine) start(ctx context.Context, s Settings, server string, list []dueInstance, ts []target, syncApply bool) {
	k.mu.Lock()
	if cur, running := k.passes[server]; running {
		if isEvent(list[0].reason) && cur.reason == DueInterval {
			cur.cancel()
		}
		k.mu.Unlock()
		return
	}
	pctx, cancel := context.WithCancel(ctx)
	rp := &runningPass{cancel: cancel, reason: list[0].reason, keys: map[Key]bool{}}
	for _, d := range list {
		rp.keys[Key{d.p.Server, d.p.Instance}] = true
	}
	if k.passes == nil {
		k.passes = map[string]*runningPass{}
	}
	k.passes[server] = rp
	k.wg.Add(1)
	k.mu.Unlock()
	go func() {
		defer k.wg.Done()
		defer func() {
			cancel()
			k.mu.Lock()
			delete(k.passes, server)
			k.mu.Unlock()
		}()
		for _, d := range list {
			if pctx.Err() != nil {
				return
			}
			k.passInstance(pctx, s, ts, syncApply, d)
		}
	}()
}

// probeAll is the light probe of every server (POST /warmup/inspect with probe and no tables). An instance that cannot be read is listed unreachable.
func (k *KeeperEngine) probeAll(ctx context.Context, s Settings, ts []target, now time.Time) []probeResult {
	req := wire.WarmInspectRequest{Probe: true, ReadingDatabase: "postgres"}
	// R7, every lossCheckSeconds: the blocks read from disk since the baseline, per policy, bring the next exact reading forward.
	loss := false
	k.mu.Lock()
	if s.Keeper.LossCheckSeconds > 0 && now.Sub(k.lossAt) >= time.Duration(s.Keeper.LossCheckSeconds)*time.Second {
		loss = true
		k.lossAt = now
	}
	k.mu.Unlock()
	if loss {
		req.Databases = refsOfTargets(ts)
		req.LossPercent = s.Keeper.LossTriggerPercent
		req.MaxRelations = s.Limits.MaxRelationsPerPolicy
	}
	servers, down := k.inspectServers(ctx, req)
	// The probe is also what getAutoPrewarm shows: it is stored at every tick of the keeper (a failed store is logged, the tick goes on).
	if err := k.Core.StoreProbe(ctx, BuildProbe(servers, down, now)); err != nil {
		k.log("warm-up: the light probe could not be stored", "error", err)
	}
	var out []probeResult
	newLoss := map[Key]bool{}
	for _, sv := range servers {
		for _, in := range sv.Instances {
			p := probeResult{Server: sv.ServerID, Instance: in.InstanceID, Port: in.Port, Role: in.Role, Group: in.Group, InRecovery: in.InRecovery,
				Autoprewarm: in.AutoprewarmRunning, Reachable: in.Error == ""}
			if t, err := time.Parse(time.RFC3339, in.PostmasterStart); err == nil {
				p.Start = t
			}
			if sb, ok := in.Settings["shared_buffers"]; ok {
				p.SharedBytes = unitBytes(sb.Setting, sb.Unit)
			}
			for _, pol := range in.Policies {
				if pol.LossDue {
					newLoss[Key{sv.ServerID, in.InstanceID}] = true
				}
			}
			out = append(out, p)
		}
	}
	if loss {
		k.mu.Lock()
		if k.lossDue == nil {
			k.lossDue = map[Key]bool{}
		}
		for key := range newLoss {
			k.lossDue[key] = true
		}
		k.mu.Unlock()
	}
	return out
}

func refsOfTargets(ts []target) []wire.WarmDatabaseRef {
	var refs []wire.WarmDatabaseRef
	idx := map[string]int{}
	for _, t := range ts {
		i, ok := idx[t.db]
		if !ok {
			i = len(refs)
			idx[t.db] = i
			refs = append(refs, wire.WarmDatabaseRef{Name: t.db})
		}
		refs[i].Policies = append(refs[i].Policies, t.ref())
	}
	return refs
}

// detectEvents compares the probe with the last one (start, promotion) and reads the tasks that ended since the last tick (moveEnd, newPartition). An
// event that is switched off is not looked for. An instance seen for the first time counts as a start when the keeper has no row for it (after a change
// of the leader the memory is empty, and an instance that has rows is not new).
func (k *KeeperEngine) detectEvents(ctx context.Context, s Settings, probes []probeResult, obs map[ObsKey]Observed, now time.Time) {
	known := map[Key]bool{}
	for _, o := range obs {
		known[Key{o.ServerID, o.InstanceID}] = true
	}
	var moveEnd, newPart bool
	k.mu.Lock()
	since := k.taskSeen
	k.taskSeen = now
	k.mu.Unlock()
	if !since.IsZero() && (s.Keeper.Events.MoveEnd || s.Keeper.Events.NewPartition) {
		kinds := []string{}
		if s.Keeper.Events.MoveEnd {
			kinds = append(kinds, moveEndKinds...)
		}
		if s.Keeper.Events.NewPartition {
			kinds = append(kinds, newPartKinds...)
		}
		if ended, err := k.Core.EndedTasksSince(ctx, kinds, since); err == nil {
			for kind, n := range ended {
				if n == 0 {
					continue
				}
				if kind == "partition.maintain" {
					newPart = true
				} else {
					moveEnd = true
				}
			}
		}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.probes == nil {
		k.probes = map[Key]probeMemo{}
	}
	if k.events == nil {
		k.events = map[Key]pendingEvent{}
	}
	set := func(key Key, reason string, since time.Time) {
		if _, ok := k.events[key]; !ok {
			k.events[key] = pendingEvent{reason, since}
		}
	}
	for _, p := range probes {
		if !p.Reachable {
			continue
		}
		key := Key{p.Server, p.Instance}
		prev, seen := k.probes[key]
		k.probes[key] = probeMemo{p.Start, p.InRecovery}
		since := now
		if !p.Start.IsZero() {
			since = p.Start
		}
		switch {
		case !seen && !known[key]:
			if s.Keeper.Events.Start {
				set(key, DueStart, since)
			}
		case seen && p.Start.After(prev.start):
			if s.Keeper.Events.Start {
				set(key, DueStart, since)
			}
		case seen && prev.inRecovery && !p.InRecovery:
			if s.Keeper.Events.Promotion {
				set(key, DuePromotion, now)
			}
		}
		if moveEnd {
			set(key, DueMoveEnd, now)
		}
		if newPart {
			set(key, DueNewPart, now)
		}
	}
}

// serve forgets the event of an instance whose pass started.
func (k *KeeperEngine) serve(key Key) {
	k.mu.Lock()
	delete(k.events, key)
	delete(k.lossDue, key)
	k.mu.Unlock()
}

func subjectOf(t target, server string, instance int) string {
	return "database:" + api.SubjectEscape(t.db) + "|tableschema:" + api.SubjectEscape(t.schema) + "|tablename:" + api.SubjectEscape(t.table) +
		"|server:" + api.SubjectEscape(server) + "|instance:" + strconv.Itoa(instance)
}

func instanceSubject(server string, instance int) string {
	return "server:" + api.SubjectEscape(server) + "|instance:" + strconv.Itoa(instance)
}

// sweepAlerts closes the alert of a policy that is gone, paused or no longer below target (the pass that changed the state closes it too; the sweep covers
// a policy that was deleted or switched off between passes).
func (k *KeeperEngine) sweepAlerts(ctx context.Context, ts []target, obs map[ObsKey]Observed) {
	if k.Alerts == nil {
		return
	}
	open, err := k.Alerts.Open(ctx, []string{AlertBelowTarget})
	if err != nil || len(open) == 0 {
		return
	}
	byID := map[int64]target{}
	for _, t := range ts {
		byID[t.id] = t
	}
	valid := map[string]bool{}
	for key, o := range obs {
		if t, ok := byID[key.Policy]; ok && o.State == "belowTarget" {
			valid[subjectOf(t, key.Server, key.Instance)] = true
		}
	}
	for _, a := range open {
		if !valid[a.Subject] {
			_ = k.Alerts.Clear(ctx, a.Kind, a.Subject)
		}
	}
}

// publishStates gives the metrics the policies by state (the gauges are of the last rows read).
func (k *KeeperEngine) publishStates(ts []target, obs map[ObsKey]Observed) {
	byID := map[int64]target{}
	for _, t := range ts {
		byID[t.id] = t
	}
	k.Metrics.setObserved(byID, obs)
}

// stateRow builds a row of warm_observed from what a pass found for one policy.
type policyFind struct {
	t        target
	st       wire.WarmPolicyState
	prev     Observed
	hasPrev  bool
	resident *int64
	readAt   *time.Time
}

func blockSizeOf(in wire.WarmInstanceInspect) int64 {
	if b, ok := in.Settings["block_size"]; ok {
		if n, err := strconv.ParseInt(b.Setting, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return 8192
}

func (k *KeeperEngine) findInstance(servers []ServerInspect, server string, instance int) (wire.WarmInstanceInspect, bool) {
	for _, sv := range servers {
		if sv.ServerID != server {
			continue
		}
		for _, in := range sv.Instances {
			if in.InstanceID == instance {
				return in, true
			}
		}
	}
	return wire.WarmInstanceInspect{}, false
}

// passInstance is the pass of one instance (design section 12, "What a pass does on an instance").
func (k *KeeperEngine) passInstance(ctx context.Context, s Settings, ts []target, syncApply bool, d dueInstance) {
	p := d.p
	key := Key{p.Server, p.Instance}
	started := k.now()
	k.serve(key)
	obsAll, err := k.Core.LoadObserved(ctx)
	if err != nil {
		k.log("warm-up: the keeper could not read its rows", "error", err)
		return
	}
	prevOf := func(id int64) (Observed, bool) {
		o, ok := obsAll[ObsKey{id, p.Server, p.Instance}]
		return o, ok
	}
	// 1. Sizes and plan signature, and the exact reading when one is due (single flight per instance: one pass per server at a time).
	var lastReading time.Time
	for _, t := range ts {
		if o, ok := prevOf(t.id); ok && o.ObservedAt != nil && o.ObservedAt.After(lastReading) {
			lastReading = *o.ObservedAt
		}
	}
	floor := ReadingFloor(s.Keeper.BufferReadIntervalSeconds, s.Keeper.BufferReadSecondsPerGiB, p.SharedBytes)
	read := lastReading.IsZero() || started.Sub(lastReading) >= floor || isEvent(d.reason) || d.reason == DueBelowTarget
	req := wire.WarmInspectRequest{Databases: refsOfTargets(ts), Exact: read, ReadBuffers: read, ReadingDatabase: "postgres", MaxRelations: s.Limits.MaxRelationsPerPolicy}
	timeout := time.Duration(s.Keeper.BufferReadTimeoutSeconds) * time.Second
	ictx, icancel := context.WithTimeout(ctx, timeout+30*time.Second)
	servers, down := k.inspectOneServer(ictx, p.Server, req)
	icancel()
	in, found := k.findInstance(servers, p.Server, p.Instance)
	if ctx.Err() != nil {
		return
	}
	if !found || in.Error != "" || down[p.Server] {
		// An instance that cannot be read is not a failed pass (the monitor raises serverDown): it waits, and is looked at at the next tick.
		k.writeWaiting(ctx, ts, obsAll, p, reasonUnreachable, started)
		return
	}
	blockSize := blockSizeOf(in)
	states := map[int64]wire.WarmPolicyState{}
	for _, st := range in.Policies {
		states[st.PolicyID] = st
	}
	figs, err := k.Core.figures(ctx, []ServerInspect{{ServerID: p.Server, Instances: []wire.WarmInstanceInspect{in}}}, s)
	if err != nil || len(figs) == 0 {
		k.log("warm-up: the budget of an instance could not be read", "server", p.Server, "instance", p.Instance, "error", err)
		return
	}
	budget := figs[0].BudgetBytes()

	// 2. The policies that apply, the budget, the residency.
	rows := map[int64]*Observed{}
	var sizes []PolicySize
	finds := map[int64]*policyFind{}
	for _, t := range ts {
		prev, hasPrev := prevOf(t.id)
		row := Observed{PolicyID: t.id, ServerID: p.Server, InstanceID: p.Instance, Role: roleOf(in.Role), LastPassAt: prev.LastPassAt, LastPassReason: prev.LastPassReason,
			ConsecutiveFailures: prev.ConsecutiveFailures, NextPassNotBefore: prev.NextPassNotBefore, ResidentBytes: prev.ResidentBytes, ObservedAt: prev.ObservedAt,
			PlanSignature: prev.PlanSignature, Cursor: prev.Cursor}
		rows[t.id] = &row
		st, ok := states[t.id]
		switch {
		case !ok || st.State == "absent":
			row.State, row.Reason, row.ResidentBytes, row.ObservedAt = "absent", "", nil, nil
			continue
		case in.Role == "standby" && !standbyWanted(s, syncApply, t):
			row.State, row.Reason = "off", "standbysOff"
			continue
		case st.State == "failed":
			row.State, row.Reason = "failed", st.Code
			continue
		}
		row.Relations, row.ExpectedBytes, row.ExpectedExact = st.Relations, st.ExpectedBytes, st.ExpectedExact
		f := &policyFind{t: t, st: st, prev: prev, hasPrev: hasPrev, resident: prev.ResidentBytes, readAt: prev.ObservedAt}
		if st.ResidentBytes != nil {
			t0 := started
			f.resident, f.readAt = st.ResidentBytes, &t0
			row.ResidentBytes, row.ObservedAt = st.ResidentBytes, &t0
		}
		finds[t.id] = f
		sizes = append(sizes, PolicySize{PolicyID: t.id, Priority: t.opts.Priority, Bytes: st.ExpectedBytes})
	}
	inBudget, over := Select(budget, sizes)
	for _, id := range over {
		row := rows[id]
		row.State, row.Reason = "overBudget", fmt.Sprintf("budget:%d", budget)
		delete(finds, id)
	}
	inSel := map[int64]bool{}
	for _, id := range inBudget {
		inSel[id] = true
	}

	// 3. What needs warming: below target minus hysteresis, and not a re-warm that the allowance of the hour no longer pays for.
	rewarm, _ := k.Core.LoadRewarm(ctx)
	left := RewarmLeft(s.Keeper.MaxRewarmMegabytesPerHour, rewarmRow(rewarm, key), started)
	var planned []*policyFind
	var rewarmNeed, allNeed int64
	for _, id := range inBudget {
		f := finds[id]
		row := rows[id]
		needs := NeedsWarming(f.resident, f.st.ExpectedBytes, f.t.opts.TargetPercent, s.Keeper.HysteresisPercent)
		if !needs {
			// At the target, or between target minus hysteresis and the target: no pass for a lost page.
			row.State, row.Reason = "warm", ""
			continue
		}
		need := f.st.ExpectedBytes
		if f.resident != nil {
			need -= *f.resident
		}
		if wasWarm(f.prev, f.hasPrev) {
			if left <= 0 || need > left {
				row.State, row.Reason = "belowTarget", reasonEvicted
				continue
			}
			left -= need
			rewarmNeed += need
		}
		allNeed += need
		row.State, row.Reason = "warming", ""
		planned = append(planned, f)
	}
	// A plan that changed (a partition was added, a table rewritten) drops the cursor: the new plan starts from its beginning.
	var pend []Pending
	for _, f := range planned {
		row := rows[f.t.id]
		pd := pendingOf(f.t, "")
		if c, ok := decodeCursor(f.prev.Cursor); ok && c.PolicyID == f.t.id && c.PlanSignature == f.st.PlanSignature && f.prev.PlanSignature == f.st.PlanSignature {
			pd.Cursor = &c
		}
		row.PlanSignature = f.st.PlanSignature
		pend = append(pend, pd)
	}
	for _, f := range finds {
		rows[f.t.id].PlanSignature = f.st.PlanSignature
	}
	byID := map[int64]target{}
	for _, t := range ts {
		byID[t.id] = t
	}
	sortPending(pend, byID)
	reason := d.reason
	pass := k.now()
	saveAll := func(rs map[int64]*Observed) {
		var list []Observed
		for _, r := range rs {
			list = append(list, *r)
		}
		wctx, cancel := bg(ctx)
		defer cancel()
		if err := k.Core.SaveObserved(wctx, list); err != nil {
			k.log("warm-up: the keeper could not write its rows", "error", err)
		}
	}
	if len(pend) == 0 {
		// Nothing to warm: the rows record what was read; the pass ends at once and is not audited (it read no block).
		for _, r := range rows {
			t := pass
			r.LastPassAt, r.LastPassReason = &t, reason
			r.ConsecutiveFailures, r.NextPassNotBefore = 0, nil
		}
		saveAll(rows)
		k.afterPass(ctx, s, ts, rows, byID, p, nil, started, 0, reason, false)
		return
	}
	saveAll(rows)

	// 4. Warm in slices; the pass ends when the plan is done, its time is spent, the allowance of the re-warm is spent, or the leader gives way.
	wctx, wcancel := context.WithTimeout(ctx, time.Duration(s.Keeper.MaxPassMinutes)*time.Minute)
	defer wcancel()
	var (
		blocks     int64
		allowance  = rewarmNeed > 0
		overspent  bool
		waitReason string
		waitSince  time.Time
	)
	var readLimit int
	if over, err := k.Core.ServerSettings(ctx); err == nil {
		for _, o := range over {
			if o.ServerID == p.Server && o.ReadLimitMegabytesPerSecond != nil {
				readLimit = *o.ReadLimitMegabytesPerSecond
			}
		}
	}
	// The re-warm bytes that this pass may read: what the plan said it needs plus one chunk of slack is not allowed; the pass stops when the share of
	// the blocks that belongs to re-warming (rewarmNeed / allNeed) exceeds what was left.
	var rewarmLeft0 = RewarmLeft(s.Keeper.MaxRewarmMegabytesPerHour, rewarmRow(rewarm, key), started)
	out := k.Super.Work(wctx, Job{Server: p.Server, InstanceID: p.Instance, Port: p.Port, Role: in.Role, Group: p.Group, Token: passToken(key), Part: PartKeeper,
		ReadLimitMegabytes: readLimit, Pending: pend}, Callbacks{
		OnSlice: func(_ context.Context, r SliceReport) error {
			blocks += r.Resp.BlocksPassed
			k.Metrics.addSlice(p.Server, p.Instance, r.Resp, blockSize)
			if allowance && allNeed > 0 {
				mine := blocks * blockSize * rewarmNeed / allNeed
				if mine > rewarmLeft0 {
					overspent = true
					wcancel()
				}
			}
			pend = r.Pending
			return nil
		},
		OnWait: func(_ context.Context, r string) {
			t := k.now()
			if waitReason != "" {
				k.Metrics.gaveWayAdd(ReasonName(waitReason), t.Sub(waitSince))
			}
			waitReason, waitSince = r, t
		},
	})
	pend = out.Pending
	ended := k.now()
	if waitReason != "" {
		k.Metrics.gaveWayAdd(ReasonName(waitReason), ended.Sub(waitSince))
	}
	k.Metrics.addPass(reason, ended.Sub(started))

	// 5. The exact reading after the pass, the rows, the allowance, the alerts, the audit.
	post := map[int64]wire.WarmPolicyState{}
	if blocks > 0 {
		rctx, rcancel := bg(ctx)
		rreq := wire.WarmInspectRequest{Databases: refsOfTargets(ts), Exact: false, ReadBuffers: true, ReadingDatabase: "postgres", MaxRelations: s.Limits.MaxRelationsPerPolicy}
		if sv, _ := k.inspectOneServer(rctx, p.Server, rreq); len(sv) > 0 {
			if in2, ok := k.findInstance(sv, p.Server, p.Instance); ok && in2.Error == "" {
				for _, st := range in2.Policies {
					post[st.PolicyID] = st
				}
			}
		}
		rcancel()
	}
	failed := out.State == WorkFailed
	for _, f := range planned {
		row := rows[f.t.id]
		if st, ok := post[f.t.id]; ok && st.ResidentBytes != nil {
			t0 := ended
			row.ResidentBytes, row.ObservedAt = st.ResidentBytes, &t0
			row.ExpectedBytes = st.ExpectedBytes
		}
		var pd *Pending
		for i := range pend {
			if pend[i].ID == f.t.id {
				pd = &pend[i]
			}
		}
		switch {
		case pd != nil && pd.Code != "":
			row.State, row.Reason = "failed", pd.Code
		case pd != nil && pd.Skipped:
			row.State, row.Reason = "waiting", "tableLocked"
		case AtTarget(row.ResidentBytes, row.ExpectedBytes, f.t.opts.TargetPercent):
			row.State, row.Reason = "warm", ""
		case out.State == WorkDone || out.State == WorkInterrupted && overspent:
			row.State, row.Reason = "belowTarget", ""
			if wasWarm(f.prev, f.hasPrev) {
				row.State, row.Reason = "belowTarget", reasonLost
			}
			if overspent {
				row.Reason = reasonEvicted
			}
		default:
			row.State, row.Reason = "waiting", out.Reason
			if out.Reason == "" {
				row.Reason = "interrupted"
			}
			if out.State == WorkFailed {
				row.State, row.Reason = "failed", out.Code
			}
		}
		row.Cursor = nil
		if pd != nil && pd.Cursor != nil && out.State != WorkDone && row.State != "failed" {
			if raw, err := json.Marshal(pd.Cursor); err == nil {
				row.Cursor = raw
			}
		}
	}
	for _, r := range rows {
		t := ended
		r.LastPassAt, r.LastPassReason = &t, reason
		if failed {
			r.ConsecutiveFailures++
			r.NextPassNotBefore = nil
			nb := ended.Add(Backoff(time.Duration(s.Keeper.IntervalSeconds)*time.Second, r.ConsecutiveFailures, time.Duration(s.Keeper.MaxFailureBackoffMinutes)*time.Minute))
			r.NextPassNotBefore = &nb
		} else if out.State == WorkDone || out.State == WorkInterrupted || out.State == WorkCanceled || out.State == WorkSkipped {
			r.ConsecutiveFailures, r.NextPassNotBefore = 0, nil
		}
	}
	if blocks > 0 && rewarmNeed > 0 && allNeed > 0 {
		charge := blocks * blockSize * rewarmNeed / allNeed
		wctx2, c2 := bg(ctx)
		_ = k.Core.AddRewarm(wctx2, key, HourOf(ended), charge)
		c2()
	}
	saveAll(rows)
	k.afterPass(ctx, s, ts, rows, byID, p, &out, started, blocks, reason, failed)
}

// inspectOneServer reads one server (the pass of an instance reads its own server, not the cluster).
func (k *KeeperEngine) inspectOneServer(ctx context.Context, server string, req wire.WarmInspectRequest) ([]ServerInspect, map[string]bool) {
	if si, ok := k.Inspect.(ServerInspector); ok {
		r, err := si.InspectServer(ctx, server, req)
		if err != nil {
			return nil, map[string]bool{server: true}
		}
		r.ServerID = server
		return []ServerInspect{r}, nil
	}
	all, down := k.inspectServers(ctx, req)
	var out []ServerInspect
	for _, sv := range all {
		if sv.ServerID == server {
			out = append(out, sv)
		}
	}
	return out, down
}

func roleOf(r string) string {
	if r == "standby" {
		return "standby"
	}
	return "primary"
}

func wasWarm(prev Observed, has bool) bool {
	return has && (prev.State == "warm" || prev.Reason == reasonLost || prev.Reason == reasonEvicted)
}

func decodeCursor(raw json.RawMessage) (wire.WarmCursor, bool) {
	var c wire.WarmCursor
	if len(raw) == 0 || json.Unmarshal(raw, &c) != nil {
		return c, false
	}
	return c, true
}

// writeWaiting records an instance that could not be read: the policies of it wait with the reason, the readings and the passes stay as they were.
func (k *KeeperEngine) writeWaiting(ctx context.Context, ts []target, obs map[ObsKey]Observed, p probeResult, reason string, now time.Time) {
	var list []Observed
	for _, t := range ts {
		o, ok := obs[ObsKey{t.id, p.Server, p.Instance}]
		if !ok {
			continue // nothing was ever read here: no row to say it waits
		}
		o.State, o.Reason = "waiting", reason
		list = append(list, o)
	}
	wctx, cancel := bg(ctx)
	defer cancel()
	_ = k.Core.SaveObserved(wctx, list)
}

// afterPass raises and clears the alerts of the instance, and writes the audit event of a pass that read at least one block.
func (k *KeeperEngine) afterPass(ctx context.Context, s Settings, ts []target, rows map[int64]*Observed, byID map[int64]target, p probeResult, out *Outcome, started time.Time, blocks int64, reason string, failed bool) {
	now := k.now()
	if blocks > 0 && k.Audit != nil {
		k.Audit(context.WithoutCancel(ctx), "warmupKeeperPass", map[string]any{"reason": reason, "server": p.Server, "instance": p.Instance, "blocksRead": blocks})
	}
	if k.Alerts == nil {
		return
	}
	wait := time.Duration(s.Alerts.BelowTargetMinutes) * time.Minute
	overBudget := false
	failures := 0
	for id, r := range rows {
		t := byID[id]
		subj := subjectOf(t, p.Server, p.Instance)
		okey := ObsKey{id, p.Server, p.Instance}
		if r.State == "overBudget" {
			overBudget = true
		}
		if r.ConsecutiveFailures > failures {
			failures = r.ConsecutiveFailures
		}
		k.mu.Lock()
		if k.below == nil {
			k.below = map[ObsKey]time.Time{}
		}
		// The alert follows an exact reading (rule 9): below target for longer than alerts.belowTargetMinutes, while the policy is not waiting,
		// overBudget or off. A reading that shows the target ends it.
		raise := false
		switch {
		case r.State == "belowTarget" && r.ObservedAt != nil:
			since, ok := k.below[okey]
			if !ok {
				since = *r.ObservedAt
				k.below[okey] = since
			}
			raise = now.Sub(since) > wait
		default:
			delete(k.below, okey)
		}
		k.mu.Unlock()
		if raise {
			_ = k.Alerts.Raise(ctx, AlertBelowTarget, "warning", subj, fmt.Sprintf("%s.%s.%s is below its target on instance %d of server %s.", t.db, t.schema, t.table, p.Instance, p.Server))
		} else {
			_ = k.Alerts.Clear(ctx, AlertBelowTarget, subj)
		}
	}
	isubj := instanceSubject(p.Server, p.Instance)
	if overBudget {
		_ = k.Alerts.Raise(ctx, AlertBudgetExceeded, "warning", isubj, fmt.Sprintf("A policy does not fit the warm-up budget of instance %d of server %s.", p.Instance, p.Server))
	} else {
		_ = k.Alerts.Clear(ctx, AlertBudgetExceeded, isubj)
	}
	if failures >= failingAfter {
		_ = k.Alerts.Raise(ctx, AlertFailing, "warning", isubj, fmt.Sprintf("The warm-up passes of instance %d of server %s failed %d times in a row.", p.Instance, p.Server, failures))
	} else if !failed {
		_ = k.Alerts.Clear(ctx, AlertFailing, isubj)
	}
}

// markUnreachable writes the state waiting with the reason unreachable on the rows of an instance that could not be probed, once (the rows keep their
// readings, and the next probe that reads the instance lets the passes go on).
func (k *KeeperEngine) markUnreachable(ctx context.Context, ts []target, obs map[ObsKey]Observed, p probeResult) {
	var list []Observed
	for _, t := range ts {
		if o, ok := obs[ObsKey{t.id, p.Server, p.Instance}]; ok && !(o.State == "waiting" && o.Reason == reasonUnreachable) {
			o.State, o.Reason = "waiting", reasonUnreachable
			list = append(list, o)
		}
	}
	if len(list) == 0 {
		return
	}
	wctx, cancel := bg(ctx)
	defer cancel()
	_ = k.Core.SaveObserved(wctx, list)
}
