// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restoreinst

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
)

// The local rollback of a restore of a cluster or of an instance (phase 22, design 13.2 and 14; decided by the coordinator on 2026-12-02). A restore of a cluster that fails before the map group is
// promoted is rolled back by the task backup.restore.rollback, but that task lives in the system database, and the system database is the map group, which the restore stopped
// (a failure at the replay of a group is exactly there). This is the way out that needs no system database and no control plane: on each server, from the journal and the
// marker of the restore, it puts the old data directories back, starts the old instances, lifts the restoring marks and the marker, and records what it did in the journal.
// Like the local abandon of the archive it is run by the operator as the service user, with a typed confirmation and a reason. The restore of one instance is the same case with
// one group (and the marker of the scope group): its journal holds the plan in the same place, so the same steps end it, whichever group it is, the map group included, where the
// task that would roll it back lives in the database that the restore stopped.

// LocalRollbackStep is the step that the local rollback writes in the journal of the server.
const LocalRollbackStep = restorestate.StepRolledBackLocally

// Errors of the local rollback.
var (
	ErrLocalConfirmation = errors.New("restore rollback: the typed confirmation is not the restore id and the word rollback")
	ErrLocalReason       = errors.New("restore rollback: a reason is required")
	ErrLocalNoRestore    = errors.New("restore rollback: no restore of a cluster or of an instance is under way on this server (it has no marker and no journal that the rollback could end)")
	ErrLocalOtherRestore = errors.New("restore rollback: the marker or the journal of this server belongs to another restore")
	ErrLocalKind         = errors.New("restore rollback: the restore of this server is not the restore of a cluster or of an instance: end it with the operation rollbackRestore")
	// ErrLocalPromoted is the refusal after a promotion: the old data is an alternate history and nothing is changed.
	ErrLocalPromoted = errors.New("restore rollback: a restored instance was promoted: the old data is an alternate history and a way back is a new restore")
)

// LocalRollbackConfirmation is what the administrator types: the id of the restore and the word rollback, for example "12 rollback".
func LocalRollbackConfirmation(restoreID int64) string { return fmt.Sprintf("%d rollback", restoreID) }

// LocalInstances is what the local rollback needs of the instance manager.
type LocalInstances interface {
	// Restoring says which restore has the instance (the mark of design 13.2 step 5).
	Restoring(id int) (restoreID int64, ok bool)
	ClearRestoring(id int, restoreID int64) error
	// Unquiesce takes the hold rules of the clients off an instance that the restore held (the old directory comes back with them).
	Unquiesce(ctx context.Context, id int) error
}

// LocalRollbackRequest is one run of the command.
type LocalRollbackRequest struct {
	// RestoreID is the restore the administrator typed; Confirm must be LocalRollbackConfirmation(RestoreID).
	RestoreID       int64
	Confirm, Reason string
	// Actor goes to the journal.
	Actor string
}

// LocalRollbackReport says what a run did on this server.
type LocalRollbackReport struct {
	RestoreID int64
	// Executor is the server that ran the task (the journal of that server is the newest one).
	Executor string
	Groups   []int
	// Instances are the instances that were started again; PutBack the ones whose old data directory was renamed back.
	Instances []int
	PutBack   []int
	// AlreadyDone is true for a repeated run after the end: nothing was changed.
	AlreadyDone bool
}

// localRecord is the detail of the journal step.
type localRecord struct {
	At        time.Time `json:"at"`
	Actor     string    `json:"actor"`
	Reason    string    `json:"reason"`
	Groups    []int     `json:"groups"`
	Instances []int     `json:"instances"`
	PutBack   []int     `json:"putBack"`
}

// WasPromoted says whether the restored instance of the restore was promoted, from the state file beside its data directory (a file that is not there means it was not).
func (r *Restorer) WasPromoted(p Params) (bool, error) {
	_, _, _, sp, err := r.paths(p)
	if err != nil {
		return false, err
	}
	st, err := readState(sp)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("the state of restore %d: %w", p.RestoreID, err)
	}
	return st.Promoted, nil
}

