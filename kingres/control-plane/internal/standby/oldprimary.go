// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// The old primary comes back as a standby (design ha-phase5-part2.md, section 6; increment 4).
//
// A directory whose role file says primary is rewound or copied over only when this server can prove, from what only
// it knows, that it is the former primary of the group and that nothing may run on it any more: the role file says
// primary of exactly this group, the instance is stopped, the lease of the group is not this server's and is not
// being adopted, a marker of a hand-over, a fence or a wait is on disk, the plan says that the primary of the group
// is another server, and the catalog term the leader asks under is newer than the one the role file was written
// under. Then the directory becomes a standby in an order that survives a crash at every point: the mark of an
// unfinished copy first, the role file (standby) second, only then the data are touched; the mark names the step, so
// that a rewind that was interrupted is repaired by a base backup and one that finished is not done again.

// ErrOldPrimaryRunning means that the directory of the former primary is running: the leader's demote has to stop it
// first (the fence of last resort of the failover); nothing is rewound under a running instance.
var ErrOldPrimaryRunning = errors.New("standby: the old primary of the group runs")

// ErrNotFormerPrimary means that the directory is a primary that this server cannot prove to be the former primary
// of the group, so it is not touched.
var ErrNotFormerPrimary = fmt.Errorf("%w: the instance is a primary that is not proved to be the former primary of the group", ErrNotProvedStandby)

// ErrFormerPrimaryHere means that this server still holds the stopped former primary of the group: that directory becomes the standby, a second copy
// next to it is not made. (With one the server would stay unready: its instance waits for a lease that it never gets.)
var ErrFormerPrimaryHere = errors.New("standby: this server holds the former primary of the group, which has to become its standby")

// OldPrimaryInfo is what the rebuild of an old primary found out and did; the leader keeps it for the report.
type OldPrimaryInfo struct {
	// Method is "clean" (a plain start as a standby: nothing to rewind), "pgRewind" or "baseBackup".
	Method string `json:"method"`
	// DivergenceLsn is where the histories parted (pg_rewind --dry-run), OldEndLsn the end of the old primary's WAL
	// (its last checkpoint after crash recovery).
	DivergenceLsn string `json:"divergenceLsn,omitempty"`
	OldEndLsn     string `json:"oldEndLsn,omitempty"`
	// DivergenceBytes is what the old primary wrote after the divergence point (the writes that are discarded);
	// RewindBytes what pg_rewind copied (what it would copy, from the dry run).
	DivergenceBytes *int64 `json:"divergenceBytes,omitempty"`
	RewindBytes     *int64 `json:"rewindBytes,omitempty"`
	Message         string `json:"message,omitempty"`

	// noRewind says that the dry run found nothing to rewind: the directory was shut down cleanly and the history of the new primary parts from it
	// exactly where its WAL ends (a planned switchover). Not part of the report.
	noRewind bool
}

var (
	reDiverged = regexp.MustCompile(`diverged at WAL location ([0-9A-Fa-f]+/[0-9A-Fa-f]+) on timeline (\d+)`)
	reCopy     = regexp.MustCompile(`need to copy (\d+) MB`)
)

// ParseRewind reads what pg_rewind --dry-run --progress printed: the divergence point and the megabytes to copy.
func ParseRewind(out string) (lsn string, mb *int64) {
	if m := reDiverged.FindStringSubmatch(out); m != nil {
		lsn = m[1]
	}
	if m := reCopy.FindStringSubmatch(out); m != nil {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			mb = &n
		}
	}
	return lsn, mb
}

// NoRewindNeeded tells whether pg_rewind --dry-run found nothing to rewind because the histories parted exactly where the target's WAL ends (the target is a direct
// ancestor of the source), as it is after a clean stop that the standby received whole. pg_rewind prints "no rewind required" for another case as well: when both
// clusters are on the same timeline it says so and stops without looking at how far the target's WAL reaches (a freshly promoted source whose end-of-recovery
// checkpoint is not done yet still shows the old timeline), so that output proves nothing. Only the English text of pg_rewind counts: a translated or missing line
// is "not proved", and the rewind goes the usual way.
func NoRewindNeeded(out string) bool {
	return reDiverged.MatchString(out) && strings.Contains(out, "no rewind required") && !strings.Contains(out, "on the same timeline")
}

