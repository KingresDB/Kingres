// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgconfig

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The readiness result of one configuration change (issue 117, design config-readiness-issue117.md, ADR 0088).

// Results of a change, a row and a server.
const (
	ReadyReady      = "ready"
	ReadyNotReady   = "notReady"
	ReadyBlocked    = "blocked"
	ReadyUnknown    = "unknown"
	ReadySuperseded = "superseded"
)

// States of one row or one instance on one server.
const (
	ItemEffective      = "effective"
	ItemWaiting        = "waiting"
	ItemPendingRestart = "pendingRestart"
	ItemFailed         = "failed"
	ItemOverridden     = "overridden"
	ItemUnreachable    = "unreachable"
	ItemUnknown        = "unknown"
)

// Effects of a change on sessions that are open already.
const (
	EffectFollowReload = "followReload"
	EffectNewOnly      = "newConnectionsOnly"
	EffectRestart      = "afterRestart"
)

// maxReadAttempts is how often the leader reads the servers again when the stored revision or a primary moved while it read.
const maxReadAttempts = 3

// notAssessed is what the result never covers.
var notAssessed = []string{
	"sessions that ran SET for the parameter themselves keep their own value",
	"role level settings (ALTER ROLE ... SET) are not read",
	"a connection pooler and the session settings it sends are not read",
}

// ErrNoReadinessSubject is returned when the revision, change or task asked for does not exist or recorded no change.
var ErrNoReadinessSubject = errors.New("no such change")

// ReadinessQuery selects the change and narrows the check. Exactly one of ChangeID, Revision and TaskID is set.
type ReadinessQuery struct {
	ChangeID, Revision, TaskID int64
	// Servers narrows the check to these servers (the entry nodes that receive traffic); empty: every server the change concerns.
	Servers []string
	// Database is a database whose stored database level value would override the change.
	Database string
}

// severity orders the states of an item: the higher one decides the state of the server.
func severity(state string) int {
	switch state {
	case ItemFailed:
		return 6
	case ItemOverridden:
		return 5
	case ItemPendingRestart:
		return 4
	case ItemUnreachable:
		return 3
	case ItemUnknown:
		return 2
	case ItemWaiting:
		return 1
	}
	return 0
}

// resultOf maps an item state to the result it gives.
func resultOf(state string) string {
	switch state {
	case ItemEffective:
		return ReadyReady
	case ItemWaiting:
		return ReadyNotReady
	case ItemUnreachable, ItemUnknown:
		return ReadyUnknown
	}
	return ReadyBlocked
}

// rankResult orders results: the higher one wins when rows or servers are combined.
func rankResult(r string) int {
	switch r {
	case ReadySuperseded:
		return 4
	case ReadyBlocked:
		return 3
	case ReadyUnknown:
		return 2
	case ReadyNotReady:
		return 1
	}
	return 0
}

func worseResult(a, b string) string {
	if rankResult(b) > rankResult(a) {
		return b
	}
	return a
}

// sessionEffectOf says what reaches an open session for a row.
func sessionEffectOf(meta Setting, known bool, level string) string {
	switch {
	case level == LevelDatabase:
		return EffectNewOnly
	case !known:
		return EffectNewOnly
	case meta.Context == "postmaster":
		return EffectRestart
	case meta.Context == "backend" || meta.Context == "superuser-backend":
		return EffectNewOnly
	}
	return EffectFollowReload
}

// concerns says whether a server is in the scope of a row.
func concerns(r changeRow, s srv) bool {
	switch r.Level {
	case LevelServerGroup:
		return s.Group != "" && s.Group == r.Scope
	case LevelServer:
		return s.ID == r.Scope
	}
	return true
}

func scopeName(level, scope string) string {
	if level == LevelCluster {
		return LevelCluster
	}
	return level + "@" + scope
}

// instState is the state of one instance for one parameter: expected is the value the stored configuration gives (nil: no stored value applies).
func instState(meta Setting, s Setting, expected *string) (state, detail string) {
	switch {
	case s.Error != "":
		return ItemFailed, s.Error
	case s.PendingRestart:
		return ItemPendingRestart, "PostgreSQL holds the value and needs a restart of the instance"
	}
	if expected != nil {
		if sameValue(meta, *expected, s.Setting) {
			return ItemEffective, ""
		}
		return ItemWaiting, "the instance runs " + Format(meta, s.Setting) + " and has not reloaded the new value yet"
	}
	// No stored value applies: the instance must not take the value from the override file any more.
	if s.Source == "configuration file" && filepath.Base(s.SourceFile) == instance.ConfigFileName {
		return ItemWaiting, "the instance still runs the removed value from the override file"
	}
	return ItemEffective, ""
}

