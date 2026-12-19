// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clonesnap

import (
	"fmt"
	"sort"
	"time"
)

// What a server tells about one of its instances for a clone or a snapshot (design section 16.1, the answer of the internal call POST /storage/report), and the
// decisions that the leader makes from the answers of all servers: the strategy of each instance (16.2), the space check with the worst case (rule 7) and the estimate
// of the closed time and of the replay of a standby (8.5, 16.3). Nothing here touches a disk or a database: the numbers come in, the verdicts come out, and each
// verdict is a function that a test can drive with a table.

// Share says whether the file system of an instance can share the blocks of two files (the probe of 16.4).
type Share string

const (
	ShareYes     Share = "yes"
	ShareNo      Share = "no"
	ShareUnknown Share = "unknown"
)

// Role of an instance in its group.
const (
	RolePrimary = "primary"
	RoleStandby = "standby"
)

// InstanceStorage is the storage report of one instance (16.1).
type InstanceStorage struct {
	ServerID   string `json:"serverId"`
	InstanceID int32  `json:"instanceId"`
	GroupID    int32  `json:"groupId"`
	Role       string `json:"role"`
	// DataDirTotalBytes and DataDirFreeBytes are the statfs of the data directory of the instance; DeviceID is opaque and equal for instances on one file system.
	DataDirTotalBytes int64  `json:"dataDirTotalBytes"`
	DataDirFreeBytes  int64  `json:"dataDirFreeBytes"`
	DeviceID          string `json:"deviceId"`
	// WalDeviceID and WalDirFreeBytes are the device of pg_wal, which may differ from the data device.
	WalDeviceID     string `json:"walDeviceId"`
	WalDirFreeBytes int64  `json:"walDirFreeBytes"`
	// FsType is the statfs f_type as hex, for display only.
	FsType string `json:"fsType"`
	// DatabaseBytes is pg_database_size of the source on this instance (a standby too).
	DatabaseBytes int64 `json:"databaseBytes"`
	// FileCopyMethodEffective is SHOW file_copy_method; FileCopyMethodHasClone is whether this build offers the value clone (pg_settings.enumvals).
	FileCopyMethodEffective string     `json:"fileCopyMethodEffective"`
	FileCopyMethodHasClone  bool       `json:"fileCopyMethodHasClone"`
	BlocksShare             Share      `json:"blocksShare"`
	ProbedAt                *time.Time `json:"probedAt,omitempty"`
	// ReplayLagBytes is the replay lag of a standby. CopyBytesPerSecond is the copy speed that the probe measured (0: not measured).
	ReplayLagBytes     int64 `json:"replayLagBytes"`
	CopyBytesPerSecond int64 `json:"copyBytesPerSecond"`
	// TablespaceInUse says that the database has objects in a tablespace other than its default (a clone is refused: 16.4).
	TablespaceInUse bool `json:"tablespaceInUse"`
	// RemoteApply names what gives the strictest write confirmation (remote_apply) on this instance: its own setting, or a setting of a database or of a role (13.1: a going back
	// by copyOpen is refused then).
	RemoteApply []string `json:"remoteApply,omitempty"`
}

// The strategies and methods of a copy.
const (
	StrategyFileCopy = "fileCopy"
	StrategyWalLog   = "walLog"
	MethodClone      = "clone"
	MethodCopy       = "copy"
)

// Choice is the strategy of one instance. Method is empty for walLog.
type Choice struct {
	Strategy string `json:"strategy"`
	Method   string `json:"method,omitempty"`
	// Why says in one line what decided it (for the plan).
	Why string `json:"why"`
	// Warning is set when the choice will not do what its name promises (a forced clone where blocks are not shared, a build without clone).
	Warning string `json:"warning,omitempty"`
}

// Shares says whether a copy of this instance is a metadata operation: the method is clone and the probe says the blocks are shared.
func (c Choice) Shares(in InstanceStorage) bool {
	return c.Strategy == StrategyFileCopy && c.Method == MethodClone && in.BlocksShare == ShareYes && in.FileCopyMethodHasClone
}

// ChooseStrategy is the decision of 16.2 for one instance. requested is the request's strategy ("auto" or "" for the setting's value, "fileCopy" or "walLog"); the
// setting clone.strategy is used when the request names none, and clone.fileCopyMethod decides the method of a file copy.
func ChooseStrategy(in InstanceStorage, s Clone, requested string) Choice {
	want := requested
	if want == "" || want == "auto" {
		want = s.Strategy
	}
	if want == "walLog" {
		return Choice{Strategy: StrategyWalLog, Why: "walLog was asked for"}
	}
	canClone := in.BlocksShare == ShareYes && in.FileCopyMethodHasClone
	if s.FileCopyMethod == "clone" {
		c := Choice{Strategy: StrategyFileCopy, Method: MethodClone, Why: "clone.fileCopyMethod is clone"}
		switch {
		case !in.FileCopyMethodHasClone:
			c.Method = MethodCopy
			c.Warning = "this build of PostgreSQL has no file_copy_method clone: the copy is a full copy"
		case in.BlocksShare != ShareYes:
			c.Warning = fmt.Sprintf("a forced clone on %s copies: the file system does not share blocks (the kernel falls back to a copy without an error)", fsName(in))
		}
		return c
	}
	if s.FileCopyMethod == "auto" && canClone {
		return Choice{Strategy: StrategyFileCopy, Method: MethodClone, Why: "the file system shares blocks"}
	}
	if want == "auto" && in.DatabaseBytes <= s.WalLogBelowBytes {
		return Choice{Strategy: StrategyWalLog, Why: "blocks are not shared and the database is below clone.walLogBelowBytes"}
	}
	why := "blocks are not shared"
	if s.FileCopyMethod == "copy" {
		why = "clone.fileCopyMethod is copy"
	}
	return Choice{Strategy: StrategyFileCopy, Method: MethodCopy, Why: why}
}
func fsName(in InstanceStorage) string {
	if in.FsType == "" {
		return "this file system"
	}
	return "file system type " + in.FsType
}