// PrimaryFacts is what the decision to skip pg_rewind reads from the new primary: the timeline it writes to now and the settings that a standby must not have
// lower than its primary (the keys of standbyFloorSettings).
type PrimaryFacts struct {
	Timeline int64
	Settings map[string]int64
}

// standbyFloorSettings are the settings that a hot standby must have at least as high as its primary: a standby that replays the parameter change of a primary with
// higher values stops. The key is the name of the setting, the value the label that pg_controldata prints for the value the old primary last ran with.
var standbyFloorSettings = map[string]string{
	"max_connections":           "max_connections setting",
	"max_worker_processes":      "max_worker_processes setting",
	"max_wal_senders":           "max_wal_senders setting",
	"max_prepared_transactions": "max_prepared_xacts setting",
	"max_locks_per_transaction": "max_locks_per_xact setting",
}

// primaryFacts reads the facts of the new primary (a test replaces it): the timeline that its WAL is written to now (the first eight hexadecimal digits of the
// name of the current WAL file; the checkpoint timeline of pg_control_checkpoint would still be the old one until the end-of-recovery checkpoint is done) and the
// current values of the settings.
func (a *Agent) primaryFacts(ctx context.Context, e Entry) (PrimaryFacts, error) {
	if a.PrimaryFacts != nil {
		return a.PrimaryFacts(ctx, e)
	}
	c, err := a.Svc.RemoteConn(ctx, e.PrimaryServer, e.PrimaryPort, "postgres")
	if err != nil {
		return PrimaryFacts{}, errors.New("the new primary cannot be reached")
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var f PrimaryFacts
	if err := c.QueryRow(ctx, `SELECT ('x' || substr(pg_walfile_name(pg_current_wal_insert_lsn()), 1, 8))::bit(32)::bigint`).Scan(&f.Timeline); err != nil {
		return PrimaryFacts{}, fmt.Errorf("reading the timeline of the new primary: %w", err)
	}
	names := make([]string, 0, len(standbyFloorSettings))
	for n := range standbyFloorSettings {
		names = append(names, n)
	}
	rows, err := c.Query(ctx, `SELECT name, setting::bigint FROM pg_settings WHERE name = ANY($1)`, names)
	if err != nil {
		return PrimaryFacts{}, fmt.Errorf("reading the settings of the new primary: %w", err)
	}
	defer rows.Close()
	f.Settings = map[string]int64{}
	for rows.Next() {
		var n string
		var v int64
		if err := rows.Scan(&n, &v); err != nil {
			return PrimaryFacts{}, err
		}
		f.Settings[n] = v
	}
	return f, rows.Err()
}

// cleanJoin says whether the old primary can follow the new one as it is, without pg_rewind. It does only when every one of these holds, and any doubt (an unparseable
// or translated line, an unreadable fact) means "no" and the rewind or the base backup as before:
//   - the rebuild belongs to a planned switchover that proved the new primary to hold the shutdown checkpoint of the old one (planned: told by the leader, from the
//     failover, never inferred here);
//   - the dry run printed where the histories parted and "no rewind required" and did not say that both clusters are on the same timeline (info.noRewind);
//   - pg_controldata says "shut down" (not "shut down in recovery") and the timeline of the latest checkpoint is lower than the timeline the new primary writes to now;
//   - none of the settings that a standby needs at least as high as its primary is lower on the old primary than on the new one (the rewind brings the override file of
//     the new primary; a plain start would not).
//
// It fills the numbers of the report: nothing was written after the divergence and nothing is copied.
func (a *Agent) cleanJoin(ctx context.Context, id int, e Entry, info *OldPrimaryInfo, planned bool) bool {
	if !planned || !info.noRewind {
		return false
	}
	cd, err := a.mgr().ControlData(ctx, id)
	if err != nil || cd["Database cluster state"] != "shut down" {
		return false
	}
	oldTLI, err := strconv.ParseInt(cd["Latest checkpoint's TimeLineID"], 10, 64)
	if err != nil || oldTLI <= 0 {
		return false
	}
	f, err := a.primaryFacts(ctx, e)
	if err != nil {
		a.Log.Info("standby: the facts of the new primary could not be read, so the old primary is rewound", "group", e.Group, "error", err)
		return false
	}
	if f.Timeline <= oldTLI {
		return false
	}
	for name, label := range standbyFloorSettings {
		mine, perr := strconv.ParseInt(cd[label], 10, 64)
		theirs, ok := f.Settings[name]
		if perr != nil || !ok || mine < theirs {
			return false
		}
	}
	zero := int64(0)
	info.DivergenceBytes, info.RewindBytes = &zero, &zero
	return true
}

// lsnValue turns "X/Y" into the byte position.
func lsnValue(s string) (uint64, bool) {
	hi, lo, ok := strings.Cut(strings.TrimSpace(s), "/")
	if !ok {
		return 0, false
	}
	h, err1 := strconv.ParseUint(hi, 16, 32)
	l, err2 := strconv.ParseUint(lo, 16, 32)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return h<<32 | l, true
}

// lsnDiff is b - a in bytes, when both parse and b is not before a.
func lsnDiff(a, b string) (int64, bool) {
	x, ok1 := lsnValue(a)
	y, ok2 := lsnValue(b)
	if !ok1 || !ok2 || y < x {
		return 0, false
	}
	return int64(y - x), true
}

// formerPrimaryDir finds the directory that holds the former primary of the group on this server: the one whose role
// file says primary of the group, or standby of the group with the mark of an unfinished copy (an earlier attempt of
// this rebuild). It answers nothing when there are two.
func (a *Agent) formerPrimaryDir(group int32) (int, bool) {
	found := 0
	for _, id := range a.mgr().IDs() {
		r, exists, err := a.mgr().RoleOf(id)
		if err != nil || !exists || r.Group != group {
			continue
		}
		if r.Writable() || (r.IsStandby() && a.mgr().CopyUnfinished(id)) {
			if found != 0 {
				return 0, false
			}
			found = id
		}
	}
	return found, found != 0
}

// dirFor is the directory a rebuild of e works on: the one that holds this standby already, the one the entry names,
// for a diverged rebuild the former primary of the group, else the standby directory of the group.
func (a *Agent) dirFor(e Entry, diverged bool) int {
	for _, id := range a.mgr().IDs() {
		if m, err := a.metaOf(id); err == nil && m.ID == e.ID {
			return id
		}
	}
	if e.InstanceID > 0 {
		return e.InstanceID
	}
	if diverged {
		if id, ok := a.formerPrimaryDir(e.Group); ok {
			return id
		}
	}
	return e.dir()
}

// enterFormer says whether the rebuild of directory id is the one of a former primary, and refuses a primary that is not
// proved to be one. It returns false for a directory that is a standby already (the ordinary rebuild applies) and for
// one that does not exist.
func (a *Agent) enterFormer(ctx context.Context, id int, e Entry, term int64) (bool, error) {
	r, exists, err := a.mgr().RoleOf(id)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrNotProvedStandby, err)
	}
	if exists && r.IsStandby() && a.mgr().CopyUnfinished(id) && r.Group == e.Group {
		return true, nil // an earlier attempt of this rebuild: the role file and the mark are the proof
	}
	if !exists || !r.Writable() {
		return false, nil
	}
	if r.Group != e.Group {
		return false, fmt.Errorf("%w: its role file names shard group %d", ErrNotFormerPrimary, r.Group)
	}
	if a.FormerPrimary == nil {
		return false, fmt.Errorf("%w: this server cannot tell whether the lease of the group is held", ErrNotFormerPrimary)
	}
	up, err := a.mgr().Running(ctx, id)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrNotFormerPrimary, err)
	}
	if up {
		return false, ErrOldPrimaryRunning
	}
	if e.PrimaryServer == a.Self {
		return false, fmt.Errorf("%w: the plan names this server as the primary of the group", ErrNotFormerPrimary)
	}
	var newest int64
	var owner string
	if a.GroupEpoch != nil {
		newest, owner = a.GroupEpoch(e.Group)
	}
	if err := superseded(newest, r.Epoch, owner != "" && owner != a.Self, term, r.Term); err != nil {
		return false, err
	}
	if err := a.FormerPrimary(e.Group); err != nil {
		return false, fmt.Errorf("%w: %w", ErrNotFormerPrimary, err)
	}
	return true, nil
}

