// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package switcher is the part of one server in the switch-on and the switch-off of backup and restore (design 9.1, 9.3, 9.6): it finds the instances of the server and their
// lineages, checks that the server can take part, and calls internal/backup/enable for them. It is what jobs.Worker calls when the leader's task asks.
package switcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/enable"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// Local is one instance directory of this server.
type Local struct {
	ID int
	// Group is the shard group the instance serves, or a negative number while the catalog has not said.
	Group int
	// Primary is true for the primary of its group, false for a standby.
	Primary bool
	// Unfinished is true while the copy that makes the instance is not complete.
	Unfinished bool
}

// Server is what the switcher needs of the server it runs on.
type Server interface {
	enable.Instances
	// Locals lists the instances of the server.
	Locals() []Local
	// SystemIdentifier reads the system identifier of an instance, running or not.
	SystemIdentifier(ctx context.Context, id int) (string, error)
}

// Switcher implements jobs.Switcher.
type Switcher struct {
	// Host names the server in the answers.
	Host string
	// Helper is the path of kingres-backup that the archive line names and DataDir the data directory of kingresd that holds the state files.
	Helper, DataDir string
	S               Server
	// Pending lists the settings that wait for a restart in a running instance (pg_settings.pending_restart); nil means none is asked.
	Pending func(ctx context.Context, id int) ([]string, error)
	// SharedWAL says whether the WAL of an instance is on the shared WAL device (phase 20); nil means it never is.
	SharedWAL func(id int) bool
	// WalSpace reads the shared WAL device for the given instances (the ones whose WAL is on it): its name, the room left and the need of phase 20's formula for them without
	// the allowance of backup. nil means the room is not read (the leader then cannot judge the allowance and does not refuse for it).
	WalSpace func(ctx context.Context, onDevice []Local) (WalSpace, error)
	// Stat is os.Stat (a test replaces it).
	Stat func(string) (os.FileInfo, error)
}

// WalSpace is the reading of the shared WAL device of a server.
type WalSpace struct {
	Device               string
	FreeBytes, NeedBytes int64
}

var _ jobs.Switcher = (*Switcher)(nil)

func (s *Switcher) stat(p string) (os.FileInfo, error) {
	if s.Stat != nil {
		return s.Stat(p)
	}
	return os.Stat(p)
}

// helperProblem says why the helper cannot be run, "" when it can.
func (s *Switcher) helperProblem() string {
	fi, err := s.stat(s.Helper)
	switch {
	case err != nil:
		return "the helper " + s.Helper + " is not there"
	case !fi.Mode().IsRegular():
		return "the helper " + s.Helper + " is not a file"
	case runtime.GOOS != "windows" && fi.Mode().Perm()&0o111 == 0:
		return "the helper " + s.Helper + " cannot be run (no execute permission)"
	}
	return ""
}

// Check answers whether this server can take part.
func (s *Switcher) Check(ctx context.Context) (jobs.SwitchCheck, error) {
	out := jobs.SwitchCheck{Server: s.Host, Helper: s.Helper}
	if p := s.helperProblem(); p != "" {
		out.Problems = append(out.Problems, p)
	} else {
		out.HelperOK = true
	}
	var onDevice []Local
	for _, l := range s.S.Locals() {
		if l.Unfinished {
			continue
		}
		out.Instances++
		if l.Group < 0 {
			out.Problems = append(out.Problems, fmt.Sprintf("the group of instance %d is not known yet", l.ID))
		}
		if _, err := s.S.SystemIdentifier(ctx, l.ID); err != nil {
			out.Problems = append(out.Problems, fmt.Sprintf("the system identifier of instance %d cannot be read: %v", l.ID, err))
		}
		if s.SharedWAL != nil && s.SharedWAL(l.ID) {
			out.SharedWALDevice = true
			onDevice = append(onDevice, l)
		}
	}
	if len(onDevice) > 0 && s.WalSpace != nil {
		sp, err := s.WalSpace(ctx, onDevice)
		if err != nil {
			out.Problems = append(out.Problems, "the shared WAL device cannot be read: "+err.Error())
		} else {
			out.WalDevice, out.WalFreeBytes, out.WalNeedBytes, out.WalInstances = sp.Device, sp.FreeBytes, sp.NeedBytes, len(onDevice)
		}
	}
	if out.Instances == 0 {
		out.Problems = append(out.Problems, "it has no finished instance")
	}
	return out, nil
}