// readinessInput is everything the evaluation needs, already read.
type readinessInput struct {
	rows   []changeRow
	later  map[int64]int64
	sn     *snapshot
	filter map[string]bool
	db     string
	now    time.Time
}

// evaluateReadiness is the whole decision, free of any read: it turns the rows of a change and one snapshot of the servers into the result.
func evaluateReadiness(in readinessInput) api.ConfigReadiness {
	sn := in.sn
	out := api.ConfigReadiness{BasedOnRevision: sn.rev, ObservedAt: in.now.UTC(), Changes: []api.ConfigReadinessChange{}, Servers: []api.ConfigReadinessServer{},
		Outstanding: []api.ConfigReadinessOutstand{}, Primaries: []api.ConfigReadinessPrimary{},
		Coverage: api.ConfigReadinessCoverage{FreshConnections: "assessed", NotAssessed: append([]string{}, notAssessed...)}}
	if in.db == "" {
		// A stored database level value overrides a file level change only in its own database, and it is read only for the database that is named.
		out.Coverage.NotAssessed = append(out.Coverage.NotAssessed, "database level settings (ALTER DATABASE ... SET) are not read unless a database is named")
	}
	names := map[string]bool{}
	for _, r := range in.rows {
		names[strings.ToLower(r.Name)] = true
	}
	// The servers of the check: the ones some row concerns, narrowed by the filter.
	type srvAcc struct {
		s     srv
		items []api.ConfigReadinessItem
		inst  map[int]*api.ConfigReadinessInstance
		res   string
		worst string
	}
	accs := map[string]*srvAcc{}
	var order []string
	for _, s := range sn.servers {
		if len(in.filter) > 0 && !in.filter[s.ID] {
			continue
		}
		for _, r := range in.rows {
			if concerns(r, s) {
				if accs[s.ID] == nil {
					accs[s.ID] = &srvAcc{s: s, inst: map[int]*api.ConfigReadinessInstance{}, res: ReadyReady, worst: ItemEffective}
					order = append(order, s.ID)
				}
				break
			}
		}
	}
	sort.Strings(order)
	effects := map[string]bool{}
	rowResults := make([]string, len(in.rows))
	for i, r := range in.rows {
		meta, known := sn.metaBy[strings.ToLower(r.Name)]
		ch := api.ConfigReadinessChange{ChangeID: r.ID, Revision: r.Revision, TaskID: r.TaskID, Name: r.Name, Level: r.Level, RequestedValue: r.New,
			SessionEffect: sessionEffectOf(meta, known, r.Level)}
		if r.Level != LevelCluster {
			ch.ScopeID = strp(r.Scope)
		}
		effects[ch.SessionEffect] = true
		if ch.SessionEffect == EffectNewOnly {
			out.Coverage.SessionRenewalRequired = true
		}
		res := ReadyReady
		if later := in.later[r.ID]; later != 0 {
			ch.SupersededBy = &later
			res = ReadySuperseded
		}
		lname := strings.ToLower(r.Name)
		overs := toOverrides(sn.overridesOf(lname))
		for _, id := range order {
			a := accs[id]
			if !concerns(r, a.s) {
				continue
			}
			item := api.ConfigReadinessItem{ChangeID: r.ID}
			st := sn.states[id]
			switch {
			case st == nil:
				item.State = ItemUnreachable
				item.Detail = strp("the server did not answer")
			case r.Level == LevelDatabase:
				readDatabaseRow(&item, sn, st, r, lname)
			case !known:
				item.State = ItemUnknown
				item.Detail = strp("PostgreSQL on the leader's server does not know the parameter")
			default:
				readFileRow(&item, a.s, sn, st, r, meta, lname, overs, in.db, a.inst)
			}
			if item.State == "" {
				item.State = ItemEffective
			}
			if item.State == ItemEffective && st != nil && st.Revision < r.Revision {
				item.State = ItemWaiting
				item.Detail = strp(fmt.Sprintf("the server holds configuration revision %d, the change is revision %d", st.Revision, r.Revision))
			}
			if item.State == ItemEffective && st != nil {
				if f, ok := sn.stored[id]; ok && f.State == StateFailed {
					if e, bad := f.Errors[lname]; bad {
						item.State, item.Detail = ItemFailed, strp(e)
					} else if e, bad := f.Errors["(server)"]; bad {
						item.State, item.Detail = ItemFailed, strp(e)
					}
				}
			}
			a.items = append(a.items, item)
			if severity(item.State) > severity(a.worst) {
				a.worst = item.State
			}
			res = worseResult(res, resultOf(item.State))
		}
		ch.Result = res
		rowResults[i] = res
		out.Changes = append(out.Changes, ch)
	}
	if len(effects) == 1 {
		for e := range effects {
			out.Coverage.ExistingSessions = e
		}
	} else if len(effects) > 1 {
		out.Coverage.ExistingSessions = "mixed"
	} else {
		out.Coverage.ExistingSessions = EffectFollowReload
	}
	overall := ReadyReady
	for _, r := range rowResults {
		overall = worseResult(overall, r)
	}
	for _, id := range order {
		a := accs[id]
		x := api.ConfigReadinessServer{ServerID: id, Result: resultOf(a.worst), Items: a.items, Instances: []api.ConfigReadinessInstance{}}
		if t, ok := sn.seen[id]; ok {
			tt := t.UTC()
			x.ObservedAt = &tt
			if st := sn.states[id]; st != nil {
				rev := st.Revision
				x.AppliedRevision = &rev
			}
		}
		ids := make([]int, 0, len(a.inst))
		for k := range a.inst {
			ids = append(ids, k)
		}
		sort.Ints(ids)
		for _, k := range ids {
			x.Instances = append(x.Instances, *a.inst[k])
		}
		out.Servers = append(out.Servers, x)
		if a.worst != ItemEffective {
			out.Outstanding = append(out.Outstanding, api.ConfigReadinessOutstand{ServerID: id, State: a.worst})
		}
	}
	// Rows without a server to look at (a server group that has no server now) cannot be certified.
	for i, r := range in.rows {
		if rowResults[i] == ReadyReady && len(in.filter) == 0 {
			none := true
			for _, id := range order {
				if concerns(r, accs[id].s) {
					none = false
				}
			}
			if none {
				out.Changes[i].Result = ReadyUnknown
				overall = worseResult(overall, ReadyUnknown)
				d := "no server is in the scope of the change now"
				out.Detail = &d
			}
		}
	}
	out.Result = overall
	gs := make([]int, 0, len(sn.primaries))
	for g := range sn.primaries {
		gs = append(gs, int(g))
	}
	sort.Ints(gs)
	for _, g := range gs {
		out.Primaries = append(out.Primaries, api.ConfigReadinessPrimary{ShardGroupID: int32(g), ServerID: sn.primaries[int32(g)]})
	}
	return out
}

