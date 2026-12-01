// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clonesnap

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// The closure of a database (design sections 8 and 9): the stamp that PostgreSQL itself keeps of a closure, the closed set of operations of the internal call
// POST /clone/step, the fingerprint that tells whether the topology changed, and the decision that the copy may start. Everything here is pure, so that each rule of
// the closure is a row of a table test; the statements are in internal/ops.

// StampPrefix starts the comment that a closure puts on the database (rule 2): kingres-closure:<task id>:<nonce>:<original connection limit>.
const StampPrefix = "kingres-closure:"

// Stamp is what the comment of a closed database says.
type Stamp struct {
	Task      int64
	Nonce     string
	OrigLimit int
}

var nonceRE = regexp.MustCompile(`^[0-9a-f]{12}$`)

// FormatStamp is the comment of a closure.
func FormatStamp(s Stamp) string {
	return StampPrefix + strconv.FormatInt(s.Task, 10) + ":" + s.Nonce + ":" + strconv.Itoa(s.OrigLimit)
}

// ParseStamp reads a comment; ok is false for any comment that is not exactly a stamp (a database that an administrator closed by hand carries none, and is never
// touched, 9.2).
func ParseStamp(comment string) (Stamp, bool) {
	rest, found := strings.CutPrefix(comment, StampPrefix)
	if !found {
		return Stamp{}, false
	}
	parts := strings.Split(rest, ":")
	if len(parts) != 3 || !nonceRE.MatchString(parts[1]) {
		return Stamp{}, false
	}
	task, err1 := strconv.ParseInt(parts[0], 10, 64)
	lim, err2 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || task < 1 || lim < -1 || strconv.FormatInt(task, 10) != parts[0] || strconv.Itoa(lim) != parts[2] {
		return Stamp{}, false
	}
	return Stamp{Task: task, Nonce: parts[1], OrigLimit: lim}, true
}

// The internal call of the quiet state of a database (design section 18): one operation on one named instance of the server that runs it.
const CallCloneStep = "POST /clone/step"

// The kinds of CallCloneStep that exist in the closure engine (the other kinds of section 18 come with the steps that use them). A kind is a closed set with
// structured parameters; nothing takes a path, a program name or SQL text.
const (
	// StepInspect reads the original state, the sessions, the prepared transactions and the size of the database. Read only.
	StepInspect = "inspect"
	// StepStamps lists the databases of the instance that carry a closure stamp. Read only.
	StepStamps = "stamps"
	// StepDoor stamps the database, sets its connection limit to 0 and ends the sessions of every role but the service role (phase A).
	StepDoor = "door"
	// StepQuiet resolves the prepared transactions of the extension and reports what remains (phase B).
	StepQuiet = "quiet"
	// StepEnd ends the sessions that are in the database and reports what it found (the repeat of phase C, and the last look before a copy).
	StepEnd = "end"
	// StepOpen puts the original connection limit and comment back (phase D).
	StepOpen = "open"
)

// StepKinds are the kinds of the closure engine; ReadOnlyStep are those that need no fence header (they change nothing).
var (
	StepKinds    = []string{StepInspect, StepStamps, StepDoor, StepQuiet, StepEnd, StepOpen}
	readOnlyStep = map[string]bool{StepInspect: true, StepStamps: true}
)

// ReadOnlyStep says whether a kind changes nothing, so that the internal API accepts it without the fence header of a task run.
func ReadOnlyStep(kind string) bool { return readOnlyStep[kind] }