// instances makes the list that internal/backup/enable works on.
func (s *Switcher) instances(ctx context.Context, withState bool) ([]enable.Instance, []Local, error) {
	var out []enable.Instance
	var locals []Local
	for _, l := range s.S.Locals() {
		if l.Unfinished {
			continue
		}
		if withState {
			if _, err := archive.ReadState(archive.StatePath(s.DataDir, false, l.ID)); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return nil, nil, fmt.Errorf("instance %d: the state file: %w", l.ID, err)
			}
			out = append(out, enable.Instance{ID: l.ID, Primary: l.Primary})
			locals = append(locals, l)
			continue
		}
		if l.Group < 0 {
			return nil, nil, fmt.Errorf("the group of instance %d is not known yet", l.ID)
		}
		sid, err := s.S.SystemIdentifier(ctx, l.ID)
		if err != nil {
			return nil, nil, fmt.Errorf("instance %d: the system identifier: %w", l.ID, err)
		}
		out = append(out, enable.Instance{ID: l.ID, Primary: l.Primary, Lineage: repo.Lineage{GroupID: l.Group, SystemIdentifier: sid}})
		locals = append(locals, l)
	}
	return out, locals, nil
}

func (s *Switcher) reply(locals []Local, res []enable.Result, pending func(int) []string) jobs.SwitchReply {
	rep := jobs.SwitchReply{Server: s.Host, Instances: []jobs.SwitchedInstance{}}
	byID := map[int]Local{}
	for _, l := range locals {
		byID[l.ID] = l
	}
	for _, r := range res {
		l := byID[r.ID]
		role := "standby"
		if l.Primary {
			role = "primary"
		}
		si := jobs.SwitchedInstance{ID: r.ID, Group: l.Group, Role: role, Reloaded: r.Reloaded, RestartPending: r.RestartPending}
		if pending != nil {
			si.Pending = pending(r.ID)
		}
		rep.Instances = append(rep.Instances, si)
	}
	return rep
}

// PutState writes the file of the archive of the cluster on this server, with this server's own helper (design 9.3): the leader sends it to a server that joins after the
// switch-on, before its first instance is made, so that the instance is staged at its first start (Provision).
func (s *Switcher) PutState(ctx context.Context, cfg enable.ServerConfig) error {
	if p := s.helperProblem(); p != "" {
		return errors.New(p)
	}
	cfg.Helper = s.Helper
	if err := enable.WriteServerConfig(s.DataDir, cfg); err != nil {
		return err
	}
	// a change of the settings reaches the instances that exist: the helper reads its state file at every push
	if _, err := enable.RefreshState(s.DataDir, cfg); err != nil {
		return err
	}
	// archive.timeoutSeconds reaches archive_timeout of the instances at once, by a reload (issue 72)
	insts, _, err := s.instances(ctx, true)
	if err != nil {
		return err
	}
	ids := make([]int, len(insts))
	for i, in := range insts {
		ids[i] = in.ID
	}
	_, err = enable.ApplyArchiveTimeout(ctx, s.S, ids, cfg.TimeoutSeconds)
	return err
}