// formerPrimaries are the directories of this server that are proved to be former primaries by the same checks that the rebuild of one makes
// (enterFormer), with the epochs alone: without a newer epoch in the grantor's record nothing is reported. The leader may have given up the record
// of such a directory while the server was away (Leader.watchOldPrimaries); this is how it learns that the directory is still there.
func (a *Agent) formerPrimaries(ctx context.Context) []FormerPrimary {
	if a.GroupEpoch == nil {
		return nil
	}
	var out []FormerPrimary
	for _, id := range a.mgr().IDs() {
		r, exists, err := a.mgr().RoleOf(id)
		if err != nil || !exists || !r.Writable() || r.Group < 0 {
			continue
		}
		if only, ok := a.formerPrimaryDir(r.Group); !ok || only != id {
			continue
		}
		_, owner := a.GroupEpoch(r.Group)
		if former, err := a.enterFormer(ctx, id, Entry{Group: r.Group, PrimaryServer: owner}, 0); err == nil && former {
			out = append(out, FormerPrimary{Group: r.Group, InstanceID: id})
		}
	}
	return out
}

// superseded says whether something newer than the directory of a former primary exists. With epochs (ADR 0091) the answer is the epoch this
// server's grantor has recorded against the one of the directory; the catalog term, which a restore can set back, counts only while neither
// has an epoch. An equal epoch that another server has is newer as well: two directories never hold one.
func superseded(newest, own int64, anothers bool, term, ownTerm int64) error {
	switch {
	case newest > own || newest == own && own > 0 && anothers:
		return nil
	case newest > 0 || own > 0:
		return fmt.Errorf("%w: no epoch newer than the one of its directory (%d) is recorded here (%d)", ErrNotFormerPrimary, own, newest)
	case term <= 0 || term <= ownTerm:
		return fmt.Errorf("%w: the catalog term %d is not newer than the one of its role file (%d)", ErrNotFormerPrimary, term, ownTerm)
	}
	return nil
}

