// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdckeeper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

// Records is the record side of the keeper.
type Records interface {
	ListMirrors(ctx context.Context) ([]cdcstore.Mirror, error)
	ListTables(ctx context.Context, id int64) ([]cdcstore.TableRecord, error)
}

// guarded says whether a mirror in the state has the guard made (from preparing's step 5 on until it is released).
func guarded(state string) bool {
	switch state {
	case "snapshotting", "streaming", "degraded", "paused", "stopping", "cutover", "finishing", "broken":
		return true
	}
	return false
}

// Keeper is the guard and alert pass of the leader.
type Keeper struct {
	Records Records
	Nodes   Nodes
	Sink    AlertSink
	// Enabled reads cdc.enabled; a pass with the switch off and no mirror only closes the alerts.
	Enabled func(ctx context.Context) (bool, error)
	// LagWarnSeconds is cdc.lagWarnSeconds (default 60 when nil).
	LagWarnSeconds func(ctx context.Context) (int, error)
	// Unsealed lists the servers that cannot open the key of the credential store; nil: none.
	Unsealed func(ctx context.Context) ([]string, error)
	// Observed returns what the observer of the source of a mirror last read; nil, or ok false: nothing (the observer alerts of the mirror stay as they are).
	Observed func(mirrorID int64) (Observation, bool)
	// Repair starts the repair of a mirror (the task cdc.guard.repair); nil: the pass only reports. It is called once for a finding set that changed.
	Repair func(ctx context.Context, mirrorID int64) error
	// Audit records the events of the keeper (cdc.guardBroken) with the mirror id and codes, never a secret or a value; nil records none.
	Audit func(ctx context.Context, action string, details map[string]any)
	// Event writes a line to the journal of a mirror; nil writes none.
	Event func(ctx context.Context, mirrorID int64, code, table string, detail any) error
	// AutoRepair reads cdc.guardRepair: whether the keeper makes a missing guard again by itself (false and nil: it only reports, design section 6).
	AutoRepair func(ctx context.Context) bool
	// AuditEvery is cdc.guardAuditSeconds: the least time between two audits of one mirror (0: every pass).
	AuditEvery func(ctx context.Context) time.Duration
	// Cutover returns the code that the open cutover of a mirror stopped with; nil: the alert is not raised.
	Cutover func(ctx context.Context, mirrorID int64) string
	// Packages lists the servers that lack the package of change data capture; SourceKind says the kind of a source. Both nil: cdcPackageMissing is not raised.
	Packages   func(ctx context.Context) []string
	SourceKind func(ctx context.Context, sourceID int64) string
	// Now is the clock (time.Now when nil).
	Now func() time.Time
	// ServiceRole is the role the control plane connects as.
	ServiceRole string
	// Metrics counts the passes; the zero value is ready.
	Metrics Metrics

	mu       sync.Mutex
	reported map[int64]string // the finding set last reported per mirror
	repairs  map[int64]*repairTry
	audits   map[int64]*auditCache
}

// ErrDisabled is returned by a pass that found the switch off and nothing to look after.
var ErrDisabled = errors.New("mirroring is off")

// PassResult is what a pass did.
type PassResult struct {
	Conditions []Condition
	Repaired   []int64
	Unread     []int64
}

// Pass runs one pass. A read of the records that fails ends it with the error and changes no alert.
func (k *Keeper) Pass(ctx context.Context) (PassResult, error) {
	res, err := k.pass(ctx)
	if err != nil {
		k.Metrics.errors.Add(1)
	}
	return res, err
}

func findingKey(fs []cdcguard.Finding) string {
	ss := make([]string, len(fs))
	for i, f := range fs {
		ss[i] = f.String()
	}
	sort.Strings(ss)
	return strings.Join(ss, "\n")
}

