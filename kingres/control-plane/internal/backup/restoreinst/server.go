// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restoreinst

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// The steps that a server runs for a restore task, one call each (design 19: restore/instance/stop, swap, start, promote and the others). Every step can be repeated.
const (
	StepPreflight = "preflight"
	StepStop      = "stop"
	StepPrepare   = "prepare"
	StepSwap      = "swap"
	StepStart     = "start"
	StepPromote   = "promote"
	StepSettle    = "settle"
	StepRollback  = "rollback"
	// StepRelease takes the restoring mark off the instances of the group (Standbys only: the standbys are rebuilt next; otherwise every instance) and, for a rollback,
	// starts the old instances.
	StepRelease = "release"
	StepCleanup = "cleanup"
	// StepSize reads the size of the old data directory.
	StepSize = "size"
	// StepAdopt makes the instance directory of a group whose directory is gone (a server that was reinstalled), so that the steps that follow find the instance and the restored
	// data directory takes its place (design 14). A group that has an instance here already is left as it is: the step can be repeated.
	StepAdopt = "adopt"
	// StepPromotedCheck changes nothing: it answers whether the restored instance of the group was promoted, from the state that this server keeps (the dry run that a rollback of
	// a cluster makes on every group before the first directory is moved).
	StepPromotedCheck = "promoted-check"
)

// AdoptRequest is what StepAdopt makes the instance from: the instance directory id (the node id of the catalogue) and the managed settings of the instance, its port above all.
// The role is the primary: only a primary is restored.
type AdoptRequest struct {
	InstanceID int                      `json:"instanceId"`
	Settings   instance.ManagedSettings `json:"settings"`
}

// Located is an instance of a group that runs on this server.
type Located struct {
	ID   int
	Role string
}

// Locator lists the instances of a group on this server, whether they run or not (the role files say which group an instance serves).
type Locator func(group int) ([]Located, error)

// StepRequest is one step for one group on this server.
type StepRequest struct {
	Step      string
	RestoreID int64
	Group     int
	// Lineage and Label name the chain to restore; Target is where recovery ends and WantLSN what the replay must have reached.
	Lineage engine.Lineage
	Label   string
	Target  engine.RecoveryTarget
	WantLSN string
	// NeedBytes is the disk that the plan counted for this server (preflight).
	NeedBytes int64
	// StandbysOnly limits StepRelease; Start asks StepRelease to start the instances after the marks are off (the rollback).
	StandbysOnly bool
	Start        bool
	ExtraOptions []string
	// Adopt is the instance that StepAdopt makes.
	Adopt *AdoptRequest
	// Hold puts the hold rules (no client but the service role) on the restored instance as soon as it is the data directory (StepSwap): a restore of a cluster holds the clients
	// out until it ends, and the restored directory carries the rules that its backup was taken with, which let every client in.
	Hold bool
	// Network is the network rules in force when the restore began; they replace those of the backup in the restored directory (nil: left as they are).
	Network *restorestate.NetworkSnapshot
}

// StepReply is what a step answers.
type StepReply struct {
	Server string `json:"server,omitempty"`
	// Instances are the instances of the group that the step acted on.
	Instances []int `json:"instances,omitempty"`
	// Promoted is the answer of StepPromotedCheck.
	Promoted bool `json:"promoted,omitempty"`
	// Made is true when StepAdopt made the instance directory (false: the group had its instance here already).
	Made bool `json:"made,omitempty"`
	// Reached is the replay LSN at the pause (StepStart); Timeline the timeline that the promotion made (StepPromote).
	Reached  string `json:"reached,omitempty"`
	Timeline uint32 `json:"timeline,omitempty"`
	// FreeBytes is what the file system of the instance has free (StepPreflight); OldBytes the size of the old data directory that a cleanup would remove.
	FreeBytes int64 `json:"freeBytes,omitempty"`
	OldBytes  int64 `json:"oldBytes,omitempty"`
}

// ErrNoInstance is returned for a group that has no instance of the right role on this server.
var ErrNoInstance = errors.New("no instance of this group runs on this server")

// ErrRolledBack refuses a step of a restore that was rolled back on this server with the local rollback: it would touch the data directory that the rollback put back.
var ErrRolledBack = errors.New("this restore was rolled back on this server with rollback-local and is not continued")

// ErrNoRoom is returned by the preflight for a file system that cannot hold what the plan counted.
var ErrNoRoom = errors.New("not enough free space for the restore")

// walChecker is an engine that can say, without restoring anything, whether the first WAL segment that a backup needs is in the archive of its own lineage.
type walChecker interface {
	CheckFirstWAL(ctx context.Context, lin engine.Lineage, label string) error
}