// readFileRow decides one row of the cluster, server group or server level on one server that answered.
func readFileRow(item *api.ConfigReadinessItem, s srv, sn *snapshot, st *StateResponse, r changeRow, meta Setting, lname string, overs []Override, database string, insts map[int]*api.ConfigReadinessInstance) {
	win, has := Pick(overs, s.ID, s.Group)
	var expected *string
	if has {
		v := win.Value
		expected = &v
		item.RequestedValue = strp(Format(meta, v))
	}
	// A database level value of the asked database wins over every file level in that database.
	if database != "" {
		for _, v := range sn.values {
			if v.Level == LevelDatabase && v.Scope == database && strings.EqualFold(v.Name, lname) && r.New != nil {
				item.State = ItemOverridden
				item.OverriddenBy = strp(scopeName(LevelDatabase, database))
				item.Detail = strp("in the database " + database + " the value set for the database wins")
				return
			}
		}
	}
	if r.New != nil && (!has || win.Level != r.Level || win.Scope != r.Scope) {
		item.State = ItemOverridden
		if has {
			item.OverriddenBy = strp(scopeName(win.Level, win.Scope))
			item.Detail = strp("the value of " + scopeName(win.Level, win.Scope) + " wins on this server")
		} else {
			item.Detail = strp("no stored value applies to this server any more")
		}
		return
	}
	if len(st.Observed) == 0 {
		item.State = ItemUnknown
		item.Detail = strp("the server is of a build that does not report the value on every instance")
		return
	}
	worst, worstDetail := ItemEffective, ""
	var shown *string
	for _, in := range st.Instances {
		x := insts[in.ID]
		if x == nil {
			x = &api.ConfigReadinessInstance{InstanceID: in.ID, Role: in.Role, State: ItemEffective}
			insts[in.ID] = x
		}
		var state, detail string
		var val *string
		ns, ok := in.Named[lname]
		switch {
		case !in.Running:
			state, detail = ItemUnknown, "the instance is not running; it reads the configuration when it starts"
		case !ok:
			state, detail = ItemUnknown, "the instance does not report the parameter"
		default:
			state, detail = instState(meta, ns, expected)
			v := Format(meta, ns.Setting)
			val = &v
		}
		if severity(state) > severity(x.State) {
			x.State = state
			if detail != "" {
				x.Detail = strp(r.Name + ": " + detail)
			}
		}
		if x.EffectiveValue == nil {
			x.EffectiveValue = val
		}
		if severity(state) > severity(worst) {
			worst, worstDetail = state, "instance "+fmt.Sprint(in.ID)+": "+detail
		}
		if in.ID == cluster.NodeID {
			shown = val
		}
	}
	if len(st.Instances) == 0 {
		worst, worstDetail = ItemUnknown, "the server reports no instance"
	}
	item.State = worst
	item.EffectiveValue = shown
	if worstDetail != "" {
		item.Detail = strp(worstDetail)
	}
}