func (k *Keeper) pass(ctx context.Context) (PassResult, error) {
	var res PassResult
	mirrors, err := k.Records.ListMirrors(ctx)
	if err != nil {
		return res, fmt.Errorf("the mirrors: %w", err)
	}
	k.Metrics.record(mirrors)
	snap := Snapshot{LagWarnSeconds: 60}
	if k.LagWarnSeconds != nil {
		if v, err := k.LagWarnSeconds(ctx); err == nil && v > 0 {
			snap.LagWarnSeconds = v
		}
	}
	needPackage := false
	unread := map[int64]bool{}
	for _, m := range mirrors {
		f := MirrorFacts{ID: m.ID, Name: m.Name, State: m.State, StateDetail: m.StateDetail, LagSeconds: -1, GuardRead: true}
		f.LagSeconds = lagFromSummary(m)
		if m.State == "cutover" && k.Cutover != nil {
			f.CutoverCode = k.Cutover(ctx, m.ID)
		}
		if k.SourceKind != nil && active(m.State) && k.SourceKind(ctx, m.SourceID) != "postgres" {
			needPackage = true
		}
		if k.Observed != nil {
			if o, ok := k.Observed(m.ID); ok {
				f.Observed = &o
			} else {
				unread[m.ID] = true // no fresh reading: the observer alerts it has are kept
			}
		}
		recs, err := k.Records.ListTables(ctx, m.ID)
		if err != nil {
			return res, fmt.Errorf("the tables of mirror %d: %w", m.ID, err)
		}
		for _, r := range recs {
			if r.State == "blocked" {
				f.Blocked = append(f.Blocked, BlockedTable{r.TargetSchema, r.TargetTable, r.BlockedCode})
			}
			if r.Kind == "reference" && r.State != "excluded" && r.State != "released" {
				f.ReferenceTables = append(f.ReferenceTables, r.TargetSchema+"."+r.TargetTable)
			}
		}
		if guarded(m.State) {
			fs, ok, _ := k.auditCached(ctx, m, TablesOf(recs))
			f.Guard, f.GuardRead = fs, ok
			if !ok {
				unread[m.ID] = true
				res.Unread = append(res.Unread, m.ID)
			} else {
				if k.changed(m.ID, fs) {
					k.onFindings(ctx, m, fs)
				}
				k.maybeRepair(ctx, m, fs, &res)
			}
		}
		snap.Mirrors = append(snap.Mirrors, f)
	}
	if needPackage && k.Packages != nil {
		snap.PackageMissing = k.Packages(ctx)
	}
	if k.Unsealed != nil && len(mirrors) > 0 {
		if s, err := k.Unsealed(ctx); err == nil {
			snap.UnsealedServers = s
		}
	}
	res.Conditions = EvaluateAlerts(snap)
	k.Metrics.setFindings(snap)
	k.Metrics.passes.Add(1)
	if k.Sink != nil {
		if err := Reconcile(ctx, k.Sink, res.Conditions, unread); err != nil {
			return res, fmt.Errorf("the alerts: %w", err)
		}
	}
	return res, nil
}

// audit reads the guard on every server that holds the database and returns the findings; ok is false when a server could not be read.
func (k *Keeper) audit(ctx context.Context, m cdcstore.Mirror, tables []GuardTable) ([]cdcguard.Finding, bool) {
	if k.Nodes == nil || len(tables) == 0 {
		return nil, true
	}
	servers, err := k.Nodes.Servers(ctx, m.Database)
	if err != nil {
		return nil, false
	}
	exp := cdcguard.Expected{MirrorID: m.ID, ServiceRole: k.ServiceRole, TableOIDs: oids(m)}
	var out []cdcguard.Finding
	held := map[string]bool{} // a table of the kind local that some server holds
	for _, srv := range servers {
		obs, err := k.Nodes.Observe(ctx, m.Database, srv, m.ID, plain(tables))
		if err != nil {
			return nil, false
		}
		for _, ot := range obs.Tables {
			if ot.Exists {
				held[ot.Table.Schema+"."+ot.Table.Name] = true
			}
		}
		out = append(out, cdcguard.Audit(exp, obs)...)
	}
	// a local table lives on one server only: the others do not have it, which is no finding while one server does
	local := map[string]bool{}
	for _, gt := range tables {
		if gt.Kind == cdcguard.KindLocal {
			local[gt.Table.Schema+"."+gt.Table.Name] = true
		}
	}
	kept := out[:0]
	for _, f := range out {
		if f.Code == cdcguard.FTableMissing && local[f.Table] && held[f.Table] {
			continue
		}
		kept = append(kept, f)
	}
	return kept, true
}

// oids: the OID of a table is recorded in the progress summary when the guard is made; none known means the audit does not compare it.
func oids(m cdcstore.Mirror) map[string]int64 { return nil }

