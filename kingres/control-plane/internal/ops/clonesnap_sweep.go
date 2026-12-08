// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The sweep of the private clone databases (design of phase 23, section 31). cloneOnFail drops the private copy of a failed clone on every group, but a group whose server
// was down at that time cannot be reached, and nothing repeated the drop: the server came back with a kingres_clone_* database nobody owned. The sweep, run by the leader
// on every pass, drops such a database, and only such a database.

// cloneSweepGrace is how long a failed clone is left to its own OnFail hook before the sweep touches its leftovers. A drop that runs twice is harmless; the grace only
// keeps the sweep out of the way of the hook.
const cloneSweepGrace = 2 * time.Minute

// cloneLeftoverRE is the form of the name that a clone makes its private copy in: the id of the task and the nonce.
var cloneLeftoverRE = regexp.MustCompile(`^` + importdb.ClonePrefix + `([0-9]+)_([0-9a-f]{12})$`)

// CloneSweep is what one pass of the sweep found and did.
type CloneSweep struct {
	// Removed are the private databases that were dropped, as "<name> on group <g>".
	Removed []string
	// Waiting are the private databases whose clone is not ended (or is too recent to judge): nothing is done to them.
	Waiting []string
	// Unknown are the private databases that no task of the system database explains, or whose task is not a clone: they are never touched.
	Unknown []string
	// Unreachable are the groups that could not be asked or could not drop; the next pass asks them again.
	Unreachable []int32
}

// cloneLeftoverVerdict decides whether the private database name, with the task that its name points to (found says that the task exists), is a leftover of a clone that
// ended: sweep is true only for a task of the kind database.clone that failed (a cancel is a failure), is not committed, has the nonce of the name and was last updated
// more than the grace before now. The text names the reason when it is false.
func cloneLeftoverVerdict(name string, t task.Task, found bool, now time.Time) (sweep bool, why string) {
	m := cloneLeftoverRE.FindStringSubmatch(name)
	if m == nil {
		return false, "not the name of a private clone database"
	}
	id, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || id < 1 {
		return false, "not the name of a private clone database"
	}
	if !found || t.ID != id {
		return false, "no task of the system database has this id"
	}
	if t.Kind != KindDatabaseClone {
		return false, "the task is not a clone"
	}
	if t.State != task.Failed {
		return false, "the clone is not ended"
	}
	in, err := inputOf[cloneInput](t)
	if err != nil || in.Nonce != m[2] || in.private(t.ID) != name {
		return false, "the nonce is not the one of the task"
	}
	if cloneCommitted(t) {
		return false, "the clone is committed"
	}
	if now.Sub(t.UpdatedAt) < cloneSweepGrace {
		return false, "the clone ended a moment ago"
	}
	return true, ""
}

// listPrivateClones is the step list-private: the databases of the instance that have the clone prefix, carry the marker made from their name and are owned by the service
// role (the three conditions of importdb). Read only.
func listPrivateClones(ctx context.Context, c *pgx.Conn) (clonesnap.StepResult, error) {
	r := clonesnap.StepResult{Primary: true, Prepared: []clonesnap.Prepared{}, Superusers: []string{}}
	rows, err := c.Query(ctx, `SELECT d.datname::pg_catalog.text, pg_catalog.shobj_description(d.oid, 'pg_database')::pg_catalog.text, pg_catalog.pg_get_userbyid(d.datdba) = current_user
		FROM pg_catalog.pg_database d WHERE d.datname LIKE 'kingres\_clone\_%' ORDER BY d.datname`)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var comment *string
		var owned bool
		if err := rows.Scan(&name, &comment, &owned); err != nil {
			return r, err
		}
		if comment != nil && owned && *comment == importdb.Marker(name) && privateCopyName(name) == nil {
			r.Private = append(r.Private, name)
		}
	}
	return r, rows.Err()
}

// CloneSweepFenceTask is the number under which the drops of the sweep are fenced (the same convention as credsvc.ReconcileFenceTask and OpFenceTask, which are 1<<40 and
// 1<<41): the sweep is not a step of a task, so its calls carry this reserved task id and the term of the scheduler as the epoch. The task ids of the engine count up from 1
// and never reach it.
const CloneSweepFenceTask int64 = 1 << 42

// sweepOrphanLogged holds the names of the private databases whose task row is gone that were logged already (once per name and process).
var sweepOrphanLogged sync.Map

// sweepTopologist is the topology that does not fail for a server that cannot report its instances (liveClosureNet); a net without it is asked for Topology.
type sweepTopologist interface {
	SweepTopology(ctx context.Context) (closureTopo, []int32, error)
}