// rebuildFormerLocked turns the directory of the former primary of e.Group into the standby e. The caller holds opMu and
// has proved the directory (enterFormer). With copyOnly the data are replaced by a base backup without a try of
// pg_rewind: the rebuild of a standby that lost its slot, or one that a cut off copy left.
func (a *Agent) rebuildFormerLocked(ctx context.Context, id int, e Entry, term int64, switchoverProved, copyOnly bool) (CreateResponse, error) {
	mgr := a.mgr()
	mk, err := mgr.Managed(id)
	if err != nil {
		return CreateResponse{}, err
	}
	slot := SlotName(e.ID)
	conninfo, err := a.replConninfo(e.PrimaryServer, e.PrimaryPort, AppName(e.ID), "")
	if err != nil {
		return CreateResponse{}, fmt.Errorf("standby: building the replication connection: %w", err)
	}
	rewindConninfo, err := a.replConninfo(e.PrimaryServer, e.PrimaryPort, AppName(e.ID), "postgres")
	if err != nil {
		return CreateResponse{}, fmt.Errorf("standby: building the rewind connection: %w", err)
	}
	if copyOnly {
		// What can fail without a change is asked first: a standby that runs stays as it is then. The slot is made
		// anew, a lost one never serves again.
		if err := a.refuseMovingSource(ctx, e); err != nil {
			return CreateResponse{}, err
		}
		if err := a.dropSlotOnPrimary(ctx, e, slot); err != nil {
			return CreateResponse{}, err
		}
	}
	// 1. The mark first, the role file second: from here on the directory is a standby that is being made, and nothing
	//    but this rebuild may delete or rewrite it. A mark that exists is an earlier attempt: its step stays.
	if !mgr.CopyUnfinished(id) {
		if err := mgr.MarkCopyUnfinished(id); err != nil {
			return CreateResponse{}, fmt.Errorf("standby: marking the directory as an unfinished copy: %w", err)
		}
	}
	// The server-level values of this instance are kept aside: pg_rewind and a base backup bring the primary's.
	if err := mgr.KeepOwnConfig(id); err != nil {
		return CreateResponse{}, fmt.Errorf("standby: keeping the configuration of the instance: %w", err)
	}
	role := instance.Role{Group: e.Group, Role: instance.RoleStandby, Origin: instance.OriginCopy, Term: term}
	if cur, exists, rerr := mgr.RoleOf(id); rerr == nil && exists && cur.Term > role.Term {
		role.Term = cur.Term
	}
	if err := mgr.WriteRole(id, role); err != nil {
		return CreateResponse{}, err
	}
	// A standby that is rebuilt because it is ahead of its primary may still be running; a former primary never is.
	if up, rerr := mgr.Running(ctx, id); rerr == nil && up {
		if err := mgr.Stop(ctx, id); err != nil {
			return CreateResponse{}, fmt.Errorf("standby: stopping the instance before it is rewound: %w", err)
		}
	}
	if err := a.slotOnPrimary(ctx, e, slot); err != nil {
		return CreateResponse{}, err
	}
	if copyOnly && mgr.CopyStep(id) == instance.CopyStarted {
		if err := mgr.SetCopyStep(id, instance.CopyBackup); err != nil {
			return CreateResponse{}, err
		}
	}
	info := OldPrimaryInfo{}
	method := "pgRewind"
	switch mgr.CopyStep(id) {
	case instance.CopyRewound:
		// The rewind of an earlier attempt finished; only what follows was interrupted.
	case instance.CopyRewinding, instance.CopyBackup:
		method = "baseBackup" // an interrupted pg_rewind leaves the target in an undefined state: only a new copy repairs it
	default:
		// Measure what is about to be discarded, while the directory is still the old primary's.
		info = a.measureDivergence(ctx, id, rewindConninfo)
		if a.cleanJoin(ctx, id, e, &info, switchoverProved) {
			// A planned switchover: the old primary was stopped cleanly and the new primary's history starts where its WAL ends. Nothing is rewound and
			// nothing is copied; the directory only becomes a standby (the role file and the mark came first) and replays the new timeline.
			if cerr := mgr.StartAsStandby(ctx, id); cerr != nil {
				return CreateResponse{}, fmt.Errorf("standby: making the cleanly stopped old primary a standby: %w", cerr)
			}
			_ = mgr.SetCopyStep(id, instance.CopyRewound)
			method = "clean"
		} else {
			_ = mgr.SetCopyStep(id, instance.CopyRewinding)
			lastCheckpoint, shutDown := "", false
			if info.OldEndLsn == "" {
				if cd, cerr := mgr.ControlData(ctx, id); cerr == nil {
					// A directory whose state is "shut down" has finished its crash recovery (the dry run does it before it refuses): its shutdown checkpoint is the end of
					// the old primary's WAL and not only a checkpoint that it had before.
					lastCheckpoint, shutDown = endOfOldWal(cd)
				}
			}
			rerr := error(nil)
			rout := ""
			if a.FailRewind != nil && a.FailRewind() {
				rerr = errors.New("fault injection: pg_rewind is made to fail")
			} else {
				rout, rerr = mgr.Rewind(ctx, id, rewindConninfo)
			}
			if rerr != nil {
				a.Log.Info("standby: pg_rewind of the old primary was not possible, taking a base backup", "group", e.Group, "error", rerr)
				info.Message = "pg_rewind was not possible: " + clipErr(rerr)
				method = "baseBackup"
			} else {
				_ = mgr.SetCopyStep(id, instance.CopyRewound)
				completeFromRewind(&info, rout, lastCheckpoint, shutDown)
			}
		}
	}
	if method == "baseBackup" {
		if err := a.refuseMovingSource(ctx, e); err != nil {
			return CreateResponse{}, err
		}
		settings, err := a.standbySettings(id, conninfo, slot)
		if err != nil {
			return CreateResponse{}, err
		}
		_ = mgr.SetCopyStep(id, instance.CopyBackup)
		if err := mgr.RebaseStandby(ctx, id, instance.StandbySpec{ID: id, Settings: settings, Conninfo: conninfo, Slot: slot, Edit: standbyEdit(conninfo, slot)}); err != nil {
			return CreateResponse{}, fmt.Errorf("standby: taking a base backup for the old primary of shard group %d: %w", e.Group, err)
		}
	} else if err := mgr.Modify(id, func(s *instance.ManagedSettings) error {
		// pg_rewind copied the managed configuration of the new primary over this one: the standby fields are written again, on the settings as they are when
		// this runs (nothing is read before it: a change made while the rewind ran, such as the quota, stays), under the lock of the managed settings.
		standbyEdit(conninfo, slot)(s)
		// The old primary is a standby from here on: its backup block is kept as it is now, but its summarizer is off (design 9.1a).
		if s.Backup != nil {
			b := *s.Backup
			b.Summarize = false
			s.Backup = &b
		}
		return nil
	}); err != nil {
		return CreateResponse{}, fmt.Errorf("standby: writing the managed settings of the old primary: %w", err)
	}
	if err := mgr.RestoreOwnConfig(id); err != nil {
		return CreateResponse{}, fmt.Errorf("standby: writing the configuration of the instance back: %w", err)
	}
	if _, err := a.syncAccess(ctx, id); err != nil {
		return CreateResponse{}, fmt.Errorf("standby: writing the access rules of the old primary: %w", err)
	}
	e.Port, e.InstanceID = mk.Port, id
	if err := a.writeMeta(id, e); err != nil {
		return CreateResponse{}, fmt.Errorf("standby: recording the standby: %w", err)
	}
	// 2. The directory is a standby: the markers that held the old primary back are removed (before it starts, so that
	//    nothing reads them as a hold on a running standby), and the mark of the unfinished copy goes last.
	if a.BecameStandby != nil {
		a.BecameStandby(e.Group, id)
	}
	if err := mgr.ClearCopyUnfinished(id); err != nil {
		return CreateResponse{}, fmt.Errorf("standby: clearing the mark of an unfinished copy: %w", err)
	}
	info.Method = method
	if info.Message != "" {
		info.Message += " "
	}
	if method == "clean" {
		info.Message += "The old primary was stopped cleanly and the history of the new primary starts where its WAL ends: it was started as a standby without a rebuild."
	} else {
		info.Message += "The old primary was rebuilt as a standby by " + map[string]string{"pgRewind": "pg_rewind", "baseBackup": "a new base backup"}[method] + "."
	}
	if copyOnly {
		res, err := a.startExisting(ctx, id, e)
		if err != nil {
			return res, err
		}
		a.audit(ctx, "standbyInstanceRebuilt", strconv.FormatInt(e.ID, 10), audit.OutcomeSuccess, map[string]any{"group": e.Group, "server": a.Self, "method": "base backup"})
		res.InstanceID = id
		return res, nil
	}
	a.audit(ctx, "oldPrimaryRebuilt", strconv.FormatInt(e.ID, 10), audit.OutcomeSuccess, map[string]any{"group": e.Group, "server": a.Self, "method": info.Method})
	res, err := a.startExisting(ctx, id, e)
	if err != nil {
		return res, err
	}
	res.InstanceID, res.OldPrimary = id, &info
	return res, nil
}