// readDatabaseRow decides one row of the database level on one server that answered.
func readDatabaseRow(item *api.ConfigReadinessItem, sn *snapshot, st *StateResponse, r changeRow, lname string) {
	if r.New != nil {
		item.RequestedValue = r.New
	}
	// What the stored configuration wants for this database now.
	var want *string
	for _, v := range sn.values {
		if v.Level == LevelDatabase && v.Scope == r.Scope && strings.EqualFold(v.Name, lname) {
			w := v.Value
			want = &w
		}
	}
	// Every running instance counts: a connection to any of them sees what its catalog holds, and a standby may be
	// behind its primary. A server of an older build reports one set for the server (st.DatabaseValues).
	var sets []map[string]string
	perInstance, primaryDown := false, false
	for _, primary := range []bool{true, false} {
		for _, in := range st.Instances {
			if (in.Role == "primary") != primary {
				continue
			}
			if in.DatabaseValues != nil {
				perInstance = true
				if v, ok := in.DatabaseValues[r.Scope]; ok {
					sets = append(sets, v)
				}
			} else if primary && !in.Running {
				primaryDown = true
			}
		}
	}
	if !perInstance {
		if v, ok := st.DatabaseValues[r.Scope]; ok {
			sets = append(sets, v)
		}
	}
	if len(sets) == 0 || primaryDown {
		item.State = ItemUnknown
		item.Detail = strp("the database values were not read on this server (the database is missing there, or the server is of an older build)")
		return
	}
	// The value shown is that of the first set, or that of the instance which does not hold the stored one.
	item.State = ItemEffective
	if got, set := sets[0][lname]; set {
		item.EffectiveValue = strp(got)
	}
	for _, vals := range sets {
		got, set := vals[lname]
		if want == nil && !set || want != nil && set && sameDatabaseValue(got, *want) {
			continue
		}
		item.State = ItemWaiting
		item.Detail = strp("the value set for the database on this server is not the stored one yet")
		item.EffectiveValue = nil
		if set {
			item.EffectiveValue = strp(got)
		}
		return
	}
}

