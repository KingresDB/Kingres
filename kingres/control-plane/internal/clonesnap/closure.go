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
	// StepListPrivate lists the private clone databases of the instance: the name has the clone prefix, the comment is the marker made from the name and the service role owns it. Read only.
	StepListPrivate = "list-private"
	// StepDoor stamps the database, sets its connection limit to 0 and ends the sessions of every role but the service role (phase A).
	StepDoor = "door"
	// StepQuiet resolves the prepared transactions of the extension and reports what remains (phase B).
	StepQuiet = "quiet"
	// StepEnd ends the sessions that are in the database and reports what it found (the repeat of phase C, and the last look before a copy).
	StepEnd = "end"
	// StepOpen puts the original connection limit and comment back (phase D).
	StepOpen = "open"
	// StepCopy makes the private copy of the database on the instance: CREATE DATABASE <private> TEMPLATE <database> with the strategy and the file copy method of the
	// parameters, and the marker of the private database (phase C, 10.2 step 6).
	StepCopy = "copy"
	// StepCancelCopy cancels the statement of a StepCopy that runs for a private name (the watch of 8.4); it changes nothing else.
	StepCancelCopy = "cancelcopy"
	// StepDropPrivate drops a private database (its name has a private prefix, it carries its marker and the service role owns it); anything else is refused.
	StepDropPrivate = "drop-private"
	// StepRename gives the private database its final name ("take") or puts the private name back ("back"); both only on a database that carries the marker.
	StepRename = "rename"
	// StepCatalog reads the nodes of kingres.node of a database (the check against the system database, N2 and N11). Read only.
	StepCatalog = "catalog"
	// StepProps applies the properties of 7.2 to a private database (the limit, the comment, the grants, the settings), and, with Open, the owner and CONNECT; with Finish it
	// removes the marker.
	StepProps = "props"
	// StepSwap swaps the names of the live database (Database, closed by the stamp of the parameters) and of Incoming (a snapshot or a copy of one): the live one is renamed to
	// Before, hidden, marked and owned by the service role, and Incoming takes the live name with the stamp of the closure (13.3 step 6) - all in one transaction. Direction
	// "forward" does it and "back" reverts it (before the opening only).
	StepSwap = "swap"
	// StepEndReaders ends the sessions on a standby that are bound to the database of the given oid: a rename replays on a standby without ending them (13.3 step 8).
	StepEndReaders = "endstandby"
	// StepEmpty empties a private clone (11.3): with Check it only reads what refuses a structure-only clone (a foreign table, a table with an enabled TRUNCATE trigger); without it, in one
	// transaction with routing off, it drops the leftover copies of moves, truncates every user table once with RESTART IDENTITY, restarts the sequences no column owns and removes
	// the large objects. Only on a database that carries the marker of a clone.
	StepEmpty = "empty"
)

// The strategies and file copy methods of StepCopy, and the two directions of StepRename.
const (
	RenameTake = "take"
	RenameBack = "back"

	// The directions of StepSwap.
	SwapForward = "forward"
	SwapBack    = "back"
)

// StepKinds are the kinds of the closure engine; ReadOnlyStep are those that need no fence header (they change nothing).
var (
	StepKinds    = []string{StepInspect, StepStamps, StepListPrivate, StepDoor, StepQuiet, StepEnd, StepOpen, StepCopy, StepCancelCopy, StepDropPrivate, StepRename, StepCatalog, StepProps, StepSwap, StepEndReaders, StepEmpty}
	readOnlyStep = map[string]bool{StepInspect: true, StepStamps: true, StepListPrivate: true, StepCatalog: true}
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
	// WithProps asks StepInspect to read the properties of 7.2 too (the owner, the grants, the settings).
	WithProps bool `json:"withProps,omitempty"`
	// Private is the name of the private database that StepCopy makes and StepCancelCopy cancels. Strategy and Method are those of StepCopy (the Strategy* and Method*
	// constants; an empty Method leaves file_copy_method as the instance has it).
	Private  string `json:"private,omitempty"`
	Strategy string `json:"strategy,omitempty"`
	Method   string `json:"method,omitempty"`
	// FromSnapshot says that StepCopy takes a snapshot as its template (Database must be a kingres_snap_ database that carries its marker, 13.3): the copy is then created
	// closed (ALLOW_CONNECTIONS false) and any other source is refused.
	FromSnapshot bool `json:"fromSnapshot,omitempty"`
	// Connectable says that a copy from a snapshot is a private copy of a clone (12.5): it stays connectable by the service role, with CONNECTION LIMIT 0, so that the steps
	// that make it new can act in it. Only a kingres_clone_ copy is accepted; a copy of a going back is never connectable.
	Connectable bool `json:"connectable,omitempty"`
	// To and Direction are those of StepRename: the database the call names (Database) is renamed to To.
	To        string `json:"to,omitempty"`
	Direction string `json:"direction,omitempty"`
	// Incoming and Before are those of StepSwap (Database is the live name); ReaderOid is the oid of the old live database for StepEndReaders (the same on every instance of a group).
	Incoming  string `json:"incoming,omitempty"`
	Before    string `json:"before,omitempty"`
	ReaderOid uint32 `json:"readerOid,omitempty"`
	// ReaderGroup is the group whose standbys StepEndReaders acts on when it names no instance (a server can run standbys of several groups).
	ReaderGroup int32 `json:"readerGroup,omitempty"`
	// Props are those of StepProps.
	Props *Props `json:"props,omitempty"`
	// Check asks StepEmpty to read the refusals and change nothing.
	Check bool `json:"check,omitempty"`
}