// Refusal is a reason that the clone or snapshot cannot start; Code is one of the problem codes of section 17.3.
type Refusal struct {
	Code     string `json:"code"`
	Detail   string `json:"detail"`
	ServerID string `json:"serverId,omitempty"`
	Instance int32  `json:"instanceId,omitempty"`
}

// SpaceLine is the space of one instance before and after the worst case, for the plan.
type SpaceLine struct {
	FreeBytesBefore            int64 `json:"freeBytesBefore"`
	FreeBytesAfterWorstCase    int64 `json:"freeBytesAfterWorstCase"`
	WalFreeBytesAfterWorstCase int64 `json:"walFreeBytesAfterWorstCase"`
}

// StandbyReserveFactor is the factor of clone.freeSpacePercent that a standby must keep (16.1): a standby that runs out of space while it replays the copy is the
// dangerous case.
const StandbyReserveFactor = 2

// SpaceCheck is the check of rule 7: the worst case of the copies on each file system, the WAL that the strategy writes on the device of pg_wal, and the reserve. The
// instances that share blocks need nothing at the copy. It returns one line for each instance (in the order of the input) and every refusal, naming the server and
// the instance, so that the plan shows all of them at once.
func SpaceCheck(in []InstanceStorage, choices []Choice, s Clone) ([]SpaceLine, []Refusal) {
	type devNeed struct{ data, wal int64 }
	byDev := map[string]*devNeed{}
	// A device id is the st_dev of the file system on its own server, so two servers can report the same one: the key names the server too, or the copies of
	// different servers would be summed against each other (a refusal for space that is there).
	devKey := func(i InstanceStorage, dev string) string { return i.ServerID + "\x00" + dev }
	walDev := func(i InstanceStorage) string {
		if i.WalDeviceID == "" {
			return devKey(i, i.DeviceID)
		}
		return devKey(i, i.WalDeviceID)
	}
	for k, i := range in {
		d := byDev[devKey(i, i.DeviceID)]
		if d == nil {
			d = &devNeed{}
			byDev[devKey(i, i.DeviceID)] = d
		}
		w := byDev[walDev(i)]
		if w == nil {
			w = &devNeed{}
			byDev[walDev(i)] = w
		}
		c := choices[k]
		switch {
		case c.Strategy == StrategyWalLog:
			// the copy is written once into the data files and once through the WAL
			d.data += i.DatabaseBytes
			w.wal += i.DatabaseBytes
		case !c.Shares(i):
			d.data += i.DatabaseBytes
		}
		// the WAL that a lagging standby's slot retains while it replays
		if i.Role == RoleStandby {
			w.wal += i.ReplayLagBytes
		}
	}
	lines := make([]SpaceLine, len(in))
	var refusals []Refusal
	for k, i := range in {
		d, w := byDev[devKey(i, i.DeviceID)], byDev[walDev(i)]
		need := d.data
		// the WAL counts on the data device when pg_wal is on it
		if walDev(i) == devKey(i, i.DeviceID) {
			need += w.wal
		}
		after := i.DataDirFreeBytes - need
		walAfter := i.WalDirFreeBytes
		if walDev(i) != devKey(i, i.DeviceID) {
			walAfter -= w.wal
		}
		lines[k] = SpaceLine{FreeBytesBefore: i.DataDirFreeBytes, FreeBytesAfterWorstCase: after, WalFreeBytesAfterWorstCase: walAfter}
		pct := int64(s.FreeSpacePercent)
		if i.Role == RoleStandby {
			pct *= StandbyReserveFactor
		}
		reserve := i.DataDirTotalBytes / 100 * pct
		if after < reserve {
			refusals = append(refusals, Refusal{Code: "insufficient_disk", ServerID: i.ServerID, Instance: i.InstanceID,
				Detail: fmt.Sprintf("server %s, instance %d (%s): %d bytes would be free after the copy, and %d%% of the disk (%d bytes) must remain", i.ServerID, i.InstanceID, i.Role, after, pct, reserve)})
		} else if walDev(i) != devKey(i, i.DeviceID) && walAfter < i.DataDirTotalBytes/100*pct {
			refusals = append(refusals, Refusal{Code: "insufficient_disk", ServerID: i.ServerID, Instance: i.InstanceID,
				Detail: fmt.Sprintf("server %s, instance %d: the device of pg_wal would have %d bytes free after the WAL of the copy", i.ServerID, i.InstanceID, walAfter)})
		}
	}
	sort.SliceStable(refusals, func(a, b int) bool {
		if refusals[a].ServerID != refusals[b].ServerID {
			return refusals[a].ServerID < refusals[b].ServerID
		}
		return refusals[a].Instance < refusals[b].Instance
	})
	return lines, refusals
}