// standbySettings are the managed settings of the former primary's own instance, made those of a standby of e's
// primary: no synchronous list (it is the primary's business), hot standby, the connection and the slot.
func (a *Agent) standbySettings(id int, conninfo, slot string) (instance.ManagedSettings, error) {
	s, err := a.mgr().Settings(id)
	if err != nil {
		return instance.ManagedSettings{}, fmt.Errorf("standby: reading the managed settings of the old primary: %w", err)
	}
	standbyEdit(conninfo, slot)(&s)
	return s, nil
}

// standbyEdit returns the change that makes managed settings those of a standby: the same fields whether it is applied to the settings read at the start of the
// rebuild (the base backup) or to the settings as they are when the rewind is done.
func standbyEdit(conninfo, slot string) func(*instance.ManagedSettings) {
	return func(s *instance.ManagedSettings) {
		s.Extra = maps.Clone(s.Extra)
		if s.Extra == nil {
			s.Extra = map[string]string{}
		}
		delete(s.Extra, syncNamesKey)
		s.Extra["hot_standby"] = "on"
		s.Extra["primary_conninfo"] = conninfo
		s.Extra["primary_slot_name"] = slot
	}
}

// measureDivergence reads what the old primary holds that the new one does not, before it is discarded: pg_rewind
// --dry-run says where the histories parted and how much would be copied, and the shutdown checkpoint it leaves (crash
// recovery is finished first) is the end of the old primary's WAL. Every part is best effort: a report without a
// number is better than a rebuild that does not happen.
func (a *Agent) measureDivergence(ctx context.Context, id int, rewindConninfo string) OldPrimaryInfo {
	var info OldPrimaryInfo
	out, err := a.mgr().RewindDryRun(ctx, id, rewindConninfo)
	if err != nil && strings.Contains(err.Error(), "shut down cleanly") {
		// A primary that was fenced has to finish its crash recovery first: pg_rewind does it, and even with --dry-run it
		// then stops with this refusal. The recovery is done by now: asked again, the target is clean.
		out, err = a.mgr().RewindDryRun(ctx, id, rewindConninfo)
	}
	if err != nil {
		a.Log.Info("standby: measuring the divergence of the old primary failed", "error", err)
		info.Message = "The divergence could not be measured: " + clipErr(err) + "."
		return info
	}
	info.noRewind = NoRewindNeeded(out)
	lsn, mb := ParseRewind(out)
	info.DivergenceLsn = lsn
	if mb != nil {
		b := *mb << 20
		info.RewindBytes = &b
	}
	if cd, err := a.mgr().ControlData(ctx, id); err == nil {
		info.OldEndLsn = cd["Latest checkpoint location"]
	}
	if d, ok := lsnDiff(info.DivergenceLsn, info.OldEndLsn); ok {
		info.DivergenceBytes = &d
	}
	return info
}