func (k *Keeper) changed(id int64, fs []cdcguard.Finding) bool {
	key := findingKey(fs)
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.reported == nil {
		k.reported = map[int64]string{}
	}
	if k.reported[id] == key {
		return false
	}
	k.reported[id] = key
	return key != ""
}

// onFindings reports a new finding set once: the audit event and the journal line. The repair is separate (maybeRepair): it is tried again until the findings are gone.
func (k *Keeper) onFindings(ctx context.Context, m cdcstore.Mirror, fs []cdcguard.Finding) {
	codes := map[string]bool{}
	for _, f := range fs {
		codes[f.Code] = true
	}
	var list []string
	for c := range codes {
		list = append(list, c)
	}
	sort.Strings(list)
	if k.Audit != nil {
		k.Audit(ctx, "cdc.guardBroken", map[string]any{"mirrorId": m.ID, "codes": list})
	}
	if k.Event != nil {
		_ = k.Event(ctx, m.ID, "guard_broken", "", map[string]any{"codes": list})
	}
	k.Metrics.guardBroken.Add(1)
}

// EnsureServer makes the guard of every guarded mirror on a server (the hook of a rebalance, before a bucket moves to it). A mirror's failure is returned after the others.
func (k *Keeper) EnsureServer(ctx context.Context, database, server string) error {
	mirrors, err := k.Records.ListMirrors(ctx)
	if err != nil {
		return err
	}
	var first error
	for _, m := range mirrors {
		if m.Database != database || !guarded(m.State) {
			continue
		}
		recs, err := k.Records.ListTables(ctx, m.ID)
		if err == nil {
			err = EnsureServer(ctx, k.Nodes, m, k.ServiceRole, server, TablesOf(recs))
		}
		if err != nil && first == nil {
			first = err
		}
	}
	return first
}

// Metrics are the counters of the keeper, in the Prometheus text of kingresd.
type Metrics struct {
	passes, errors, guardBroken atomic.Int64
	mu                          sync.Mutex
	states                      map[string]int
	findings                    map[int64]int
}

func (m *Metrics) record(mirrors []cdcstore.Mirror) {
	st := map[string]int{}
	for _, x := range mirrors {
		st[x.State]++
	}
	m.mu.Lock()
	m.states = st
	m.mu.Unlock()
}

func (m *Metrics) setFindings(s Snapshot) {
	f := map[int64]int{}
	for _, x := range s.Mirrors {
		f[x.ID] = len(x.Guard)
	}
	m.mu.Lock()
	m.findings = f
	m.mu.Unlock()
}

// WriteText writes the metrics. Labels are numeric ids and states, never a host or a table name (design section 21).
func (m *Metrics) WriteText(out io.Writer) {
	w := func(format string, args ...any) { fmt.Fprintf(out, format, args...) }
	m.mu.Lock()
	states := make([]string, 0, len(m.states))
	for s := range m.states {
		states = append(states, s)
	}
	sort.Strings(states)
	ids := make([]int64, 0, len(m.findings))
	for id := range m.findings {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	w("# TYPE kingres_cdc_mirrors gauge\n")
	for _, s := range states {
		w("kingres_cdc_mirrors{state=%q} %d\n", s, m.states[s])
	}
	w("# TYPE kingres_cdc_guard_findings gauge\n")
	for _, id := range ids {
		w("kingres_cdc_guard_findings{mirror=\"%d\"} %d\n", id, m.findings[id])
	}
	m.mu.Unlock()
	w("# TYPE kingres_cdc_keeper_passes_total counter\nkingres_cdc_keeper_passes_total %d\n", m.passes.Load())
	w("# TYPE kingres_cdc_errors_total counter\nkingres_cdc_errors_total{code=\"keeper_pass\"} %d\n", m.errors.Load())
	w("# TYPE kingres_cdc_guard_broken_total counter\nkingres_cdc_guard_broken_total %d\n", m.guardBroken.Load())
}

// active says whether a mirror in the state runs or may be started again (the states that need the runner's package).
func active(state string) bool {
	switch state {
	case "preparing", "snapshotting", "streaming", "degraded", "paused", "cutover", "finishing":
		return true
	}
	return false
}
