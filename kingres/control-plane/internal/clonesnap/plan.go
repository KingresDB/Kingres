// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clonesnap

import (
	"fmt"
	"sort"
	"time"
)

// The plan of a clone (design sections 16.3 and 17.2, schema ClonePlan): what the leader tells before anything is closed. BuildPlan is a pure function of the storage
// reports of the servers and the settings, so that every refusal of the plan is a row of a table test.

// The modes of a clone.
const (
	ModeData      = "data"
	ModeStructure = "structure"
)

// Codes of the refusals and warnings that the plan itself makes (the problem codes of 17.3, and the codes of the warnings of section 7).
const (
	CodeSharedBlocksNeeded = "shared_blocks_required"
	CodeServerUnreachable  = "server_unreachable"
	CodeTablespaceInUse    = "tablespace_in_use"
	CodeUnprocessable      = "unprocessable"
	CodeServersMixed       = "servers_mixed_versions"
	CodeDatabaseClosed     = "database_closed"
	WarnForcedClone        = "forcedCloneCopies"
	WarnNoCloneInBuild     = "noCloneInBuild"
	WarnEstimateAssumed    = "estimateAssumed"
	WarnStandbyReplays     = "standbyReplaysTheCopy"
)

// Note is a warning or a refusal of a plan: Code is a code of 17.3 for a refusal and one of the Warn constants for a warning.
type Note struct {
	Code       string `json:"code"`
	Detail     string `json:"detail"`
	ServerID   string `json:"serverId,omitempty"`
	InstanceID int32  `json:"instanceId,omitempty"`
}

// PlanInstance is one instance in the plan: what the server reported, the strategy chosen, the space before and after the worst case, and the estimate.
type PlanInstance struct {
	InstanceID                 int32      `json:"instanceId"`
	GroupID                    int32      `json:"groupId"`
	Role                       string     `json:"role"`
	DeviceID                   string     `json:"deviceId"`
	FsType                     string     `json:"fsType"`
	DatabaseBytes              int64      `json:"databaseBytes"`
	DataDirTotalBytes          int64      `json:"dataDirTotalBytes"`
	BlocksShare                Share      `json:"blocksShare"`
	ProbedAt                   *time.Time `json:"probedAt"`
	Strategy                   string     `json:"strategy"`
	Method                     string     `json:"method"`
	Why                        string     `json:"why"`
	FileCopyMethodEffective    string     `json:"fileCopyMethodEffective"`
	ReplayLagBytes             int64      `json:"replayLagBytes"`
	FreeBytesBefore            int64      `json:"freeBytesBefore"`
	FreeBytesAfterWorstCase    int64      `json:"freeBytesAfterWorstCase"`
	WalFreeBytesAfterWorstCase int64      `json:"walFreeBytesAfterWorstCase"`
	EstimatedSeconds           int64      `json:"estimatedSeconds"`
	EstimateBasis              string     `json:"estimateBasis"`
}

// PlanServer is the instances of one server.
type PlanServer struct {
	ServerID  string         `json:"serverId"`
	Instances []PlanInstance `json:"instances"`
}

// Plan is the answer of getDatabaseClonePlan.
type Plan struct {
	Mode      string       `json:"mode"`
	Source    string       `json:"source"`
	From      *string      `json:"from"`
	Servers   []PlanServer `json:"servers"`
	Closure   ClosurePlan  `json:"closure"`
	Carries   []string     `json:"carries"`
	LeavesOut []string     `json:"leavesOut"`
	Warnings  []Note       `json:"warnings"`
	Refusals  []Note       `json:"refusals"`
}

// PlanInput is everything BuildPlan needs.
type PlanInput struct {
	Mode   string
	Source string
	// From is the id of the snapshot the clone is made from; empty for a clone of the live database.
	From     string
	Settings Clone
	// Requested is the strategy of the request ("", "auto", "fileCopy" or "walLog").
	Requested string
	Reports   []InstanceStorage
	// Unreachable are the servers that did not answer the storage report: each is a refusal (16.1), never a skip.
	Unreachable []string
	// Mixed are the servers that do not know the internal call of the report (an earlier version of KingresDB): each is a refusal that names it (rule 14).
	Mixed []string
	// ClosedByTask is the task that holds a closure of the source (0: the source is open); a clone of a closed database is refused (409 database_closed).
	ClosedByTask int64
}