// Enable stages the archive on every finished instance of the server.
func (s *Switcher) Enable(ctx context.Context, req jobs.EnableRequest) (jobs.SwitchReply, error) {
	if p := s.helperProblem(); p != "" {
		return jobs.SwitchReply{}, errors.New(p)
	}
	insts, locals, err := s.instances(ctx, false)
	if err != nil {
		return jobs.SwitchReply{}, err
	}
	// a server with no finished instance yet is switched on as well: its file is written, and the instances it gets later are staged from it (design 9.3)
	cfg := enable.Config{Helper: s.Helper, DataDir: s.DataDir, ClusterID: req.Repo.ClusterID, Settings: req.Settings,
		Repository: archive.RepoRef{Kind: req.Repo.Kind, Path: req.Repo.Directory, S3: req.Repo.S3, RepositoryID: req.Repo.ID, Encryption: req.Repo.Encryption, Refs: req.Repo.Refs}}
	pend := map[int][]string{}
	pendingFn := func(ctx context.Context, id int) (bool, error) {
		if s.Pending == nil {
			return false, nil
		}
		names, err := s.Pending(ctx, id)
		if err != nil {
			return false, err
		}
		pend[id] = names
		for _, n := range names {
			if n == "archive_mode" {
				return true, nil
			}
		}
		return false, nil
	}
	res, err := enable.Enable(ctx, s.S, cfg, insts, pendingFn)
	if err != nil {
		return jobs.SwitchReply{}, err
	}
	return s.reply(locals, res, func(id int) []string { return pend[id] }), nil
}

// Disable switches the archive off on every instance that has a state file.
func (s *Switcher) Disable(ctx context.Context) (jobs.SwitchReply, error) {
	insts, locals, err := s.instances(ctx, true)
	if err != nil {
		return jobs.SwitchReply{}, err
	}
	res, err := enable.Disable(ctx, s.S, s.DataDir, insts)
	if err != nil {
		return jobs.SwitchReply{}, err
	}
	return s.reply(locals, res, nil), nil
}

// Provision stages the archive of an instance that is about to start and has none (design 9.3: an instance made after the switch-on gets the block from its first start).
// It does nothing while the server has no file of the switch-on, for an instance whose copy is not complete, and for an instance that has a state file already. An
// instance whose group is not known yet, or whose system identifier cannot be read, is refused: starting it would leave a primary whose WAL is not archived.
func (s *Switcher) Provision(ctx context.Context, id int) error {
	if _, err := enable.ReadServerConfig(s.DataDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, l := range s.S.Locals() {
		if l.ID != id {
			continue
		}
		if l.Unfinished {
			return nil
		}
		sid, err := s.S.SystemIdentifier(ctx, id)
		if err != nil {
			return fmt.Errorf("instance %d: the system identifier: %w", id, err)
		}
		// An instance whose group the catalog has not named (the home instance of a server that joins) is armed in the state awaitGroup: it archives nothing and keeps
		// every segment until CompleteGroup, so no WAL is lost for a restore to a point in time.
		_, err = enable.Provision(ctx, s.S, s.DataDir, enable.Instance{ID: id, Primary: l.Primary, GroupUnknown: l.Group < 0, Lineage: repo.Lineage{GroupID: max(l.Group, 0), SystemIdentifier: sid}})
		return err
	}
	return nil
}

// CompleteGroups gives the archive of every instance that waits for its group (Provision, state awaitGroup) the lineage once the catalog names the group. It is called after
// the role files were read from the catalog. It returns the ids it completed.
func (s *Switcher) CompleteGroups(ctx context.Context) ([]int, error) {
	var done []int
	var first error
	for _, l := range s.S.Locals() {
		if l.Unfinished || l.Group < 0 {
			continue
		}
		st, err := archive.ReadState(archive.StatePath(s.DataDir, false, l.ID))
		if err != nil || st.State != archive.StateAwaitGroup {
			continue
		}
		sid, err := s.S.SystemIdentifier(ctx, l.ID)
		if err == nil {
			var ok bool
			ok, err = enable.CompleteGroup(s.DataDir, enable.Instance{ID: l.ID, Primary: l.Primary, Lineage: repo.Lineage{GroupID: l.Group, SystemIdentifier: sid}})
			if ok {
				done = append(done, l.ID)
			}
		}
		if err != nil && first == nil {
			first = fmt.Errorf("instance %d: %w", l.ID, err)
		}
	}
	return done, first
}

// Describe is a short text of a check for a message.
func Describe(c jobs.SwitchCheck) string {
	if len(c.Problems) == 0 {
		return c.Server + ": ready"
	}
	return c.Server + ": " + strings.Join(c.Problems, "; ")
}
