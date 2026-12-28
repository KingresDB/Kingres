// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package restoreplan is the planner of a restore (design 13.1, 14, 15.2): it reads, never changes. From a request, the restore point (when the target is one), the
// complete backups of each group and the repository it proves, for every group, the backup to start from, the WAL range, that every segment of the range is in the
// archive (a hole is the refusal archive_gap), the disk and the time that the restore needs, and what it loses; it refuses a target that the kind does not allow
// (R6). The plan has a digest and a restore starts only with it, so a plan that went stale is refused.
package restoreplan

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// The kinds of a restore.
const (
	KindCluster  = "cluster"
	KindInstance = "instance"
	KindDatabase = "database"
	KindTable    = "table"
)

// The kinds of a target.
const (
	TargetRestorePoint = "restorePoint"
	TargetTime         = "time"
	TargetLatest       = "latest"
)

// The codes of the refusals.
const (
	CodeTargetNotAllowed = "target_not_allowed"
	CodeArchiveGap       = "archive_gap"
	CodeTopologyChanged  = "topology_changed"
	CodeScratchNoRoom    = "scratch_no_room"
	CodeNoBackup         = "no_backup"
	// CodeEngineMajorMismatch is the refusal of a backup that another PostgreSQL major made than the one the servers run (409 engine_major_mismatch).
	CodeEngineMajorMismatch = "engine_major_mismatch"
)

// Refusal is a request that the planner refuses; Code is the problem code of the contract (422 for target_not_allowed, 409 for the others).
type Refusal struct {
	Code, Text string
}

func (r *Refusal) Error() string { return r.Code + ": " + r.Text }

// Invalid is a request that is malformed (400).
type Invalid struct{ Field, Message string }

func (e *Invalid) Error() string { return e.Field + ": " + e.Message }

// Target is where the restore ends.
type Target struct {
	Type           string `json:"type"`
	RestorePointID *int64 `json:"restorePointId,omitempty"`
	Time           string `json:"time,omitempty"`
}

// Request is the body of planRestore, and the part of the body of startRestore that the plan depends on.
type Request struct {
	Kind   string `json:"kind"`
	Target Target `json:"target"`
	// GroupID names the group of an instance restore, and the group whose database or table is restored (left out: the only group that has a lineage).
	GroupID  *int   `json:"groupId,omitempty"`
	Database string `json:"database,omitempty"`
	// Table is "schema.table" (the schema is public when left out); NewName is the new database, or the new table (a name, or "schema.name").
	Table        string `json:"table,omitempty"`
	NewName      string `json:"newName,omitempty"`
	RepositoryID *int64 `json:"repositoryId,omitempty"`
}

var nameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$-]{0,62}$`)

// Validate checks the shape of a request; it knows nothing of the repository.
func (r Request) Validate() error {
	switch r.Kind {
	case KindCluster, KindInstance, KindDatabase, KindTable:
	default:
		return &Invalid{"kind", "the kind of a restore is cluster, instance, database or table"}
	}
	switch r.Target.Type {
	case TargetRestorePoint:
		if r.Target.RestorePointID == nil {
			return &Invalid{"target.restorePointId", "a target that is a restore point names it"}
		}
	case TargetTime:
		if _, err := ParseTime(r.Target.Time); err != nil {
			return &Invalid{"target.time", err.Error()}
		}
	case TargetLatest:
	default:
		return &Invalid{"target.type", "the target is a restorePoint, a time or latest"}
	}
	switch r.Kind {
	case KindInstance:
		if r.GroupID == nil {
			return &Invalid{"groupId", "the restore of an instance names its group"}
		}
	case KindDatabase:
		if !nameRE.MatchString(r.Database) {
			return &Invalid{"database", "name the database to restore"}
		}
		if !nameRE.MatchString(r.NewName) {
			return &Invalid{"newName", "name the new database: letters, digits, underscore, dollar and hyphen, up to 63"}
		}
		if r.NewName == r.Database {
			return &Invalid{"newName", "a restore never overwrites: the new name must not be the name of the database"}
		}
	case KindTable:
		if !nameRE.MatchString(r.Database) {
			return &Invalid{"database", "name the database that holds the table"}
		}
		if _, _, err := SplitName(r.Table); err != nil {
			return &Invalid{"table", err.Error()}
		}
		if _, _, err := SplitName(r.NewName); err != nil {
			return &Invalid{"newName", err.Error()}
		}
		fs, ft, _ := SplitName(r.Table)
		ts, tt, _ := SplitName(r.NewName)
		if fs == ts && ft == tt {
			return &Invalid{"newName", "a restore never overwrites: the new table must not be the table that is restored"}
		}
	}
	return nil
}

// SplitName splits "schema.table" (the schema is public when there is no dot).
func SplitName(s string) (schema, table string, err error) {
	if s == "" {
		return "", "", errors.New("a table name is needed")
	}
	schema, table = "public", s
	if i := strings.IndexByte(s, '.'); i >= 0 {
		schema, table = s[:i], s[i+1:]
	}
	if !nameRE.MatchString(schema) || !nameRE.MatchString(table) {
		return "", "", fmt.Errorf("%q is not a name of a table: schema.table, with letters, digits, underscore and hyphen", s)
	}
	return schema, table, nil
}

// ParseTime reads the time of a target the way PickBackup does: RFC 3339 with a zone.
func ParseTime(s string) (time.Time, error) {
	t, err := time.Parse("2006-01-02 15:04:05Z07:00", strings.Replace(s, "T", " ", 1))
	if err != nil {
		return time.Time{}, fmt.Errorf("%q is not a time with a zone, like 2026-12-01T10:30:00Z", s)
	}
	return t, nil
}

// NormalTime is the one form of a target time (issue 71): UTC, a space between the date and the time, microseconds at most (PostgreSQL keeps no more) and the zone
// written as +00:00, the form that recovery_target_time reads whatever the request said (a Z, an offset, fractions). Two spellings of one instant give one plan digest.
func NormalTime(s string) (string, error) {
	t, err := ParseTime(s)
	if err != nil {
		return "", err
	}
	return t.UTC().Truncate(time.Microsecond).Format("2006-01-02 15:04:05.999999") + "+00:00", nil
}

// PointNode is one primary of a restore point.
type PointNode struct {
	NodeID     int    `json:"nodeId"`
	GroupID    int    `json:"groupId"`
	RestoreLSN string `json:"restoreLsn"`
	Timeline   uint32 `json:"timeline"`
	WALArrived bool   `json:"walArrived"`
}

// Point is a restore point as the planner reads it.
type Point struct {
	ID      int64
	Name    string
	TakenAt time.Time
	State   string
	Nodes   []PointNode
}

// Group is what is known of one group: its lineage and its complete backups, oldest first.
type Group struct {
	GroupID int
	Lineage repo.Lineage
	Backups []repo.BackupRecord
}

// Server is a server that the restore will use, with what it has.
type Server struct {
	ID string
	// FreeBytes is the free space of the file system that holds the restore; negative when it was not read.
	FreeBytes int64
	// MemoryMegabytes is what the scratch instance is given.
	MemoryMegabytes int
	// ReservePercent is the share of the file system that this server leaves free (its own restore.scratchReservePercent); 0 takes Inputs.ReservePercent.
	ReservePercent int
	// Groups are the groups whose instance the server will host (a scratch restore: the one group).
	Groups []int
}

// Inputs are what the planner reads.
type Inputs struct {
	Request Request
	// Point is the restore point of a target that is one.
	Point *Point
	// Groups holds the groups that have a lineage in the repository, by id.
	Groups map[int]Group
	// LiveGroups are the groups that have an active primary now; nil means "not read" (the check of the topology is then left out).
	LiveGroups []int
	// Moved, Uncertain and Members say for a restore of a cluster which primaries ran on another server at the restore point (Placement), and which servers there are.
	Moved     []MovedPrimary
	Uncertain []int
	Members   []string
	Store     repo.Store
	Servers   []Server
	Now       time.Time
	// ReservePercent is restore.scratchReservePercent; ReplayMBps is restore.assumedReplayMegabytesPerSecond; ReadMBps the read rate of the probe (0: not measured).
	ReservePercent int
	ReplayMBps     float64
	ReadMBps       float64
	// WALAllowanceBytes is the term W of the disk formula (default 1 GiB: max_wal_size of an instance made with the defaults).
	WALAllowanceBytes int64
	// EngineMajor is the PostgreSQL major that the servers of the cluster run (0: not read, and the check of the majors is left out). A backup is restored by the major
	// that made it: the package of a new major does not carry the binaries of the old one, and there is no move between majors.
	EngineMajor int
	// Upgrade is the unfinished upgrade of the cluster (phase 19) that a cluster restore ends, or nil when none is unfinished (design 24, the exit of a failed upgrade).
	Upgrade *UpgradeInfo
	// Database is what the registry knows of the database of a table or a database restore; nil when it is not read or the database is not registered (the planner then
	// decides as before, and the run refuses what it cannot do).
	Database *DatabaseFacts
}

// DatabaseFacts is what the plan of a table or a database restore needs to know of the live database to refuse what the run cannot do.
type DatabaseFacts struct {
	// Sharded is the sharding_enabled of the database. A database that is not sharded lives on the map group (group 0) and nowhere else; a sharded one has its distributed data on every group.
	Sharded bool
	// Distributed lists every distributed table of the live database ("schema.table", a hash or a reference table), all of them: it is the one source of what the plan and the
	// start refuse for a distributed table (service.Service.Distributed).
	Distributed []string
}

// maxNamedTables is how many distributed tables a refusal names; the rest are counted.
const maxNamedTables = 10

// ShardedDatabaseRefusal is the one text that refuses the restore of a database that is sharded or has distributed tables: the plan and the early check of the start both use it.
// It names at most ten of the distributed tables and counts the rest.
func ShardedDatabaseRefusal(database string, distributed []string) string {
	text := fmt.Sprintf("the database %s is sharded: its distributed tables hold rows on every group, and a restore of a database reads one group into a new database", database)
	if n := len(distributed); n > 0 {
		shown := distributed
		if n > maxNamedTables {
			shown = distributed[:maxNamedTables]
		}
		text += " (distributed tables: " + strings.Join(shown, ", ")
		if n > len(shown) {
			text += fmt.Sprintf(" and %d more", n-len(shown))
		}
		text += ")"
	}
	return text + ". A sharded database is brought back by a restore of the cluster"
}

// DistributedTableRefusal is the text that refuses the restore of a distributed table.
func DistributedTableRefusal(table string) string {
	return fmt.Sprintf("the table %s is a distributed table: its rows are on every group and a restore of a table reads one group. Only a table that is not distributed can be restored", table)
}

// IsDistributed says whether the table ("schema.table", the schema public when left out) is one of the distributed tables.
func (d *DatabaseFacts) IsDistributed(table string) bool {
	if d == nil {
		return false
	}
	sch, tab, err := SplitName(table)
	if err != nil {
		return false
	}
	for _, n := range d.Distributed {
		if n == sch+"."+tab {
			return true
		}
	}
	return false
}

// homeGroup is the group that holds the data of a database that is not sharded.
const homeGroup = 0

// UpgradeInfo names an unfinished upgrade of the cluster: the person types Name to confirm that the restore ends it.
type UpgradeInfo struct {
	// Name is the id of the upgrade: the id of its newest task, or its target version when no task is known.
	Name string `json:"name"`
	// Target is the version the upgrade was going to, and State is the state of the cluster (none or mixed).
	Target string `json:"target,omitempty"`
	State  string `json:"state"`
}

// GroupPlan is the plan for one group.
type GroupPlan struct {
	GroupID int `json:"groupId"`
	// SystemIdentifier names the lineage of the group that the backups are of.
	SystemIdentifier string `json:"systemIdentifier"`
	// Backups are the labels of the chain, the full backup first.
	Backups []string `json:"backups"`
	// WALRange is the first and the last segment that the restore reads.
	WALRange        WALRange `json:"walRange"`
	ArchiveComplete bool     `json:"archiveComplete"`
	// Bytes is what is downloaded (the stored size of the chain plus the WAL).
	Bytes            int64    `json:"bytes"`
	EstimatedSeconds int64    `json:"estimatedSeconds"`
	EstimateInputs   Estimate `json:"estimateInputs"`
	// Target is how the recovery of the group ends.
	Target GroupTarget `json:"target"`
	// RestoredBytes is D of the disk formula.
	RestoredBytes int64 `json:"restoredBytes"`
	// LastArchivedSegment is the newest segment of the archive of the group (an instance restore ends there).
	LastArchivedSegment string `json:"lastArchivedSegment,omitempty"`
	// RestoreLSN is the LSN of the restore point of the group (a restore to a point): the replay must have reached it before the group is promoted.
	RestoreLSN string `json:"restoreLsn,omitempty"`
	// LastArchivedAt is when that segment reached the repository (an instance restore loses everything after it; the person types this time to confirm).
	LastArchivedAt time.Time `json:"lastArchivedAt,omitempty"`
}

// WALRange names the segments.
type WALRange struct {
	First string `json:"first"`
	Last  string `json:"last"`
	Count int    `json:"count"`
}

// GroupTarget is the recovery target of one group: a named point, an LSN, a time or the end of the archive.
type GroupTarget struct {
	Kind     string `json:"kind"`
	Value    string `json:"value,omitempty"`
	Timeline uint32 `json:"timeline,omitempty"`
}

// Estimate says what the estimate of the time is made of (design 27).
type Estimate struct {
	DownloadMegabytesPerSecond float64 `json:"downloadMegabytesPerSecond"`
	DownloadMeasured           bool    `json:"downloadMeasured"`
	ReplayMegabytesPerSecond   float64 `json:"replayMegabytesPerSecond"`
	WALBytes                   int64   `json:"walBytes"`
	ChainBytes                 int64   `json:"chainBytes"`
}

// ServerPlan is what a server needs and has.
type ServerPlan struct {
	ServerID        string `json:"serverId"`
	DiskNeededBytes int64  `json:"diskNeededBytes"`
	// DiskFreeBytes is -1 when the free space of the server was not read.
	DiskFreeBytes   int64 `json:"diskFreeBytes"`
	MemoryMegabytes int   `json:"memoryMegabytes"`
	// Terms names the four terms of the formula (D, C, W, O) that were counted.
	Terms map[string]int64 `json:"terms"`
}

// Refusal in a plan is a thing that a restore that started now would be refused for (it does not make the plan fail).
type PlanRefusal struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

// Plan is the answer of planRestore.
type Plan struct {
	Digest string  `json:"digest"`
	Kind   string  `json:"kind"`
	Target Target  `json:"target"`
	Point  *string `json:"restorePoint,omitempty"`
	// Request is the normalized request that the digest covers.
	Request Request      `json:"request"`
	Groups  []GroupPlan  `json:"groups"`
	Servers []ServerPlan `json:"servers"`
	Loses   struct {
		HoursAfterPoint float64 `json:"hoursAfterPoint"`
		Text            string  `json:"text"`
	} `json:"loses"`
	Rewinds struct {
		LedgerChains []string `json:"ledgerChains"`
	} `json:"rewinds"`
	Reissues struct {
		Sequences bool `json:"sequences"`
	} `json:"reissues"`
	// NotRestored lists what a restore of a table or a database leaves out; Notes are the other things the reader should know.
	NotRestored   []string      `json:"notRestored,omitempty"`
	Notes         []string      `json:"notes,omitempty"`
	Confirmations []string      `json:"confirmations"`
	Refusals      []PlanRefusal `json:"refusals"`
	// Upgrade is set for a cluster restore while an upgrade of the cluster is unfinished: the restore ends it, the state of the cluster becomes none in the restored system
	// database, and the confirmation names it (confirm.upgrade).
	Upgrade *UpgradeInfo `json:"upgrade,omitempty"`
}

// Digest of a plan covers what the restore would do, and not what changes by itself (the free space, the clock).
type digestDoc struct {
	Request Request     `json:"request"`
	Point   string      `json:"point,omitempty"`
	Groups  []GroupPlan `json:"groups"`
}

func digestOf(req Request, point string, groups []GroupPlan) string {
	stable := make([]GroupPlan, len(groups))
	for i, g := range groups {
		g.EstimatedSeconds, g.EstimateInputs = 0, Estimate{}
		stable[i] = g
	}
	b, _ := json.Marshal(digestDoc{Request: req, Point: point, Groups: stable})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Build makes the plan. It returns a *Refusal for a request that cannot be planned and an *Invalid for one that is malformed.
func Build(ctx context.Context, in Inputs) (Plan, error) {
	req := in.Request
	if err := req.Validate(); err != nil {
		return Plan{}, err
	}
	if req.Target.Type == TargetTime {
		// once, before the digest and before anything reaches recovery_target_time
		nt, err := NormalTime(req.Target.Time)
		if err != nil {
			return Plan{}, &Invalid{"target.time", err.Error()}
		}
		req.Target.Time = nt
		in.Request = req
	}
	var plan Plan
	plan.Kind, plan.Target, plan.Request = req.Kind, req.Target, req
	plan.Refusals = []PlanRefusal{}
	if in.WALAllowanceBytes == 0 {
		in.WALAllowanceBytes = 1 << 30
	}
	if in.ReplayMBps <= 0 {
		in.ReplayMBps = 20
	}

	// R6: what a target may be, by kind
	switch req.Kind {
	case KindCluster:
		if req.Target.Type != TargetRestorePoint {
			return plan, &Refusal{CodeTargetNotAllowed, "a cluster is restored only to a restore point: the groups of a cluster must come back at one coordinated point, and a time or the end of the archive is not one"}
		}
	case KindInstance:
		if req.Target.Type != TargetLatest {
			return plan, &Refusal{CodeTargetNotAllowed, "one instance is restored only to the end of its WAL: a group that goes back alone breaks the distributed transactions and the map of buckets"}
		}
	case KindDatabase, KindTable:
		// a sharded database, or one that has distributed tables, is refused with the one text of ShardedDatabaseRefusal, whether or not it names tables
		if db := in.Database; db != nil && (db.Sharded || len(db.Distributed) > 0) && req.Kind == KindDatabase {
			return plan, &Refusal{CodeTargetNotAllowed, ShardedDatabaseRefusal(req.Database, db.Distributed)}
		}
		if db := in.Database; db != nil && req.Kind == KindTable && db.IsDistributed(req.Table) {
			return plan, &Refusal{CodeTargetNotAllowed, DistributedTableRefusal(req.Table)}
		}
		if db := in.Database; db != nil && !db.Sharded {
			// a database that is not sharded is wholly on the map group: a time or the end of the archive is one moment there
			break
		}
		if req.Target.Type != TargetRestorePoint && len(in.Groups) > 1 {
			return plan, &Refusal{CodeTargetNotAllowed, "the cluster has several groups: a time, or the end of the archive, is not one moment on all of them. Choose a restore point"}
		}
	}

	var groupIDs []int
	var point *Point
	if req.Target.Type == TargetRestorePoint {
		point = in.Point
		if point == nil {
			return plan, &Refusal{CodeTargetNotAllowed, "the restore point does not exist"}
		}
		if point.State != "taken" {
			return plan, &Refusal{CodeTargetNotAllowed, "the restore point is " + point.State + " and is not usable"}
		}
		name := point.Name
		plan.Point = &name
		for _, n := range point.Nodes {
			if !n.WALArrived {
				return plan, &Refusal{CodeArchiveGap, fmt.Sprintf("the WAL that holds the restore point has not arrived in the repository for group %d (segment of %s on timeline %d)", n.GroupID, n.RestoreLSN, n.Timeline)}
			}
		}
	}
	switch req.Kind {
	case KindCluster:
		for _, n := range point.Nodes {
			groupIDs = append(groupIDs, n.GroupID)
		}
	case KindInstance:
		groupIDs = []int{*req.GroupID}
	default:
		if db := in.Database; db != nil && !db.Sharded {
			if req.GroupID != nil && *req.GroupID != homeGroup {
				return plan, &Refusal{CodeTargetNotAllowed, fmt.Sprintf("the database %s is not sharded: all of it is on group %d, and group %d does not hold it", req.Database, homeGroup, *req.GroupID)}
			}
			groupIDs = []int{homeGroup}
			break
		}
		g, err := pickGroup(req, in.Groups, point)
		if err != nil {
			return plan, err
		}
		groupIDs = []int{g}
	}
	sort.Ints(groupIDs)
	groupIDs = dedup(groupIDs)

	if in.LiveGroups != nil && (req.Kind == KindCluster || req.Kind == KindInstance) {
		live := map[int]bool{}
		for _, g := range in.LiveGroups {
			live[g] = true
		}
		for _, g := range groupIDs {
			if !live[g] {
				return plan, &Refusal{CodeTopologyChanged, fmt.Sprintf("group %d has no server now: there is nowhere to restore it", g)}
			}
		}
	}

	if req.Kind == KindCluster && len(in.Moved) > 0 {
		return plan, &Refusal{CodeTopologyChanged, MovedRefusalText(point.Name, in.Moved, in.Members)}
	}
	if req.Kind == KindCluster && len(in.Uncertain) > 0 {
		plan.Notes = append(plan.Notes, UncertainPlacementNote(in.Uncertain))
	}

	for _, gid := range groupIDs {
		g, ok := in.Groups[gid]
		if !ok || len(g.Backups) == 0 {
			return plan, &Refusal{CodeNoBackup, fmt.Sprintf("group %d has no complete backup in the repository", gid)}
		}
		gp, err := planGroup(ctx, in, g, point)
		if err != nil {
			return plan, err
		}
		plan.Groups = append(plan.Groups, gp)
	}

	plan.Servers = serverPlans(in, plan.Groups, &plan)
	fillText(in, &plan, point)
	digestPoint := ""
	if point != nil {
		digestPoint = fmt.Sprintf("%d:%s", point.ID, point.Name)
	}
	plan.Digest = digestOf(req, digestPoint, plan.Groups)
	return plan, nil
}

func dedup(s []int) []int {
	var out []int
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

// pickGroup chooses the group of a database or table restore: the one named, the group of the point when it has one, else the only group that has a lineage.
func pickGroup(req Request, groups map[int]Group, point *Point) (int, error) {
	if req.GroupID != nil {
		if _, ok := groups[*req.GroupID]; !ok {
			return 0, &Refusal{CodeNoBackup, fmt.Sprintf("group %d has no backup in the repository", *req.GroupID)}
		}
		return *req.GroupID, nil
	}
	if len(groups) == 1 {
		for g := range groups {
			return g, nil
		}
	}
	return 0, &Invalid{"groupId", "the cluster has several groups: name the group that holds the " + req.Kind}
}

func nodeOf(point *Point, group int) (PointNode, bool) {
	if point == nil {
		return PointNode{}, false
	}
	for _, n := range point.Nodes {
		if n.GroupID == group {
			return n, true
		}
	}
	return PointNode{}, false
}

// planGroup chooses the backup of one group and proves its WAL.
func planGroup(ctx context.Context, in Inputs, g Group, point *Point) (GroupPlan, error) {
	gp := GroupPlan{GroupID: g.GroupID, SystemIdentifier: g.Lineage.SystemIdentifier}
	req := in.Request
	var rec repo.BackupRecord
	var err error
	segFor := func(r repo.BackupRecord) uint64 {
		if r.WALSegmentSize > 0 {
			return uint64(r.WALSegmentSize)
		}
		return 16 << 20
	}
	switch {
	case req.Target.Type == TargetRestorePoint:
		node, ok := nodeOf(point, g.GroupID)
		if !ok {
			return gp, &Refusal{CodeTargetNotAllowed, fmt.Sprintf("the restore point has no node of group %d", g.GroupID)}
		}
		pointLSN, err := repo.ParseLSN(node.RestoreLSN)
		if err != nil {
			return gp, &Refusal{CodeTargetNotAllowed, "the restore point holds an LSN that cannot be read: " + node.RestoreLSN}
		}
		path, err := timelinePath(ctx, in.Store, g.Lineage, node.Timeline)
		if err != nil {
			return gp, err
		}
		found := false
		for i := len(g.Backups) - 1; i >= 0; i-- {
			b := g.Backups[i]
			end, perr := repo.ParseLSN(b.EndLSN)
			if perr != nil || end > pointLSN {
				continue
			}
			if !onPath(path, b.Timeline, end) {
				continue
			}
			rec, found = b, true
			break
		}
		if !found {
			return gp, &Refusal{CodeNoBackup, fmt.Sprintf("group %d has no complete backup that ended before the restore point and lies on its timeline", g.GroupID)}
		}
		gp.Target = GroupTarget{Kind: "name", Value: point.Name, Timeline: node.Timeline}
		gp.RestoreLSN = node.RestoreLSN
		if err := proveRange(ctx, in.Store, g.Lineage, rec, path, node.Timeline, pointLSN, segFor(rec), &gp); err != nil {
			return gp, err
		}
	case req.Target.Type == TargetTime:
		t, _ := ParseTime(req.Target.Time)
		path, err := pathToNewest(ctx, in.Store, g.Lineage, g.Backups, segFor)
		if err != nil {
			return gp, err
		}
		found := false
		for i := len(g.Backups) - 1; i >= 0; i-- {
			if !g.Backups[i].FinishedAt.After(t) && backupOnPath(path, g.Backups[i]) {
				rec, found = g.Backups[i], true
				break
			}
		}
		if !found {
			return gp, &Refusal{CodeNoBackup, fmt.Sprintf("no backup of group %d ended before %s", g.GroupID, req.Target.Time)}
		}
		gp.Target = GroupTarget{Kind: "time", Value: req.Target.Time}
		if err := proveToEnd(ctx, in.Store, g.Lineage, rec, segFor(rec), &gp); err != nil {
			return gp, err
		}
		// A target later than the newest segment of the archive can never be reached: the recovery ends before it and the restore fails after its download (issue 72). The plan
		// refuses it, as the start does. A target inside the last segment is not known to be reachable either (the commit that it needs may be in WAL that was not archived yet): the
		// plan says so in a note.
		if !gp.LastArchivedAt.IsZero() && t.After(gp.LastArchivedAt.Add(targetTolerance)) {
			return gp, &Refusal{CodeTargetNotAllowed, fmt.Sprintf("the target time %s is later than the newest archived WAL of group %d (segment %s, archived at %s): the WAL after that is not archived yet, so the archive does not reach the target. The server archives a segment when it is full or after archive.timeoutSeconds; plan again after the next segment is archived, or switch the segment now (SELECT pg_switch_wal() on the primary of the group) and plan again", req.Target.Time, g.GroupID, gp.LastArchivedSegment, gp.LastArchivedAt.Format(time.RFC3339))}
		}
	default: // latest
		path, err := pathToNewest(ctx, in.Store, g.Lineage, g.Backups, segFor)
		if err != nil {
			return gp, err
		}
		found := false
		for i := len(g.Backups) - 1; i >= 0; i-- {
			if backupOnPath(path, g.Backups[i]) {
				rec, found = g.Backups[i], true
				break
			}
		}
		if !found {
			return gp, &Refusal{CodeNoBackup, fmt.Sprintf("no backup of group %d lies on the timeline that the archive ends on", g.GroupID)}
		}
		gp.Target = GroupTarget{Kind: "latest"}
		if err := proveToEnd(ctx, in.Store, g.Lineage, rec, segFor(rec), &gp); err != nil {
			return gp, err
		}
	}
	chain, err := chainOf(g.Backups, rec)
	if err != nil {
		return gp, err
	}
	for _, c := range chain {
		if in.EngineMajor > 0 && c.PGMajor > 0 && c.PGMajor != in.EngineMajor {
			return gp, &Refusal{CodeEngineMajorMismatch, fmt.Sprintf("the backup %s of group %d was made by PostgreSQL %d and the servers run PostgreSQL %d: a backup is restored by the major that made it, and there is no move between majors", c.Label, g.GroupID, c.PGMajor, in.EngineMajor)}
		}
	}
	var stored int64
	for _, c := range chain {
		gp.Backups = append(gp.Backups, c.Label)
		stored += c.StoredBytes
	}
	gp.RestoredBytes = rec.SizeBytes
	seg := int64(segFor(rec))
	walBytes := int64(gp.WALRange.Count) * seg
	gp.Bytes = stored + walBytes
	gp.EstimateInputs = Estimate{DownloadMegabytesPerSecond: in.ReadMBps, DownloadMeasured: in.ReadMBps > 0, ReplayMegabytesPerSecond: in.ReplayMBps, WALBytes: walBytes, ChainBytes: stored}
	secs := float64(walBytes) / (in.ReplayMBps * 1e6)
	if in.ReadMBps > 0 {
		secs += float64(gp.Bytes) / (in.ReadMBps * 1e6)
	}
	gp.EstimatedSeconds = int64(secs) + 1
	return gp, nil
}

// chainOf returns the chain of rec, the full backup first, from the backups of the group.
func chainOf(all []repo.BackupRecord, rec repo.BackupRecord) ([]repo.BackupRecord, error) {
	by := map[string]repo.BackupRecord{}
	for _, b := range all {
		by[b.Label] = b
	}
	var rev []repo.BackupRecord
	cur := rec
	for i := 0; i < len(all)+1; i++ {
		rev = append(rev, cur)
		if cur.ParentLabel == "" {
			break
		}
		p, ok := by[cur.ParentLabel]
		if !ok {
			return nil, &Refusal{CodeNoBackup, fmt.Sprintf("the backup %s needs %s, which is not complete in the repository", cur.Label, cur.ParentLabel)}
		}
		cur = p
	}
	if cur.ParentLabel != "" {
		return nil, &Refusal{CodeNoBackup, "the chain of the backup does not end in a full backup"}
	}
	out := make([]repo.BackupRecord, len(rev))
	for i, b := range rev {
		out[len(rev)-1-i] = b
	}
	return out, nil
}

// pathEntry is a stretch of one timeline: it ends at EndLSN (0 for the last one, which has no end).
type pathEntry struct {
	Timeline uint32
	EndLSN   uint64
}

// timelinePath reads the history file of the target timeline and returns the timelines from the first to the target, each with the LSN where it was left.
func timelinePath(ctx context.Context, st repo.Store, l repo.Lineage, target uint32) ([]pathEntry, error) {
	if target <= 1 {
		return []pathEntry{{Timeline: target}}, nil
	}
	w, err := repo.ParseWALName(fmt.Sprintf("%08X.history", target))
	if err != nil {
		return nil, err
	}
	var body []byte
	for _, ext := range repo.WALSuffixes {
		rc, _, gerr := st.Get(ctx, repo.ArchiveKey(l, w, ext))
		if errors.Is(gerr, repo.ErrNotExist) {
			continue
		}
		if gerr != nil {
			return nil, gerr
		}
		body, err = readMaybeGzip(rc, ext == ".gz")
		_ = rc.Close()
		if err != nil {
			return nil, err
		}
		break
	}
	if body == nil {
		return nil, &Refusal{CodeArchiveGap, fmt.Sprintf("the history file of timeline %d is not in the archive of group %d", target, l.GroupID)}
	}
	var out []pathEntry
	for _, line := range strings.Split(string(body), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || strings.HasPrefix(f[0], "#") {
			continue
		}
		tli, e1 := strconv.ParseUint(f[0], 10, 32)
		lsn, e2 := repo.ParseLSN(f[1])
		if e1 != nil || e2 != nil {
			return nil, fmt.Errorf("the history file of timeline %d has a line that cannot be read: %q", target, line)
		}
		out = append(out, pathEntry{Timeline: uint32(tli), EndLSN: lsn})
	}
	return append(out, pathEntry{Timeline: target}), nil
}

// pathToNewest returns the path of timelines to the newest timeline that the archive holds, which is where a recovery to a time or to the end of the archive ends up (the
// timeline of a recovery is the newest, which is what PostgreSQL follows when it is not told otherwise). It is nil when the archive holds no segment: the proof of the range then
// refuses with the hole. A history file that is missing makes the path unknown, and that is refused naming the file.
func pathToNewest(ctx context.Context, st repo.Store, l repo.Lineage, backups []repo.BackupRecord, segFor func(repo.BackupRecord) uint64) ([]pathEntry, error) {
	if len(backups) == 0 {
		return nil, nil
	}
	tls, err := repo.InspectArchive(ctx, st, l, segFor(backups[0]))
	if err != nil {
		return nil, err
	}
	var newest uint32
	for _, t := range tls {
		if t.Count > 0 && t.Timeline > newest {
			newest = t.Timeline
		}
	}
	if newest == 0 {
		return nil, nil
	}
	return timelinePath(ctx, st, l, newest)
}

// backupOnPath says that the backup ended on the path (a nil path is no proof to ask for).
func backupOnPath(path []pathEntry, b repo.BackupRecord) bool {
	if path == nil {
		return true
	}
	end, err := repo.ParseLSN(b.EndLSN)
	if err != nil {
		return false
	}
	return onPath(path, b.Timeline, end)
}

// onPath says whether a backup that ended at end on timeline tli is an ancestor of the target: its timeline is on the path and it ended before the path left it.
func onPath(path []pathEntry, tli uint32, end uint64) bool {
	for _, p := range path {
		if p.Timeline == tli {
			return p.EndLSN == 0 || end <= p.EndLSN
		}
	}
	return false
}

// proveRange checks that every segment from the start of the backup to the segment that holds target is in the archive, on the timeline that is in force there.
func proveRange(ctx context.Context, st repo.Store, l repo.Lineage, rec repo.BackupRecord, path []pathEntry, tli uint32, target uint64, seg uint64, gp *GroupPlan) error {
	start, err := repo.ParseLSN(rec.StartLSN)
	if err != nil {
		return err
	}
	first, last := start/seg, target/seg
	if last < first {
		last = first
	}
	for n := first; n <= last; n++ {
		name := segName(timelineAt(path, n, seg, last), n, seg)
		ok, err := repo.HasWAL(ctx, st, l, name)
		if err != nil {
			return err
		}
		if !ok {
			return &Refusal{CodeArchiveGap, fmt.Sprintf("group %d: the segment %s is not in the archive (the restore needs every segment from %s to the restore point on timeline %d)", l.GroupID, name, segName(path[0].Timeline, first, seg), tli)}
		}
		if n == first {
			gp.WALRange.First = name
		}
		gp.WALRange.Last = name
		gp.WALRange.Count++
	}
	gp.ArchiveComplete = true
	return nil
}

// timelineAt is the timeline of segment n: the last stretch of the path that starts at or before the end of the segment; the segment of the target is on the target.
func timelineAt(path []pathEntry, n, seg, last uint64) uint32 {
	if n == last {
		return path[len(path)-1].Timeline
	}
	segEnd := (n + 1) * seg
	for _, p := range path {
		if p.EndLSN == 0 || segEnd <= p.EndLSN {
			return p.Timeline
		}
	}
	return path[len(path)-1].Timeline
}

func segName(tli uint32, n, seg uint64) string {
	return repo.SegmentName(tli, n*seg, seg)
}

// proveToEnd checks that the archive of the lineage has no hole from the start of the backup to its newest segment, which is where a time or the end of the archive is
// looked for.
func proveToEnd(ctx context.Context, st repo.Store, l repo.Lineage, rec repo.BackupRecord, seg uint64, gp *GroupPlan) error {
	tls, err := repo.InspectArchive(ctx, st, l, seg)
	if err != nil {
		return err
	}
	start, err := repo.ParseLSN(rec.StartLSN)
	if err != nil {
		return err
	}
	startNo := start / seg
	var newest repo.TimelineState
	have := false
	for _, t := range tls {
		if t.Timeline < rec.Timeline {
			continue
		}
		for _, gname := range t.Gaps {
			w, err := repo.ParseWALName(gname)
			if err != nil {
				return err
			}
			if t.Timeline > rec.Timeline || repo.SegmentNumber(w, seg) >= startNo {
				return &Refusal{CodeArchiveGap, fmt.Sprintf("group %d: the segment %s is missing from the archive", l.GroupID, gname)}
			}
		}
		if t.Count > 0 {
			newest, have = t, true
			gp.WALRange.Count += t.Count
		}
	}
	if !have {
		return &Refusal{CodeArchiveGap, fmt.Sprintf("group %d: the archive holds no WAL from the backup on", l.GroupID)}
	}
	// the backup's own WAL must be there as well
	need, err := repo.RequiredSegments(rec.WALRanges, seg)
	if err != nil {
		return err
	}
	for _, name := range need {
		ok, err := repo.HasWAL(ctx, st, l, name)
		if err != nil {
			return err
		}
		if !ok {
			return &Refusal{CodeArchiveGap, fmt.Sprintf("group %d: the segment %s that the backup needs is not in the archive", l.GroupID, name)}
		}
	}
	gp.WALRange.First = segName(rec.Timeline, startNo, seg)
	gp.WALRange.Last = newest.Last
	gp.LastArchivedSegment = newest.Last
	gp.LastArchivedAt = archivedAt(ctx, st, l, newest.Last)
	gp.ArchiveComplete = true
	return nil
}

// archivedAt is the time the store gives the object of a segment (zero when it cannot be read: the confirmation then names the segment only).
func archivedAt(ctx context.Context, st repo.Store, l repo.Lineage, segment string) time.Time {
	objs, err := st.List(ctx, repo.ArchivePrefix(l))
	if err != nil {
		return time.Time{}
	}
	for _, o := range objs {
		name := strings.TrimSuffix(o.Key[strings.LastIndex(o.Key, "/")+1:], ".gz")
		if name == segment {
			return o.Modified.UTC().Truncate(time.Second)
		}
	}
	return time.Time{}
}

func readMaybeGzip(rc io.Reader, gz bool) ([]byte, error) {
	if gz {
		return readGzip(rc)
	}
	return io.ReadAll(io.LimitReader(rc, 1<<20))
}

// serverPlans applies the disk formula (design 13.1: need = D + C + W + O) to each server.
func serverPlans(in Inputs, groups []GroupPlan, plan *Plan) []ServerPlan {
	by := map[int]GroupPlan{}
	for _, g := range groups {
		by[g.GroupID] = g
	}
	var out []ServerPlan
	for _, s := range in.Servers {
		sp := ServerPlan{ServerID: s.ID, DiskFreeBytes: s.FreeBytes, MemoryMegabytes: s.MemoryMegabytes, Terms: map[string]int64{"D": 0, "C": 0, "W": 0, "O": 0}}
		for _, gid := range s.Groups {
			g, ok := by[gid]
			if !ok {
				continue
			}
			sp.Terms["D"] += g.RestoredBytes
			sp.Terms["C"] += g.EstimateInputs.ChainBytes
			sp.Terms["W"] += in.WALAllowanceBytes
		}
		sp.DiskNeededBytes = sp.Terms["D"] + sp.Terms["C"] + sp.Terms["W"] + sp.Terms["O"]
		if s.FreeBytes >= 0 && sp.DiskNeededBytes > 0 {
			reserve := s.ReservePercent
			if reserve == 0 {
				reserve = in.ReservePercent
			}
			if reserve == 0 {
				reserve = 10
			}
			// free space must cover the need and leave the reserve of the file system
			if s.FreeBytes-sp.DiskNeededBytes < s.FreeBytes*int64(reserve)/100 {
				plan.Refusals = append(plan.Refusals, PlanRefusal{CodeScratchNoRoom, fmt.Sprintf("server %s has %d bytes free and the restore needs %d (restored size %d, downloaded chain %d, WAL %d) and must leave %d%% free", s.ID, s.FreeBytes, sp.DiskNeededBytes, sp.Terms["D"], sp.Terms["C"], sp.Terms["W"], reserve)})
			}
		}
		out = append(out, sp)
	}
	return out
}

// fillText fills what the restore loses and what the person must confirm.
func fillText(in Inputs, plan *Plan, point *Point) {
	req := in.Request
	plan.Rewinds.LedgerChains = []string{}
	if req.Target.Type == TargetTime {
		for _, g := range plan.Groups {
			if !g.LastArchivedAt.IsZero() {
				plan.Notes = append(plan.Notes, fmt.Sprintf("group %d: the archive holds WAL up to segment %s, archived at %s; the restore ends at the target time only if a commit at or after it is in that WAL (on a quiet server the last commits may still be in WAL that was not archived yet: archive.timeoutSeconds sets how long that can last)", g.GroupID, g.LastArchivedSegment, g.LastArchivedAt.Format(time.RFC3339)))
			}
		}
	}
	switch req.Kind {
	case KindCluster:
		plan.Reissues.Sequences = true
		plan.Rewinds.LedgerChains = []string{"every ledger chain goes back to the restore point: the publisher refuses to sign until an administrator accepts the restore"}
		plan.Loses.HoursAfterPoint = in.Now.Sub(point.TakenAt).Hours()
		plan.Loses.Text = fmt.Sprintf("everything committed on any group after the restore point %q, %.1f hours ago", point.Name, plan.Loses.HoursAfterPoint)
		plan.Confirmations = []string{"confirm: the word restore", "restorePoint: the name of the restore point", "planDigest", "acknowledgeDataLoss", "acknowledgeDowntime", "acknowledgeLedger", "acknowledgeSequences", "acknowledgeStandbys"}
		if in.Upgrade != nil {
			u := *in.Upgrade
			plan.Upgrade = &u
			plan.Confirmations = append(plan.Confirmations, "confirm.upgrade: the id of the unfinished upgrade ("+u.Name+")")
			plan.Notes = append(plan.Notes, "an upgrade of the cluster is unfinished (id "+u.Name+", state "+u.State+"): the restore ends it and the state of the cluster is none afterwards; servers that already run newer binaries than the data migrate the system database at the start, and the extensions are updated by the usual path")
		}
	case KindInstance:
		plan.Rewinds.LedgerChains = []string{"the ledger chains of the group"}
		plan.Loses.Text = "everything after the last archived segment of the group is lost, and a distributed transaction that touched this group and another may now be partly there"
		plan.Confirmations = []string{"confirm: the word restore", "groupId", "lastArchivedTime", "planDigest", "acknowledgeDataLoss"}
	default:
		plan.Loses.Text = "nothing: the object is restored under a new name and nothing that exists is changed"
		plan.Notes = append(plan.Notes, "the restore starts a scratch instance from the backup, reads the object from it and loads it into the live cluster under the new name; it never overwrites an object")
		plan.NotRestored = []string{"owners and grants", "functions, procedures and triggers", "sequences and the defaults that use them (a column that took its value from a sequence is a plain column)", "foreign keys", "policies and comments", "views, materialized views and extensions"}
		plan.Notes = append(plan.Notes, "a table that was a ledger table is restored as an ordinary table: not a ledger (no chain, no capture, no registry entry)")
		plan.Confirmations = []string{"planDigest"}
	}
	if req.Target.Type == TargetRestorePoint && point != nil && req.Kind != KindCluster {
		plan.Loses.HoursAfterPoint = in.Now.Sub(point.TakenAt).Hours()
	}
}

// targetTolerance is how far a target time may lie after the time the store lists the newest archived segment at and still be planned: the clock of the store and the clock of
// the servers differ a little, and a segment that was archived a moment ago may not be listed yet (review of 0.4.1, M2).
const targetTolerance = 5 * time.Second