// The estimate of the closed time (8.5, 16.3).
const (
	// SafetyFactor multiplies a measured copy time.
	SafetyFactor = 2
	// SharedCopySeconds is the time that a copy by clone is assumed to take whatever its size: a metadata operation (two immediate checkpoints and the bookkeeping).
	SharedCopySeconds = 10
	// AssumedBytesPerSecond is the copy speed assumed when the probe did not measure one (the plan says "assumed").
	AssumedBytesPerSecond = 50 << 20
)

// The basis of an estimate.
const (
	BasisShared   = "shared"
	BasisMeasured = "measured"
	BasisAssumed  = "assumed"
)

// CopySeconds estimates how long the copy of an instance takes, and says on what the figure rests. The closed time of a primary is the largest of these.
func CopySeconds(in InstanceStorage, c Choice) (seconds int64, basis string) {
	if c.Shares(in) {
		return SharedCopySeconds, BasisShared
	}
	speed, basis := in.CopyBytesPerSecond, BasisMeasured
	if speed <= 0 {
		speed, basis = AssumedBytesPerSecond, BasisAssumed
	}
	t := in.DatabaseBytes / speed
	if in.DatabaseBytes%speed != 0 {
		t++
	}
	return t * SafetyFactor, basis
}

// ReplayCheck is the check of a standby (16.1, 8.5): its replay of the copy is estimated, and a standby with no measurement refuses the plan instead of being
// estimated. It returns the estimate for the plan (0 for a primary) and the refusals.
func ReplayCheck(in InstanceStorage, c Choice, s Clone) (seconds int64, r *Refusal) {
	if in.Role != RoleStandby {
		return 0, nil
	}
	if c.Shares(in) {
		return SharedCopySeconds, nil
	}
	if in.CopyBytesPerSecond <= 0 {
		return 0, &Refusal{Code: "copy_speed_not_measured", ServerID: in.ServerID, Instance: in.InstanceID,
			Detail: fmt.Sprintf("the copy speed of the disk of the standby of server %s (instance %d) is not measured yet, so its replay of the copy cannot be estimated. The measurement runs when a plan is asked for and its result is kept for ten minutes: ask for the plan again in a minute", in.ServerID, in.InstanceID)}
	}
	t, _ := CopySeconds(in, c)
	if t > int64(s.MaxStandbyReplaySeconds) {
		return t, &Refusal{Code: "standby_replay_too_long", ServerID: in.ServerID, Instance: in.InstanceID,
			Detail: fmt.Sprintf("the standby of server %s (instance %d) is estimated to replay the copy for %d seconds, more than clone.maxStandbyReplaySeconds (%d)", in.ServerID, in.InstanceID, t, s.MaxStandbyReplaySeconds)}
	}
	return t, nil
}

// ClosurePlan is the closure part of the plan: the closed time is the longest copy of any primary, and the basis is the weakest one that figure rests on.
type ClosurePlan struct {
	WillClose        bool     `json:"willClose"`
	EstimatedSeconds int64    `json:"estimatedSeconds"`
	EstimateBasis    []string `json:"estimateBasis"`
	DeadlineSeconds  int      `json:"deadlineSeconds"`
}

// PlanClosure estimates the closed time of a clone of a live database from the primaries: the copies run at the same time on every group, so the closed time is the
// slowest one (plus the quiet wait of the closure). A plan whose estimate is over clone.maxClosedSeconds is refused with closure_deadline.
func PlanClosure(in []InstanceStorage, choices []Choice, s Clone, willClose bool) (ClosurePlan, []Refusal) {
	p := ClosurePlan{WillClose: willClose, DeadlineSeconds: s.MaxClosedSeconds}
	seen := map[string]bool{}
	var worst int64
	for k, i := range in {
		if i.Role != RolePrimary {
			continue
		}
		t, b := CopySeconds(i, choices[k])
		if !seen[b] {
			seen[b] = true
			p.EstimateBasis = append(p.EstimateBasis, b)
		}
		if t > worst {
			worst = t
		}
	}
	sort.Strings(p.EstimateBasis)
	if !willClose {
		return p, nil
	}
	p.EstimatedSeconds = worst
	if worst > int64(s.MaxClosedSeconds) {
		return p, []Refusal{{Code: "closure_deadline", Detail: fmt.Sprintf("the closed time is estimated at %d seconds, more than clone.maxClosedSeconds (%d)", worst, s.MaxClosedSeconds)}}
	}
	return p, nil
}
