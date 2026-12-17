// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package mcpserver

import (
	"fmt"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/mcpcatalog"
)

// Access is the most the MCP server lets an agent do, below what the role of the sign-in allows.
type Access string

// The access levels.
const (
	// AccessRead: only operations that read (GET).
	AccessRead Access = "read"
	// AccessOperate: also the operations that change state and need at most kingres_ops.
	AccessOperate Access = "operate"
	// AccessAdmin: every operation the role of the sign-in may call.
	AccessAdmin Access = "admin"
)

// ParseAccess reads an access level.
func ParseAccess(s string) (Access, error) {
	switch Access(s) {
	case AccessRead, AccessOperate, AccessAdmin:
		return Access(s), nil
	}
	return "", fmt.Errorf("the access level %q is not read, operate or admin", s)
}

// ConfirmScope says which calls need a confirmation.
type ConfirmScope string

// The confirmation scopes.
const (
	// ConfirmDestructive: every call that changes state, but the few that only check, preview, pause or add a copy (Destructive).
	ConfirmDestructive ConfirmScope = "destructive"
	// ConfirmWrites: every call that changes state.
	ConfirmWrites ConfirmScope = "writes"
	// ConfirmNone: no call (the client's own approval of tool calls is the only question).
	ConfirmNone ConfirmScope = "none"
)

// ParseConfirm reads a confirmation scope.
func ParseConfirm(s string) (ConfirmScope, error) {
	switch ConfirmScope(s) {
	case ConfirmDestructive, ConfirmWrites, ConfirmNone:
		return ConfirmScope(s), nil
	}
	return "", fmt.Errorf("the confirmation scope %q is not destructive, writes or none", s)
}

// Policy is what the operator who starts the MCP server decides.
type Policy struct {
	Access  Access
	Confirm ConfirmScope
	// RequireHuman refuses a call that needs a confirmation when the client cannot ask the person (no elicitation):
	// the one-time token, which the agent itself sends back, is then not accepted.
	RequireHuman bool
	// Allow, when not empty, lists the only operations offered (operation ids or path.Match patterns such as "list*").
	Allow []string
	// Deny lists operations never offered (ids or patterns); it wins over Allow.
	Deny []string
	// SecretDir is the directory whose files the agent may name with {"$secret": "NAME"}; empty means none.
	SecretDir string
	// AllowInlineSecrets accepts a writeOnly member written in the arguments (off: the agent must name a secret file).
	AllowInlineSecrets bool
	// CallsPerMinute limits the REST calls of the agent; 0 means 60.
	CallsPerMinute int
	// MaxAnswerBytes cuts the text of an answer; 0 means 256 KiB.
	MaxAnswerBytes int
}

func (p Policy) callsPerMinute() int {
	if p.CallsPerMinute <= 0 {
		return 60
	}
	return p.CallsPerMinute
}

func (p Policy) maxAnswer() int {
	if p.MaxAnswerBytes <= 0 {
		return 256 << 10
	}
	return p.MaxAnswerBytes
}

// Validate checks the patterns of the lists.
func (p Policy) Validate() error {
	if _, err := ParseAccess(string(p.Access)); err != nil {
		return err
	}
	if _, err := ParseConfirm(string(p.Confirm)); err != nil {
		return err
	}
	for _, l := range [][]string{p.Allow, p.Deny} {
		for _, pat := range l {
			if _, err := path.Match(pat, ""); err != nil || pat == "" {
				return fmt.Errorf("%q is not an operation id or a pattern", pat)
			}
		}
	}
	return nil
}

// matchAny reports whether the id matches a pattern of the list; the match ignores the case, so that --deny 'Delete*'
// protects as much as --deny 'delete*'.
func matchAny(list []string, id string) bool {
	id = strings.ToLower(id)
	for _, pat := range list {
		if ok, _ := path.Match(strings.ToLower(pat), id); ok {
			return true
		}
	}
	return false
}

// UnmatchedPatterns returns the patterns of --allow and --deny that match no operation of the contract: they protect
// nothing (a misspelt --deny leaves the operation open), so the operator is told.
func (p Policy) UnmatchedPatterns() []string {
	var out []string
	for _, l := range [][]string{p.Allow, p.Deny} {
		for _, pat := range l {
			hit := false
			for _, op := range contract.Operations() {
				if matchAny([]string{pat}, op.ID) {
					hit = true
					break
				}
			}
			if !hit {
				out = append(out, pat)
			}
		}
	}
	return out
}

// roleRank orders the cluster roles as internal/auth does (a test keeps the two equal).
var roleRank = map[string]int{"none": 0, "kingres_stats": 1, "kingres_readonly": 2, "kingres_ops": 3, "kingres_admin": 4}

// roleAllows reports whether a member of the roles have may call an operation that requires the role need.
// An unknown required role is never satisfied.
func roleAllows(have []string, need string) bool {
	n, ok := roleRank[need]
	if !ok {
		return false
	}
	if n == 0 {
		return true
	}
	for _, r := range have {
		if rr, ok := roleRank[r]; ok && rr > 0 && rr >= n {
			return true
		}
	}
	return false
}