// What a clone carries and what it leaves out (section 7, in the words of the plan).
var (
	planCarries = []string{
		"tables, rows, indexes, sequences, views, functions, triggers, policies, types, comments and the grants inside the database, as they were at the closure",
		"the catalog of the sharding extension, checked against the source at the closure",
		"the owner, the grants on the database, its connection limit, its comment and its settings (each can be turned off in the request)",
		"the definitions of the publications, without a slot and without a subscription",
		"the policies of time partitioning, switched off",
	}
	planLeavesOut = []string{
		"the cluster secret of the sharding extension: the clone gets a new one",
		"the table snapshots of the source (the schema kingres_snapshot is dropped in the clone)",
		"logical replication slots, subscriptions and replication origins",
		"the security label of the database and its statistics",
		"the ledger: a database with the ledger extension is refused",
	}
)

// BuildPlan makes the plan: the strategy of each instance (16.2), the space check (rule 7), the estimate of the closed time and of the replay of each standby (8.5), the
// shared blocks that the settings require, the tablespace and the size limit of a structure-only clone. Every refusal is in the plan at once (the clone cannot start
// while one is there).
func BuildPlan(p PlanInput) Plan {
	reports := append([]InstanceStorage(nil), p.Reports...)
	sort.SliceStable(reports, func(a, b int) bool {
		if reports[a].ServerID != reports[b].ServerID {
			return reports[a].ServerID < reports[b].ServerID
		}
		return reports[a].InstanceID < reports[b].InstanceID
	})
	plan := Plan{Mode: p.Mode, Source: p.Source, Servers: []PlanServer{}, Carries: planCarries, LeavesOut: planLeavesOut, Warnings: []Note{}, Refusals: []Note{}}
	if p.From != "" {
		from := p.From
		plan.From = &from
	}
	choices := make([]Choice, len(reports))
	for k, i := range reports {
		choices[k] = ChooseStrategy(i, p.Settings, p.Requested)
	}
	lines, spaceRefusals := SpaceCheck(reports, choices, p.Settings)
	// The source is closed for the copy unless the clone is made from a snapshot, which nobody uses (12.5).
	closure, closureRefusals := PlanClosure(reports, choices, p.Settings, p.From == "")
	if closure.EstimateBasis == nil {
		closure.EstimateBasis = []string{}
	}
	plan.Closure = closure

	var refusals []Refusal
	refusals = append(refusals, spaceRefusals...)
	refusals = append(refusals, closureRefusals...)
	for _, s := range p.Unreachable {
		refusals = append(refusals, Refusal{Code: CodeServerUnreachable, ServerID: s,
			Detail: fmt.Sprintf("server %s could not be asked for its storage report: a server that cannot be asked is a refusal, not a skip", s)})
	}
	for _, s := range p.Mixed {
		refusals = append(refusals, Refusal{Code: CodeServersMixed, ServerID: s,
			Detail: fmt.Sprintf("server %s does not know the calls of clone and snapshot (it runs an earlier version of KingresDB): finish the upgrade of every server first", s)})
	}
	if p.ClosedByTask > 0 {
		refusals = append(refusals, Refusal{Code: CodeDatabaseClosed,
			Detail: fmt.Sprintf("the database is closed by task %d: wait for it, or reopen the database if that task has ended", p.ClosedByTask)})
	}
	var largest int64
	for k, i := range reports {
		c := choices[k]
		sec, basis := CopySeconds(i, c)
		pi := PlanInstance{InstanceID: i.InstanceID, GroupID: i.GroupID, Role: i.Role, DeviceID: i.DeviceID, FsType: i.FsType, DatabaseBytes: i.DatabaseBytes, DataDirTotalBytes: i.DataDirTotalBytes,
			BlocksShare: i.BlocksShare, ProbedAt: i.ProbedAt, Strategy: c.Strategy, Method: c.Method, Why: c.Why, FileCopyMethodEffective: i.FileCopyMethodEffective,
			ReplayLagBytes: i.ReplayLagBytes, FreeBytesBefore: lines[k].FreeBytesBefore, FreeBytesAfterWorstCase: lines[k].FreeBytesAfterWorstCase,
			WalFreeBytesAfterWorstCase: lines[k].WalFreeBytesAfterWorstCase, EstimatedSeconds: sec, EstimateBasis: basis}
		if i.Role == RoleStandby {
			t, r := ReplayCheck(i, c, p.Settings)
			pi.EstimatedSeconds = t
			if r != nil {
				refusals = append(refusals, *r)
			}
		}
		if i.Role == RolePrimary && i.DatabaseBytes > largest {
			largest = i.DatabaseBytes
		}
		if basis == BasisAssumed && i.Role == RolePrimary {
			plan.Warnings = append(plan.Warnings, Note{Code: WarnEstimateAssumed, ServerID: i.ServerID, InstanceID: i.InstanceID,
				Detail: fmt.Sprintf("the copy speed of server %s (instance %d) was not measured: the estimate assumes %d MiB per second", i.ServerID, i.InstanceID, AssumedBytesPerSecond>>20)})
		}
		if c.Warning != "" {
			code := WarnForcedClone
			if !i.FileCopyMethodHasClone {
				code = WarnNoCloneInBuild
			}
			plan.Warnings = append(plan.Warnings, Note{Code: code, ServerID: i.ServerID, InstanceID: i.InstanceID, Detail: c.Warning})
		}
		if i.Role == RoleStandby && !c.Shares(i) {
			plan.Warnings = append(plan.Warnings, Note{Code: WarnStandbyReplays, ServerID: i.ServerID, InstanceID: i.InstanceID,
				Detail: fmt.Sprintf("the standby of server %s (instance %d) replays the copy after the primary has finished; a failover waits for it", i.ServerID, i.InstanceID)})
		}
		if p.Settings.RequireSharedBlocks && !c.Shares(i) {
			refusals = append(refusals, Refusal{Code: CodeSharedBlocksNeeded, ServerID: i.ServerID, Instance: i.InstanceID,
				Detail: fmt.Sprintf("clone.requireSharedBlocks is on and the copy on server %s (instance %d) would not share blocks", i.ServerID, i.InstanceID)})
		}
		if i.TablespaceInUse {
			refusals = append(refusals, Refusal{Code: CodeTablespaceInUse, ServerID: i.ServerID, Instance: i.InstanceID,
				Detail: fmt.Sprintf("the database has objects in a tablespace other than its default on server %s (instance %d); a clone would copy the tablespace's files too", i.ServerID, i.InstanceID)})
		}
		if n := len(plan.Servers); n > 0 && plan.Servers[n-1].ServerID == i.ServerID {
			plan.Servers[n-1].Instances = append(plan.Servers[n-1].Instances, pi)
		} else {
			plan.Servers = append(plan.Servers, PlanServer{ServerID: i.ServerID, Instances: []PlanInstance{pi}})
		}
	}
	// The limit is for the copy that closes the live database; a clone from a snapshot closes nothing, and is the way to make a structure of a database above the limit (12.5).
	if p.Mode == ModeStructure && p.From == "" && largest > p.Settings.TemplateMaxBytes {
		refusals = append(refusals, Refusal{Code: CodeUnprocessable,
			Detail: fmt.Sprintf("a structure-only clone copies the data first and then empties it: the source is %d bytes, more than clone.templateMaxBytes (%d); clone from a snapshot instead", largest, p.Settings.TemplateMaxBytes)})
	}
	sort.SliceStable(refusals, func(a, b int) bool {
		x, y := refusals[a], refusals[b]
		if x.Code != y.Code {
			return x.Code < y.Code
		}
		if x.ServerID != y.ServerID {
			return x.ServerID < y.ServerID
		}
		return x.Instance < y.Instance
	})
	for _, r := range refusals {
		plan.Refusals = append(plan.Refusals, Note{Code: r.Code, Detail: r.Detail, ServerID: r.ServerID, InstanceID: r.Instance})
	}
	return plan
}