func clipErr(err error) string {
	s := err.Error()
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

// replConninfo is the replication connection string to a primary (a test replaces it).
func (a *Agent) replConninfo(host string, port int, app, db string) (string, error) {
	if a.Conninfo != nil {
		return a.Conninfo(host, port, app, db)
	}
	return a.Svc.ReplicationConninfo(host, port, app, db)
}

// slotOnPrimary makes sure the slot of the standby exists on its primary (a test replaces it).
func (a *Agent) slotOnPrimary(ctx context.Context, e Entry, slot string) error {
	if a.EnsureSlot != nil {
		return a.EnsureSlot(ctx, e, slot)
	}
	return a.ensureSlot(ctx, e, slot)
}

// completeFromRewind fills what the dry run could not tell (a primary that was fenced has to finish its crash recovery
// first, and pg_rewind --dry-run then refuses) from what the rewind itself printed: where the histories parted and the
// megabytes it copied. The end of the old WAL is the last checkpoint of the directory: when the directory is shut down
// (shutDown: the crash recovery was finished before the rewind) that is the end itself, so the bytes written after the
// divergence are measured, and zero when the old WAL ends before the point where the histories parted (the new primary had
// everything the old one had, and more); when it is not, the bytes are a lower bound and, when the checkpoint is before the
// divergence, not known at all, and the message says so.
func completeFromRewind(info *OldPrimaryInfo, out, lastCheckpoint string, shutDown bool) {
	if info.DivergenceLsn != "" {
		return
	}
	lsn, mb := ParseRewind(out)
	if lsn == "" {
		return
	}
	info.DivergenceLsn = lsn
	if mb != nil && info.RewindBytes == nil {
		b := *mb << 20
		info.RewindBytes = &b
	}
	info.Message = "The histories parted at " + lsn + "; the dry run could not measure the old WAL (the instance needed crash recovery), so what follows is the divergence the rewind itself reported."
	if lastCheckpoint == "" {
		return
	}
	info.OldEndLsn = lastCheckpoint
	d, ok := lsnDiff(lsn, lastCheckpoint)
	switch {
	case ok && shutDown:
		info.DivergenceBytes = &d
		info.Message += " The bytes written after the divergence are at least the distance to the shutdown checkpoint of the old primary (the record itself is not counted)."
	case ok:
		info.DivergenceBytes = &d
		info.Message += " The bytes written after the divergence are at least the distance to the last checkpoint."
	case shutDown:
		zero := int64(0)
		info.DivergenceBytes = &zero
		info.Message += " The old primary's WAL ends before that point: it wrote nothing after the divergence but its shutdown checkpoint."
	}
}

// endOfOldWal reads the last checkpoint of a directory and whether it is the end of the old primary's WAL: only a directory whose state is "shut down" has finished
// its crash recovery, so only then is the checkpoint the end and not just one that the directory had before.
func endOfOldWal(controlData map[string]string) (checkpoint string, shutDown bool) {
	return controlData["Latest checkpoint location"], controlData["Database cluster state"] == "shut down"
}

// dropSlotOnPrimary drops the slot of a standby on its primary before a new copy (a test sets Agent.DropSlot).
func (a *Agent) dropSlotOnPrimary(ctx context.Context, e Entry, slot string) error {
	if a.DropSlot != nil {
		return a.DropSlot(ctx, e, slot)
	}
	c, err := a.Svc.RemoteConn(ctx, e.PrimaryServer, e.PrimaryPort, "postgres")
	if err != nil {
		return connectError(e, err)
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	if err := a.dropSlot(ctx, c, slot); err != nil {
		return fmt.Errorf("standby: dropping the old replication slot: %w", err)
	}
	return nil
}