// excluded returns why an operation is never offered to an agent, or "".
func excluded(op contract.Operation, d *mcpcatalog.Operation) string {
	switch {
	case op.Tag == contract.TagSetup:
		return "first-run setup of a server: it is done once, with the setup token, in the setup wizard"
	case op.ID == "login" || op.ID == "logout":
		return "the MCP server works with the sign-in of its kingres-cli profile; it never signs in or out"
	case op.Streams != "":
		return "moves a file as a stream; use kingres-cli, which checks and resumes the transfer"
	case d == nil:
		return "the catalog of this build does not describe it"
	case !d.JSONBody():
		return "takes a file, not JSON; use kingres-cli"
	case !d.JSONAnswer():
		return "answers a file, not JSON; use kingres-cli"
	}
	return ""
}

// safeOps is the explicit list of the operations that change state (or are POST reads) and need no confirmation.
// Nothing else is on it: an operation that is not named here, including any operation a later contract adds, is
// confirmed until someone judges it safe and adds its id. Each one on the list
//   - connects to nothing outside the cluster (no GitHub, no source or target of a mirror or a transfer, no backup
//     repository, no anchor or publication target) and shows the address or the data of the cluster to no third party,
//   - pauses nothing (a pause stops replication, a transfer, an upgrade or warming) and silences nothing (an alert),
//   - destroys nothing and trusts nothing new: it plans, previews or checks inside the cluster, makes a proof, or adds a
//     copy, a run or a record that can be taken away again.
//
// TestSafeListIsOnlyHarmless keeps this so, and refuses a name the contract does not have.
var safeOps = map[string]bool{
	// plans, previews and checks that read the cluster only
	"calculateMemory": true, "checkPreloadLibraries": true, "computeMemoryAdvice": true, "getUpgradePreflight": true,
	"planDatabaseExtensionSwitch": true, "planPartitionPolicy": true, "planPreloadLibraries": true,
	"previewBucketSplit": true, "previewConfigChange": true, "previewRebalancePlan": true, "previewTableChange": true,
	"previewWarmPolicy": true, "refreshHostReport": true, "refreshWarmupReport": true, "validateDatabaseArchive": true,
	// the checks of the first-run setup: the MCP server never offers them (tag Setup), but the raw call of kingres-cli
	// (api call) uses this rule too, and they read the token or the memory of this server only
	"checkSetupMemory": true, "checkSetupToken": true,
	// proofs, bundles, verification runs and warming runs that only read or add a record
	"createInclusionProof": true, "createLedgerBundle": true, "startLedgerVerification": true, "startWarmupRun": true,
	"resumeWarmupRun": true,
	// a new copy or a new empty resource
	"createDatabase": true, "createDatabaseSnapshot": true, "createRestorePoint": true, "createServerGroup": true,
	"createTableSnapshot": true, "startBackupRun": true,
}

// alwaysConfirm lists the operations that are confirmed under every scope, --confirm none included: executeQuery runs
// any SQL the signed-in role may run (INSERT, UPDATE, DELETE, DDL, COPY ... PROGRAM for a superuser), so it is a change
// whatever its statement looks like.
var alwaysConfirm = map[string]bool{"executeQuery": true}

// adminOnlyAtOperate lists the operations that --access operate does not offer although the cluster role they need is
// below kingres_admin: executeQuery needs kingres_readonly, but what it can do is what PostgreSQL lets the role do.
var adminOnlyAtOperate = map[string]bool{"executeQuery": true}

// Destructive reports whether a call needs the agreement of the person under --confirm destructive: every call that
// changes state (every method but GET and HEAD), except the operations named in safeOps. The list is of the safe ones
// and not of the dangerous ones, so that an operation a later contract adds is confirmed until someone decides it is
// safe.
func Destructive(op contract.Operation) bool {
	if !op.Mutating() {
		return false
	}
	if op.Method == "DELETE" {
		return true
	}
	return !safeOps[op.ID]
}

// needsConfirmation reports whether a call of the operation needs a confirmation under the scope.
func needsConfirmation(scope ConfirmScope, op contract.Operation) bool {
	if alwaysConfirm[op.ID] && op.Mutating() {
		return true
	}
	switch scope {
	case ConfirmWrites:
		return op.Mutating()
	case ConfirmDestructive:
		return Destructive(op)
	}
	return false
}

// accessAllows reports whether the access level lets the operation through, and why not.
func accessAllows(a Access, op contract.Operation) (bool, string) {
	switch a {
	case AccessAdmin:
		return true, ""
	case AccessOperate:
		if op.Mutating() && roleRank[op.Role] > roleRank["kingres_ops"] {
			return false, "changes state and needs kingres_admin; the MCP server was started with --access operate"
		}
		if adminOnlyAtOperate[op.ID] {
			return false, "runs any SQL the signed-in role may run, writes and DDL included; the MCP server was started with --access operate, which offers it only with --access admin"
		}
		return true, ""
	default:
		if op.Mutating() {
			return false, "changes state; the MCP server was started with --access read"
		}
		return true, ""
	}
}

// rateLimiter allows n calls in any minute.
type rateLimiter struct {
	mu    sync.Mutex
	n     int
	times []time.Time
	now   func() time.Time
}

func (r *rateLimiter) allow() (bool, time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	cut := now.Add(-time.Minute)
	i := 0
	for i < len(r.times) && !r.times[i].After(cut) {
		i++
	}
	r.times = r.times[i:]
	if len(r.times) >= r.n {
		return false, r.times[0].Add(time.Minute).Sub(now)
	}
	r.times = append(r.times, now)
	return true, 0
}