// Server runs the steps on one server.
type Server struct {
	Restorer *Restorer
	Manager  *instance.Manager
	Locate   Locator
	// DataDir is the data directory of kingresd; Name the server's name for the replies.
	DataDir string
	Name    string
	// BinDir holds the programs of the PostgreSQL major of this server.
	BinDir string
	// AdoptDefaults completes the managed settings that StepAdopt makes an instance from (the task knows the port of the node in the catalogue; the listen address, the
	// name of the cluster and the certificates are this server's): nil leaves the settings as the request has them.
	AdoptDefaults func(instance.ManagedSettings) (instance.ManagedSettings, error)
	// Adopted is called after StepAdopt made the directory of a group's primary again: a new directory has no epoch of the group (ADR 0091; nil: nothing).
	Adopted func(ctx context.Context, group int32)
	// Quiesce puts the hold rules on an instance (default: Manager.QuiesceKeepingNodes, the rules that keep the other nodes of the extension in); a test sets it.
	Quiesce func(ctx context.Context, id int) error
}

func (s *Server) hold(ctx context.Context, id int) error {
	if s.Quiesce != nil {
		return s.Quiesce(ctx, id)
	}
	if s.Manager == nil {
		return errors.New("this server has no manager to hold the clients with")
	}
	return s.Manager.QuiesceKeepingNodes(ctx, id)
}