// KnownStep says whether kind is one of StepKinds.
func KnownStep(kind string) bool {
	for _, k := range StepKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// StepRequest is the body of CallCloneStep.
type StepRequest struct {
	Kind string `json:"kind"`
	// Instance is the directory id of the instance on the server that runs it: the call names the instance and does not mean "the primary of the group" (R7).
	Instance int        `json:"instance"`
	Database string     `json:"database"`
	Params   StepParams `json:"params"`
}

// StepParams is the closed set of parameters of the kinds; a kind reads the members it names and refuses a request that leaves one out.
type StepParams struct {
	// Task and Nonce name the closure (the stamp). OrigLimit is the connection limit to put back; Comment the database's own comment (nil: none).
	Task      int64   `json:"task,omitempty"`
	Nonce     string  `json:"nonce,omitempty"`
	OrigLimit *int    `json:"origLimit,omitempty"`
	Comment   *string `json:"comment,omitempty"`
	// WaitSeconds bounds the wait of StepQuiet for the extension to resolve its transactions.
	WaitSeconds int `json:"waitSeconds,omitempty"`
}

// Prepared is one prepared transaction of the database.
type Prepared struct {
	GID        string `json:"gid"`
	Owner      string `json:"owner"`
	AgeSeconds int64  `json:"ageSeconds"`
	// Ours says that the gid is one of the extension's distributed transactions, which kingres.recover_prepared_transactions() resolves. Any other prepared
	// transaction is a user's own two-phase commit and is never rolled back (rule 3).
	Ours bool `json:"ours"`
}

// StepResult is the answer of CallCloneStep. A kind fills the members it reads.
type StepResult struct {
	Exists bool `json:"exists"`
	// Primary says that the instance is not in recovery.
	Primary   bool    `json:"primary"`
	ConnLimit int     `json:"connLimit"`
	AllowConn bool    `json:"allowConn"`
	Comment   *string `json:"comment"`
	// Stamp is the closure stamp that the comment holds, when it is one.
	Stamp *Stamp `json:"stamp,omitempty"`
	// Sessions are the sessions of the database of every role but the service role (and not the backend of the call); Workers the background workers in it.
	Sessions int `json:"sessions"`
	// ServiceSessions are the sessions of the service role itself (the failover and the monitor); the door leaves them, the copy cannot.
	ServiceSessions int        `json:"serviceSessions"`
	Workers         int        `json:"workers"`
	Prepared        []Prepared `json:"prepared"`
	// Superusers are the roles that can log in and are superusers other than the service role: the closure cannot keep them out (P9), and the plan names them.
	Superusers []string `json:"superusers"`
	Size       int64    `json:"size"`
	// SessionsEnded and Rounds describe what StepDoor and StepEnd did.
	SessionsEnded int `json:"sessionsEnded"`
	Rounds        int `json:"rounds"`
	// Resolved is the number of prepared transactions that StepQuiet resolved.
	Resolved int `json:"resolved"`
	// Stamped lists the databases that StepStamps found.
	Stamped []StampedDatabase `json:"stamped,omitempty"`
}

// StampedDatabase is a database that carries a closure stamp.
type StampedDatabase struct {
	Name      string `json:"name"`
	Stamp     Stamp  `json:"stamp"`
	ConnLimit int    `json:"connLimit"`
}

// Quiet says whether a group may copy: no session of any role, no worker and no prepared transaction (rule 3, 8.1 phase C). The reasons are in words, for the detail of
// the task.
func (r StepResult) Quiet() (bool, []string) {
	var why []string
	if !r.Exists {
		why = append(why, "the database does not exist")
	}
	if n := r.Sessions + r.ServiceSessions; n > 0 {
		why = append(why, fmt.Sprintf("%d session(s)", n))
	}
	if r.Workers > 0 {
		why = append(why, fmt.Sprintf("%d background worker(s)", r.Workers))
	}
	if len(r.Prepared) > 0 {
		why = append(why, fmt.Sprintf("%d prepared transaction(s)", len(r.Prepared)))
	}
	return len(why) == 0, why
}

// ForeignPrepared are the prepared transactions that the extension cannot resolve (a user's own two-phase commit); the task stops and names the first (rule 3).
func (r StepResult) ForeignPrepared() []Prepared {
	var out []Prepared
	for _, p := range r.Prepared {
		if !p.Ours {
			out = append(out, p)
		}
	}
	return out
}

// ---------------------------------------------------------------------------------------------------------------------------------- the fingerprint

// FPNode is one row of kingres.node as the fingerprint keeps it.
type FPNode struct {
	Group  int32  `json:"group"`
	Host   string `json:"host"`
	Port   int32  `json:"port"`
	Role   string `json:"role"`
	Active bool   `json:"active"`
}

func (n FPNode) key() string { return fmt.Sprintf("%s:%d", n.Host, n.Port) }

// FPPrimary is the instance that is the primary of a group.
type FPPrimary struct {
	Group    int32  `json:"group"`
	Server   string `json:"server"`
	Instance int    `json:"instance"`
}

// Fingerprint is the topology that a closure is made on (8.3): the nodes of the catalog of the map group's primary, the catalog term and the map version, the active
// servers, and for each group the instance that is its primary.
type Fingerprint struct {
	Term       int64       `json:"term"`
	MapVersion int64       `json:"mapVersion"`
	Nodes      []FPNode    `json:"nodes"`
	Primaries  []FPPrimary `json:"primaries"`
	Servers    []string    `json:"servers"`
}

// Normalize sorts the lists so that two fingerprints of one topology are equal.
func (f Fingerprint) Normalize() Fingerprint {
	g := Fingerprint{Term: f.Term, MapVersion: f.MapVersion, Nodes: append([]FPNode{}, f.Nodes...), Primaries: append([]FPPrimary{}, f.Primaries...), Servers: append([]string{}, f.Servers...)}
	sort.Slice(g.Nodes, func(a, b int) bool { return g.Nodes[a].key() < g.Nodes[b].key() })
	sort.Slice(g.Primaries, func(a, b int) bool { return g.Primaries[a].Group < g.Primaries[b].Group })
	sort.Strings(g.Servers)
	return g
}

// Diff says, in words, how now differs from f. The strict comparison (strict true) is the one the closure makes at every phase boundary and includes the map version; the
// stored fingerprint of a snapshot (8.3) is narrower and leaves the map version out, so that a snapshot stays usable across create_distributed_table and a rebalance.
func (f Fingerprint) Diff(now Fingerprint, strict bool) []string {
	a, b := f.Normalize(), now.Normalize()
	var out []string
	if a.Term != b.Term {
		out = append(out, fmt.Sprintf("the catalog term changed from %d to %d", a.Term, b.Term))
	}
	if strict && a.MapVersion != b.MapVersion {
		out = append(out, fmt.Sprintf("the map version changed from %d to %d", a.MapVersion, b.MapVersion))
	}
	an := map[string]FPNode{}
	for _, n := range a.Nodes {
		an[n.key()] = n
	}
	bn := map[string]FPNode{}
	for _, n := range b.Nodes {
		bn[n.key()] = n
	}
	for _, n := range b.Nodes {
		o, ok := an[n.key()]
		switch {
		case !ok:
			out = append(out, "node "+n.key()+" was added")
		case o != n:
			out = append(out, fmt.Sprintf("node %s changed (group %d %s active %t, now group %d %s active %t)", n.key(), o.Group, o.Role, o.Active, n.Group, n.Role, n.Active))
		}
	}
	for _, n := range a.Nodes {
		if _, ok := bn[n.key()]; !ok {
			out = append(out, "node "+n.key()+" was removed")
		}
	}
	ap := map[int32]FPPrimary{}
	for _, p := range a.Primaries {
		ap[p.Group] = p
	}
	bp := map[int32]FPPrimary{}
	for _, p := range b.Primaries {
		bp[p.Group] = p
		if o, ok := ap[p.Group]; !ok {
			out = append(out, fmt.Sprintf("group %d has a primary now (instance %d on server %s)", p.Group, p.Instance, p.Server))
		} else if o != p {
			out = append(out, fmt.Sprintf("the primary of group %d moved from instance %d on server %s to instance %d on server %s", p.Group, o.Instance, o.Server, p.Instance, p.Server))
		}
	}
	for _, p := range a.Primaries {
		if _, ok := bp[p.Group]; !ok {
			out = append(out, fmt.Sprintf("group %d has no primary now", p.Group))
		}
	}
	if strings.Join(a.Servers, ",") != strings.Join(b.Servers, ",") {
		out = append(out, "the active servers changed: "+strings.Join(a.Servers, ",")+" became "+strings.Join(b.Servers, ","))
	}
	sort.Strings(out)
	return out
}

// Stored is the fingerprint of a snapshot: the same without the map version (8.3).
func (f Fingerprint) Stored() Fingerprint {
	g := f.Normalize()
	g.MapVersion = 0
	return g
}

// ---------------------------------------------------------------------------------------------------------------------------------- the phases

// Stages of db_closure.stage, and the states of db_closure_group.state (section 5.3).
const (
	StageDoor    = "door"
	StageQuiet   = "quiet"
	StageCopying = "copying"
	StageCopied  = "copied"
	StageOpening = "opening"

	GroupOpen    = "open"
	GroupDoor    = "door"
	GroupQuiet   = "quiet"
	GroupCopying = "copying"
)

// The reasons of a closure (db_closure.reason).
const (
	ReasonClone    = "clone"
	ReasonSnapshot = "snapshot"
	ReasonGoBack   = "goBack"
)

// CopyMayStart decides, from one round of reads of every group, whether the copy may start on every group at once (rule 3: no group copies before every group has
// reported no session, no worker and no prepared transaction in the same round). It returns the groups that are not quiet, with the reasons. An empty set of groups is not
// quiet: a closure that reached no group has nothing to copy.
func CopyMayStart(round map[int32]StepResult) (ok bool, notQuiet map[int32][]string) {
	if len(round) == 0 {
		return false, map[int32][]string{0: {"no group was read"}}
	}
	notQuiet = map[int32][]string{}
	for g, r := range round {
		if q, why := r.Quiet(); !q {
			notQuiet[g] = why
		}
	}
	return len(notQuiet) == 0, notQuiet
}