// Grant is one privilege of the ACL of a database (7.2): a role (empty: PUBLIC) and the privileges it holds.
type Grant struct {
	Grantee    string   `json:"grantee"`
	Privileges []string `json:"privileges"`
}

// Setting is one row of pg_db_role_setting: a setting of the database (Role empty) or of a role in the database.
type Setting struct {
	Role  string `json:"role,omitempty"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Props are the properties that StepProps puts on a private database. A member that is nil or empty is not touched.
type Props struct {
	ConnLimit *int `json:"connLimit,omitempty"`
	// Comment is the comment on the database: nil leaves it, a pointer to the empty string removes it (the marker stays until Finish).
	Comment  *string   `json:"comment,omitempty"`
	Grants   []Grant   `json:"grants,omitempty"`
	Settings []Setting `json:"settings,omitempty"`
	// Open gives the database to Owner and lets PUBLIC connect (the opening of 10.2 step 11); Finish removes the marker (the last act). Both only on a database that
	// carries the marker of its name.
	Open   bool   `json:"open,omitempty"`
	Owner  string `json:"owner,omitempty"`
	Finish bool   `json:"finish,omitempty"`
	// Carry puts Owner, the exact ACL (Grants, when GrantsExact says the old ACL was explicit) and Settings on the database at the live name under the closure stamp of the
	// parameters (13.3 step 7); every part is idempotent.
	Carry       bool `json:"carry,omitempty"`
	GrantsExact bool `json:"grantsExact,omitempty"`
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
	// Private lists the private clone databases that StepListPrivate found.
	Private []string `json:"private,omitempty"`
	// Owner, Grants and Settings are what StepInspect reads of the properties of 7.2; Marked says that the database carries the marker of its own name (a private one).
	Owner    string    `json:"owner,omitempty"`
	Grants   []Grant   `json:"grants,omitempty"`
	Settings []Setting `json:"settings,omitempty"`
	Marked   bool      `json:"marked,omitempty"`
	// AclSet says that the ACL of the database is explicit (datacl is not null); Oid is its oid (the same on every instance of a group).
	AclSet bool `json:"aclSet,omitempty"`
	// LogicalSlots are the logical replication slots and the subscriptions that tie the database (P11).
	LogicalSlots []string `json:"logicalSlots,omitempty"`
	Oid          uint32   `json:"oid,omitempty"`
	// Nodes are the rows of kingres.node of the database that StepCatalog read; HasCatalog says that it has the table.
	Nodes      []CatalogNode `json:"nodes,omitempty"`
	HasCatalog bool          `json:"hasCatalog,omitempty"`
	// Pid is the backend of the copy that StepCopy ran, and Cancelled the number of backends StepCancelCopy cancelled.
	Pid       int `json:"pid,omitempty"`
	Cancelled int `json:"cancelled,omitempty"`
	// Renamed says that StepRename or StepDropPrivate changed something; false is "it was done already".
	Renamed bool `json:"renamed,omitempty"`
	// Refusals and Emptied are what StepEmpty found and did.
	Refusals []EmptyRefusal `json:"refusals,omitempty"`
	Emptied  *EmptyReport   `json:"emptied,omitempty"`
}

// CatalogNode is a row of kingres.node as the checks of the catalog read it.
type CatalogNode struct {
	ID     int32    `json:"id"`
	Host   string   `json:"host"`
	Port   int32    `json:"port"`
	Role   string   `json:"role"`
	Active bool     `json:"active"`
	Should bool     `json:"should"`
	Weight *float64 `json:"weight,omitempty"`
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

// The codes of the refusals of StepEmpty.
const (
	// EmptyTruncateTrigger is a user table with an enabled TRUNCATE trigger (code of the owner of the table that the service role would run).
	EmptyTruncateTrigger = "truncate_trigger_present"
	// EmptyForeignTable is a user table that is a foreign table: it cannot be emptied by the clone.
	EmptyForeignTable = "foreign_table"
)

// EmptyRefusal is a table that keeps a structure-only clone from being made.
type EmptyRefusal struct {
	Code  string `json:"code"`
	Table string `json:"table"`
}

// EmptyReport is what StepEmpty did on one group.
type EmptyReport struct {
	// Tables is the number of tables named in the one TRUNCATE, Dropped the leftover copies of moves that were dropped, Sequences the sequences restarted, LargeObjects the
	// large objects removed.
	Tables       int `json:"tables"`
	Dropped      int `json:"dropped"`
	Sequences    int `json:"sequences"`
	LargeObjects int `json:"largeObjects"`
	// Left names the tables of extensions other than the sharding extension that estimate to hold rows and were left as they are (the run history of an extension).
	Left []string `json:"left,omitempty"`
}