// SweepCloneLeftovers is one pass of the sweep: it asks the primary of every group for its private clone databases, and drops those that cloneLeftoverVerdict marks. A group
// that cannot be asked (a server that is down, an earlier version) is skipped and named in the result, and so is a group whose server cannot report its instances. The drops
// carry the fence token of the sweep under term (the term of the scheduler job): a server refuses the drops of a leader that was overtaken. Every removal is audited and logged.
func (o *Ops) SweepCloneLeftovers(ctx context.Context, term int64) (CloneSweep, error) {
	var out CloneSweep
	eng := o.Engine()
	if eng == nil {
		return out, nil
	}
	net := o.closureNet()
	var topo closureTopo
	var skipped []int32
	var err error
	if st, ok := net.(sweepTopologist); ok {
		topo, skipped, err = st.SweepTopology(ctx)
	} else {
		topo, err = net.Topology(ctx)
	}
	if err != nil {
		return out, fmt.Errorf("the sweep of the private clone databases: %w", err)
	}
	type found struct {
		g    closureGroup
		name string
	}
	var mu sync.Mutex
	var all []found
	unreachable := map[int32]bool{}
	for _, g := range skipped {
		unreachable[g] = true
	}
	dropCtx := fence.With(ctx, fence.Token{Task: CloneSweepFenceTask, Epoch: term})
	var wg sync.WaitGroup
	for _, g := range topo.groups() {
		wg.Add(1)
		go func(g closureGroup) {
			defer wg.Done()
			r, err := net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepListPrivate})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				unreachable[g.Group] = true
				return
			}
			for _, n := range r.Private {
				all = append(all, found{g, n})
			}
		}(g)
	}
	wg.Wait()
	sort.Slice(all, func(a, b int) bool {
		if all[a].g.Group != all[b].g.Group {
			return all[a].g.Group < all[b].g.Group
		}
		return all[a].name < all[b].name
	})
	tasks := map[int64]*task.Task{}
	now := time.Now()
	for _, f := range all {
		m := cloneLeftoverRE.FindStringSubmatch(f.name)
		var t task.Task
		var ok bool
		if m != nil {
			id, _ := strconv.ParseInt(m[1], 10, 64)
			if cached, seen := tasks[id]; seen {
				if cached != nil {
					t, ok = *cached, true
				}
			} else {
				got, err := eng.Get(ctx, id)
				switch {
				case err == nil:
					t, ok = got, true
					tasks[id] = &got
				case errors.Is(err, task.ErrNotFound):
					tasks[id] = nil
				default:
					return out, fmt.Errorf("the sweep of the private clone databases: reading task %d: %w", id, err)
				}
			}
		}
		sweep, why := cloneLeftoverVerdict(f.name, t, ok, now)
		label := fmt.Sprintf("%s on group %d", f.name, f.g.Group)
		if !sweep {
			if m != nil && !ok && o.Log != nil {
				if _, seen := sweepOrphanLogged.LoadOrStore(f.name, true); !seen {
					o.Log.Warn("a private clone database has no task row any more (purged or never written); the sweep never drops it, so it needs a manual cleanup by an administrator", "database", f.name, "group", f.g.Group, "server", f.g.Server)
				}
			}
			if ok && t.Kind == KindDatabaseClone {
				out.Waiting = append(out.Waiting, label+" ("+why+")")
			} else {
				out.Unknown = append(out.Unknown, label+" ("+why+")")
			}
			continue
		}
		r, err := net.Step(dropCtx, f.g, clonesnap.StepRequest{Kind: clonesnap.StepDropPrivate, Database: f.name})
		if err != nil {
			unreachable[f.g.Group] = true
			if o.Log != nil {
				o.Log.Warn("a private clone database of a failed clone could not be dropped; the next pass tries again", "database", f.name, "group", f.g.Group, "task", t.ID, "err", err)
			}
			continue
		}
		if !r.Renamed {
			continue // it was gone already (the hook or an earlier pass)
		}
		out.Removed = append(out.Removed, label)
		in, _ := inputOf[cloneInput](t)
		if o.Log != nil {
			o.Log.Info("a private clone database that a failed clone left behind was dropped", "database", f.name, "group", f.g.Group, "server", f.g.Server, "task", t.ID)
		}
		o.auditEnd(context.WithoutCancel(ctx), "cloneDatabase", "database", in.Database, "system", t.ID, true,
			map[string]any{"phase": "leftoverRemoved", "private": f.name, "group": f.g.Group, "server": f.g.Server, "task": t.ID})
	}
	for g := range unreachable {
		out.Unreachable = append(out.Unreachable, g)
	}
	sort.Slice(out.Unreachable, func(a, b int) bool { return out.Unreachable[a] < out.Unreachable[b] })
	return out, nil
}