func (s *Server) group(req StepRequest) ([]Located, error) {
	all, err := s.Locate(req.Group)
	if err != nil {
		return nil, err
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	return all, nil
}

func primaryOf(all []Located) (Located, bool) {
	for _, l := range all {
		if l.Role == instance.RolePrimary {
			return l, true
		}
	}
	return Located{}, false
}

// Run runs one step.
func (s *Server) Run(ctx context.Context, req StepRequest) (StepReply, error) {
	rep := StepReply{Server: s.Name}
	switch req.Step {
	case StepAdopt, StepStop, StepPrepare, StepSwap, StepStart, StepPromote, StepSettle:
		j, ok, err := restorestate.ReadJournal(s.DataDir)
		if err != nil {
			return rep, err
		}
		if ok && j.RestoreID == req.RestoreID && j.RolledBack() {
			return rep, fmt.Errorf("%w (restore %d, step %s)", ErrRolledBack, req.RestoreID, req.Step)
		}
	}
	all, err := s.group(req)
	if err != nil {
		return rep, err
	}
	// the standbys are not instances of the restore's own: the steps that act on the restored instance need the primary
	needPrimary := func() (Located, error) {
		p, ok := primaryOf(all)
		if !ok {
			return Located{}, fmt.Errorf("%w (group %d)", ErrNoInstance, req.Group)
		}
		return p, nil
	}
	lin := repo.Lineage{GroupID: req.Lineage.GroupID, SystemIdentifier: req.Lineage.SystemIdentifier}
	params := func(p Located) Params {
		return Params{InstanceID: p.ID, RestoreID: int(req.RestoreID), Backup: engine.BackupRef{Lineage: req.Lineage, Label: req.Label}, Target: req.Target, WantLSN: req.WantLSN,
			BinDir: s.BinDir, ExtraOptions: req.ExtraOptions}
	}
	switch req.Step {
	case StepPreflight:
		p, err := needPrimary()
		if err != nil {
			return rep, err
		}
		dir, err := s.Restorer.Host.DataDir(p.ID)
		if err != nil {
			return rep, err
		}
		if _, serr := os.Stat(dir); errors.Is(serr, os.ErrNotExist) {
			// an instance directory that was made again (StepAdopt) has no data directory yet: the room is that of the file system it will be made on
			dir = filepath.Dir(dir)
		}
		fi, err := repo.StatFS(dir)
		if err != nil {
			return rep, fmt.Errorf("reading the free space of %s: %w", dir, err)
		}
		rep.FreeBytes = int64(fi.FreeBytes) //nolint:gosec // a file system is smaller than 8 EiB
		rep.Instances = []int{p.ID}
		if c, ok := s.Restorer.Engine.(walChecker); ok && req.Label != "" {
			if err := c.CheckFirstWAL(ctx, req.Lineage, req.Label); err != nil {
				return rep, fmt.Errorf("group %d: %w", req.Group, err)
			}
		}
		if req.NeedBytes > 0 && rep.FreeBytes < req.NeedBytes {
			return rep, fmt.Errorf("%w: the plan counted %d bytes and %d are free", ErrNoRoom, req.NeedBytes, rep.FreeBytes)
		}
	case StepAdopt:
		if p, ok := primaryOf(all); ok {
			rep.Instances = []int{p.ID}
			break
		}
		if req.Adopt == nil {
			return rep, fmt.Errorf("%w (group %d): the step needs the instance to make", ErrNoInstance, req.Group)
		}
		settings := req.Adopt.Settings
		if s.AdoptDefaults != nil {
			if settings, err = s.AdoptDefaults(settings); err != nil {
				return rep, fmt.Errorf("the settings of the instance of group %d: %w", req.Group, err)
			}
		}
		if err := s.Manager.Adopt(ctx, instance.AdoptSpec{ID: req.Adopt.InstanceID, Group: int32(req.Group), Role: instance.RolePrimary, Settings: settings}); err != nil { //nolint:gosec // a group is small
			return rep, fmt.Errorf("making the instance directory of group %d: %w", req.Group, err)
		}
		if s.Adopted != nil {
			s.Adopted(ctx, int32(req.Group)) //nolint:gosec // a group is small
		}
		rep.Instances, rep.Made = []int{req.Adopt.InstanceID}, true
	case StepPromotedCheck:
		// an instance that is not here has no state of this restore: it is not promoted here
		if p, ok := primaryOf(all); ok {
			rep.Instances = []int{p.ID}
			if rep.Promoted, err = s.Restorer.WasPromoted(params(p)); err != nil {
				return rep, err
			}
		}
	case StepStop:
		// every instance of the group on this server, the standbys first: marked, so that nothing starts them, then stopped
		sort.SliceStable(all, func(i, j int) bool { return all[i].Role == instance.RoleStandby && all[j].Role != instance.RoleStandby })
		for _, l := range all {
			if err := s.Manager.SetRestoring(l.ID, req.RestoreID); err != nil {
				return rep, err
			}
			if err := s.Restorer.Host.Stop(ctx, l.ID); err != nil {
				return rep, fmt.Errorf("stopping instance %d: %w", l.ID, err)
			}
			rep.Instances = append(rep.Instances, l.ID)
		}
	case StepPrepare, StepSwap, StepStart, StepPromote, StepSettle, StepRollback, StepCleanup, StepSize:
		p, err := needPrimary()
		if err != nil {
			return rep, err
		}
		rep.Instances = []int{p.ID}
		switch req.Step {
		case StepPrepare:
			err = s.Restorer.Prepare(ctx, params(p))
		case StepSwap:
			err = s.Restorer.Swap(ctx, params(p), lin)
			if err == nil {
				// before the hold, which keeps the rules that it finds and puts them back when the restore ends
				if aerr := s.applyNetwork(p.ID, req.Network); aerr != nil {
					err = fmt.Errorf("applying the network access rules to the restored instance %d: %w", p.ID, aerr)
				}
			}
			if err == nil && req.Hold {
				// the restored directory is the data directory now, with the rules of its backup: the clients are held out of it again before it starts
				if herr := s.hold(ctx, p.ID); herr != nil {
					err = fmt.Errorf("holding the clients out of the restored instance %d: %w", p.ID, herr)
				}
			}
		case StepStart:
			rep.Reached, err = s.Restorer.StartPaused(ctx, params(p))
		case StepPromote:
			rep.Timeline, err = s.Restorer.Promote(ctx, params(p))
			if _, marked := s.markOf(p.ID); err == nil && marked {
				// From here the instance is the restored primary: when a lease loss stops it (the managers restart together and the first lease round of a restarted one can
				// find no majority) only the HA path can start it again, because the steps of the restore that follow need the system database.
				err = s.Manager.MarkRestoringPromoted(p.ID, req.RestoreID)
			}
		case StepSettle:
			err = s.Restorer.Settle(ctx, params(p), lin, true)
		case StepRollback:
			err = s.Restorer.Rollback(ctx, params(p), lin, true)
		case StepSize:
			rep.OldBytes, err = s.Restorer.OldSize(params(p))
		case StepCleanup:
			if rep.OldBytes, err = s.Restorer.OldSize(params(p)); err == nil {
				err = s.Restorer.Cleanup(ctx, params(p))
			}
		}
		if err != nil {
			return rep, err
		}
	case StepRelease:
		for _, l := range all {
			if req.StandbysOnly && l.Role != instance.RoleStandby {
				continue
			}
			if err := s.Manager.ClearRestoring(l.ID, req.RestoreID); err != nil {
				return rep, err
			}
			rep.Instances = append(rep.Instances, l.ID)
		}
		if req.Start {
			for _, id := range rep.Instances {
				if has, err := s.Restorer.HasData(id); err != nil {
					return rep, err
				} else if !has {
					// an instance directory that the rollback left with no data directory (it was made for the restore): nothing to start
					continue
				}
				if err := s.Manager.Start(ctx, id); err != nil {
					return rep, fmt.Errorf("starting instance %d: %w", id, err)
				}
			}
		}
	default:
		return rep, fmt.Errorf("the restore step %q is not known", req.Step)
	}
	return rep, nil
}

// markOf says whether a restore has the instance on this server (a server with no manager has no mark).
func (s *Server) markOf(id int) (int64, bool) {
	if s.Manager == nil {
		return 0, false
	}
	return s.Manager.Restoring(id)
}