// Swapped says whether the data directory of the instance was swapped for the restored one, so that the old one waits beside it as pgdata.before-restore-<id>.
func (r *Restorer) Swapped(p Params) (bool, error) {
	data, _, before, sp, err := r.paths(p)
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(before); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		// a swap that found no old directory: the state says so and the restored one is the data directory (until a rollback moves it aside)
		if st, serr := readState(sp); serr == nil && st.NoOld {
			if _, derr := os.Stat(data); derr == nil {
				return true, nil
			}
		}
		return false, nil
	}
	return true, nil
}

// HasData says whether the instance has a data directory: an instance directory that a rollback left after it moved the restored directory aside has none, and nothing starts it.
func (r *Restorer) HasData(id int) (bool, error) {
	data, err := r.Host.DataDir(id)
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(data); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// DropRestored removes the half-made restored directory of an instance that was never swapped (the one that this restore made, by its name).
func (r *Restorer) DropRestored(p Params) error {
	_, restoring, _, _, err := r.paths(p)
	if err != nil {
		return err
	}
	return os.RemoveAll(restoring)
}

type localGroup struct {
	plan    restoreplan.GroupPlan
	located []Located
}

// LocalRollback ends a restore of a cluster on this server (see the top of the file). It is repeatable: a run that was cut short is run again and does the rest, and a run after
// the end changes nothing. Nothing is changed when the restore has promoted any group.
func LocalRollback(ctx context.Context, dataDir string, rs *Restorer, inst LocalInstances, locate Locator, req LocalRollbackRequest, now time.Time) (LocalRollbackReport, error) {
	rep := LocalRollbackReport{RestoreID: req.RestoreID}
	if req.RestoreID <= 0 || req.Confirm != LocalRollbackConfirmation(req.RestoreID) {
		return rep, ErrLocalConfirmation
	}
	if strings.TrimSpace(req.Reason) == "" {
		return rep, ErrLocalReason
	}
	mk, hasMarker, err := restorestate.ReadMarker(dataDir)
	if err != nil {
		return rep, err
	}
	j, hasJournal, err := restorestate.ReadJournal(dataDir)
	if err != nil {
		return rep, err
	}
	if !hasJournal {
		return rep, ErrLocalNoRestore
	}
	if j.RestoreID != req.RestoreID || (hasMarker && mk.RestoreID != req.RestoreID) {
		return rep, ErrLocalOtherRestore
	}
	rep.Executor = j.Executor
	if !hasMarker {
		if j.Done(LocalRollbackStep) {
			rep.AlreadyDone = true
			return rep, nil
		}
		return rep, ErrLocalNoRestore
	}
	if j.Kind != "cluster" && j.Kind != "instance" {
		return rep, ErrLocalKind
	}
	// the journal of this server says it, and so does every state file beside a restored directory: one promoted group is enough to refuse, before anything is changed
	if len(j.Promoted) > 0 || j.Done("promote") {
		return rep, ErrLocalPromoted
	}
	var in struct {
		Plan restoreplan.Plan `json:"plan"`
	}
	if err := json.Unmarshal(j.Input, &in); err != nil || len(in.Plan.Groups) == 0 {
		return rep, fmt.Errorf("the journal of restore %d does not hold its plan: %v", j.RestoreID, err)
	}
	groups := append([]restoreplan.GroupPlan(nil), in.Plan.Groups...)
	sort.Slice(groups, func(i, k int) bool { return groups[i].GroupID < groups[k].GroupID })
	var mine []localGroup
	for _, g := range groups {
		all, err := locate(g.GroupID)
		if err != nil {
			return rep, err
		}
		sort.Slice(all, func(i, k int) bool { return all[i].ID < all[k].ID })
		var held []Located
		for _, l := range all {
			// only an instance that this restore has is touched: one that the restore never stopped keeps running as it is
			if id, ok := inst.Restoring(l.ID); ok && id == j.RestoreID {
				held = append(held, l)
			}
		}
		if len(held) == 0 {
			continue
		}
		for _, l := range held {
			if l.Role != "primary" {
				continue
			}
			promoted, err := rs.WasPromoted(Params{InstanceID: l.ID, RestoreID: int(j.RestoreID)})
			if err != nil {
				return rep, err
			}
			if promoted {
				return rep, fmt.Errorf("%w (instance %d of group %d)", ErrLocalPromoted, l.ID, g.GroupID)
			}
		}
		mine = append(mine, localGroup{plan: g, located: held})
		rep.Groups = append(rep.Groups, g.GroupID)
	}
	// written before anything is touched: from here the restore is never continued on this server, also when this run stops half way
	j.Mark(restorestate.StepRollingBackLocally, "", now)
	if err := restorestate.WriteJournal(dataDir, &j, now); err != nil {
		return rep, fmt.Errorf("writing the journal before the rollback: %w", err)
	}
	// 1. every old directory back (the restored instance is stopped first by Rollback); 2. the old instances started, the hold rules lifted, the marks cleared
	for _, lg := range mine {
		lin := repo.Lineage{GroupID: lg.plan.GroupID, SystemIdentifier: lg.plan.SystemIdentifier}
		for _, l := range lg.located {
			if l.Role != "primary" {
				if err := rs.Host.Stop(ctx, l.ID); err != nil {
					return rep, fmt.Errorf("stopping instance %d: %w", l.ID, err)
				}
				continue
			}
			p := Params{InstanceID: l.ID, RestoreID: int(j.RestoreID)}
			swapped, err := rs.Swapped(p)
			if err != nil {
				return rep, err
			}
			if !swapped {
				// the swap never happened (or an earlier run of this command put the directory back): the data directory is the old one, and only what the restore made beside it goes
				if err := rs.DropRestored(p); err != nil {
					return rep, err
				}
				if err := rs.ReleaseHeldArchive(ctx, p, lin, true); err != nil {
					return rep, fmt.Errorf("releasing the archive of instance %d: %w", l.ID, err)
				}
				continue
			}
			if err := rs.Rollback(ctx, p, lin, true); err != nil {
				return rep, fmt.Errorf("putting the old directory of instance %d (group %d) back: %w", l.ID, lg.plan.GroupID, err)
			}
			rep.PutBack = append(rep.PutBack, l.ID)
		}
	}
	for _, lg := range mine {
		sort.SliceStable(lg.located, func(i, k int) bool { return lg.located[i].Role == "primary" && lg.located[k].Role != "primary" })
		for _, l := range lg.located {
			if err := inst.Unquiesce(ctx, l.ID); err != nil {
				return rep, fmt.Errorf("lifting the hold rules of instance %d: %w", l.ID, err)
			}
			if up, err := rs.Host.Running(ctx, l.ID); err != nil {
				return rep, err
			} else if has, herr := rs.HasData(l.ID); herr != nil {
				return rep, herr
			} else if has && !up {
				if err := rs.Host.Start(ctx, l.ID, nil); err != nil {
					return rep, fmt.Errorf("starting instance %d: %w", l.ID, err)
				}
			}
			if err := inst.ClearRestoring(l.ID, j.RestoreID); err != nil {
				return rep, fmt.Errorf("lifting the restoring mark of instance %d: %w", l.ID, err)
			}
			rep.Instances = append(rep.Instances, l.ID)
		}
	}
	detail, _ := json.Marshal(localRecord{At: now.UTC(), Actor: req.Actor, Reason: req.Reason, Groups: rep.Groups, Instances: rep.Instances, PutBack: rep.PutBack})
	j.Mark(LocalRollbackStep, string(detail), now)
	if err := restorestate.WriteJournal(dataDir, &j, now); err != nil {
		return rep, fmt.Errorf("the old instances run but the journal could not be written: %w", err)
	}
	if err := archive.RemoveRestoreStates(dataDir, j.RestoreID); err != nil {
		return rep, fmt.Errorf("the old instances run but the state files of the restore could not be removed: %w", err)
	}
	if err := restorestate.RemoveMarker(dataDir, j.RestoreID); err != nil {
		return rep, fmt.Errorf("the old instances run but the marker could not be lifted: %w", err)
	}
	return rep, nil
}