// Readiness answers getConfigReadiness.
func (l *Leader) Readiness(ctx context.Context, q ReadinessQuery) (api.ConfigReadiness, error) {
	rows, err := l.readinessRows(ctx, q)
	if err != nil {
		return api.ConfigReadiness{}, err
	}
	if rows == nil {
		// A task that has not recorded its change yet.
		sn, err := l.snapshot(ctx)
		if err != nil {
			return api.ConfigReadiness{}, err
		}
		d := "the change is not recorded yet"
		return api.ConfigReadiness{Result: ReadyNotReady, BasedOnRevision: sn.rev, ObservedAt: time.Now().UTC(), Changes: []api.ConfigReadinessChange{}, Servers: []api.ConfigReadinessServer{},
			Outstanding: []api.ConfigReadinessOutstand{}, Primaries: []api.ConfigReadinessPrimary{}, Detail: &d,
			Coverage: api.ConfigReadinessCoverage{FreshConnections: "assessed", ExistingSessions: EffectFollowReload, NotAssessed: append([]string{}, notAssessed...)}}, nil
	}
	nameSet := map[string]bool{}
	dbSet := map[string]bool{}
	for _, r := range rows {
		nameSet[strings.ToLower(r.Name)] = true
		if r.Level == LevelDatabase {
			dbSet[r.Scope] = true
		}
	}
	names := sortedKeys(nameSet)
	dbs := sortedKeys(dbSet)
	var last api.ConfigReadiness
	for attempt := 1; attempt <= maxReadAttempts; attempt++ {
		sn, err := l.snapshotFor(ctx, names, dbs)
		if err != nil {
			return api.ConfigReadiness{}, err
		}
		filter, err := l.readinessFilter(sn, rows, q.Servers)
		if err != nil {
			return api.ConfigReadiness{}, err
		}
		later := map[int64]int64{}
		for _, r := range rows {
			id, err := l.st.laterChange(ctx, r)
			if err != nil {
				return api.ConfigReadiness{}, fmt.Errorf("pgconfig: reading the later changes: %w", err)
			}
			later[r.ID] = id
		}
		// The second read: the stored revision and the primary of each shard group must be what they were before the servers were asked,
		// or the observation may belong to an older configuration or to a server that no longer serves the group.
		rev, err := l.st.revision(ctx)
		if err != nil {
			return api.ConfigReadiness{}, fmt.Errorf("pgconfig: reading the revision: %w", err)
		}
		prim, perr := l.st.groupPrimaries(ctx)
		if perr != nil {
			prim = nil
		}
		in := readinessInput{rows: rows, later: later, sn: sn, filter: filter, db: q.Database, now: time.Now()}
		last = evaluateReadiness(in)
		if rev == sn.rev && samePrimaries(sn.primaries, prim) {
			return last, nil
		}
		l.Log.Debug("the configuration moved while the readiness was read", "attempt", attempt, "revisionBefore", sn.rev, "revisionAfter", rev)
	}
	// It kept moving: nothing observed can be certified.
	if last.Result == ReadyReady || last.Result == ReadyNotReady {
		last.Result = ReadyUnknown
	}
	d := "the configuration or a primary kept changing while the servers were read; ask again"
	last.Detail = &d
	return last, nil
}

func samePrimaries(a, b map[int32]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// readinessRows finds the rows of the change. A nil result without an error is a task that has not recorded its change yet.
func (l *Leader) readinessRows(ctx context.Context, q ReadinessQuery) ([]changeRow, error) {
	switch {
	case q.ChangeID != 0:
		r, err := l.st.change(ctx, q.ChangeID)
		if err != nil {
			if errors.Is(err, errNoChange) {
				return nil, ErrNoReadinessSubject
			}
			return nil, err
		}
		return l.st.changesOfRevision(ctx, r.Revision)
	case q.Revision != 0:
		rows, err := l.st.changesOfRevision(ctx, q.Revision)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return nil, ErrNoReadinessSubject
		}
		return rows, nil
	case q.TaskID != 0:
		rows, err := l.st.changesOfTask(ctx, q.TaskID)
		if err != nil {
			return nil, err
		}
		if len(rows) > 0 {
			return rows, nil
		}
		kind, state, found, err := l.st.taskKindState(ctx, q.TaskID)
		if err != nil {
			return nil, err
		}
		if !found || kind != KindApply {
			return nil, ErrNoReadinessSubject
		}
		switch state {
		case "pending", "running", "paused":
			return nil, nil
		}
		return nil, ErrNoReadinessSubject
	}
	return nil, ErrNoReadinessSubject
}

// readinessFilter checks the asked servers against the cluster and the scope of the rows.
func (l *Leader) readinessFilter(sn *snapshot, rows []changeRow, asked []string) (map[string]bool, error) {
	if len(asked) == 0 {
		return nil, nil
	}
	out := map[string]bool{}
	for _, id := range asked {
		var found *srv
		for i := range sn.servers {
			if sn.servers[i].ID == id {
				found = &sn.servers[i]
			}
		}
		if found == nil {
			return nil, problem.New(problem.Unprocessable, "The server "+id+" is not a server of the cluster.")
		}
		concerned := false
		for _, r := range rows {
			if concerns(r, *found) {
				concerned = true
			}
		}
		if !concerned {
			return nil, problem.New(problem.Unprocessable, "The change does not concern the server "+id+".")
		}
		out[id] = true
	}
	return out, nil
}
