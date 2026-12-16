// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package mcpserver

import (
	"fmt"
	"path"
	"strings"
	"sync"
	"time"
	"unicode"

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
	// ConfirmDestructive: the calls that destroy data or access, or that change who may do what (Destructive).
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

func matchAny(list []string, id string) bool {
	for _, pat := range list {
		if ok, _ := path.Match(pat, id); ok {
			return true
		}
	}
	return false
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

// destructiveVerbs are the first words of the operation ids that destroy data, end access or end a run.
var destructiveVerbs = []string{
	"abandon", "delete", "detach", "discard", "drain", "drop", "expire", "failover", "finish", "cutover",
	"kill", "unkill", "leave", "rekey", "remove", "restart", "retire", "revert", "revoke", "rollback", "stop", "undistribute",
}

// destructiveOps are the other operations that destroy data, change who may do what, or change what the cluster trusts or runs.
var destructiveOps = map[string]bool{
	// Data is replaced or rewritten.
	"startRestore": true, "takeOverRestore": true, "cleanupRestore": true, "importDatabase": true, "importTable": true,
	"applyCdcTruncate": true, "resnapshotCdcMirror": true, "alterTableDistribution": true, "moveWalDirectory": true,
	"executeQuery": true, // SQL of the agent's choice, run as the signed-in role
	// Who may do what.
	"setRoleClusterRoles": true, "setRoleMemberships": true, "createGrant": true, "applyGrantTemplate": true,
	"updateRole": true, "createRole": true, "replaceNetworkAccess": true,
	// What the cluster trusts or runs.
	"addUpgradeKey": true, "startUpgrade": true, "declareUpgradeConsistent": true, "setPreloadLibraries": true,
	"setCaEscrow": true, "rotateCaEscrow": true, "setAtomicVisibility": true, "updateClusterSettings": true,
	"applyConfigChange": true, "restorePreferredPrimaries": true, "restoreUpgradePrimaries": true,
	"releaseCdcMirrorTables": true, "upgradeLedgerExtension": true,
}

// Destructive reports whether an operation destroys data or access, or changes who may do what or what the
// cluster trusts: such a call needs a confirmation unless the scope is none.
func Destructive(op contract.Operation) bool {
	if !op.Mutating() {
		return false
	}
	if op.Method == "DELETE" || destructiveOps[op.ID] {
		return true
	}
	return hasVerb(op.ID, destructiveVerbs)
}

// hasVerb reports whether the first word of a camelCase id is one of the verbs.
func hasVerb(id string, verbs []string) bool {
	end := strings.IndexFunc(id, unicode.IsUpper)
	if end < 0 {
		end = len(id)
	}
	first := id[:end]
	for _, v := range verbs {
		if first == v {
			return true
		}
	}
	return false
}

// needsConfirmation reports whether a call of the operation needs a confirmation under the scope.
func needsConfirmation(scope ConfirmScope, op contract.Operation) bool {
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
