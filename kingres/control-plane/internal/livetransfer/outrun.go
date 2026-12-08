// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The steps of an outgoing push (design sections 10 and 12): prepare, observe, cut, compare and the teardown that both finish and
// abandon end with. Each step is a method of OutRun over four seams (the journal of the objects, the groups, the target and the
// password), so that the order of the steps, what is recorded before it is made and what is left when a side is unreachable are tested
// with fakes and without PostgreSQL. A task of the keeper calls one step; none of them waits for a person or for a long time.

// The sides, kinds and states of the records of live_transfer_object.
const (
	SideSource = "source"
	SideTarget = "target"

	KindRole         = "role"
	KindPublication  = "publication"
	KindSlot         = "slot"
	KindSubscription = "subscription"
	KindTable        = "table"
	KindSequence     = "sequence"
	KindType         = "type"   // an enum type
	KindDomain       = "domain" // a domain

	ObjPlanned = "planned"
	ObjCreated = "created"
	ObjDropped = "dropped"
	ObjLeft    = "left"
)

// Object is one thing that the transfer made, written before it is made.
type Object struct {
	Side  string
	Kind  string
	Name  string // the name on its server; a table is schema.name
	Group int    // -1 when the object is not of one group
	OID   uint32 // the OID of a subscription, read right after it is made
	State string
}

// slotClosable says whether the record of a slot may be closed as dropped: only while it is planned or created (fifth review N2). A slot record that
// says left, or dropped already, is kept as it is.
func slotClosable(state string) bool { return state == ObjPlanned || state == ObjCreated }

func (o Object) key() string { return fmt.Sprintf("%s/%s/%s/%d", o.Side, o.Kind, o.Name, o.Group) }

// Journal is the record of the objects and the state of the transfer.
type Journal interface {
	Objects(ctx context.Context) ([]Object, error)
	// Plan records an object as planned and does nothing when the record is already there.
	Plan(ctx context.Context, o Object) error
	Mark(ctx context.Context, o Object, state string) error
	// SetOID records the OID of a subscription in the step that made it.
	SetOID(ctx context.Context, o Object, oid uint32) error
	Transition(ctx context.Context, state, detail string) error
}

// Source reaches the groups of the cluster.
type Source interface {
	// Exec runs one statement on the primary of a group.
	Exec(ctx context.Context, group int, st Stmt) error
	// ListSlots names the slots of the group that could be this transfer's (the main slot and the tablesync slots).
	ListSlots(ctx context.Context, group int) ([]string, error)
	// SlotStates reads the confirmed position of the main slot of every group and the WAL each one holds.
	SlotStates(ctx context.Context) ([]SlotState, map[int]int64, error)
	// RestorePoint creates the cut and returns its position on every group.
	RestorePoint(ctx context.Context, name string) (map[int]LSN, error)
	// Count counts the rows of a table through the router.
	Count(ctx context.Context, t Table) (int64, error)
	// Exists says whether an object of the transfer is on the primary of the group (a role, a publication or a slot, by name).
	Exists(ctx context.Context, group int, kind, name string) (bool, error)
	// Sequences reads the named sequences (schema.name) on the primary of a group, in the order of the names; a sequence that is not there is reported with Found false.
	Sequences(ctx context.Context, group int, names []string) ([]SequenceState, error)
}

// Target reaches the other server. Every method has a deadline of its own and returns codes, never the text of the server.
type Target interface {
	Exec(ctx context.Context, st Stmt) error
	// ExecSecret runs the session statements and then st, which carries the replication password, on a session that is opened for them and closed straight after (G5 of
	// the credential store design): the session is never pooled or reused, so the target's activity view of an idle session never shows the text of the last statement.
	ExecSecret(ctx context.Context, session []Stmt, st Stmt) error
	QueryOID(ctx context.Context, st Stmt) (uint32, error)
	QueryText(ctx context.Context, st Stmt) (string, error)
	// Exists says whether a subscription or a table is on the target and, for a table, what its comment is.
	Exists(ctx context.Context, kind, name string) (bool, string, error)
	// TableStates reads the state of the tables of the subscriptions of this transfer only (by the subscription names), each with the group of its subscription.
	TableStates(ctx context.Context, id Identity) ([]TableState, error)
	Count(ctx context.Context, t Table) (int64, error)
	// Sequences reads the named sequences (schema.name) of the target, in the order of the names.
	Sequences(ctx context.Context, names []string) ([]SequenceState, error)
	// TableSequences names the sequences (schema.name) that the given tables of the target use: the ones they own (serial, identity) and the ones that a default calls nextval on.
	TableSequences(ctx context.Context, tables []string) ([]string, error)
}

// GroupPlan is what the prepare needs to know of one group.
type GroupPlan struct {
	Group     int
	Major     int
	Endpoints []Endpoint
}

// OutRun is one outgoing push.
type OutRun struct {
	Identity    Identity
	Database    string
	Tables      []Table
	Groups      []GroupPlan
	MapGroup    int
	Verifier    string // the SCRAM verifier of the replication password
	Password    string // the password itself, for the subscriptions only
	ValidUntil  time.Time
	SyncWorkers int
	Failover    bool
	RootCert    string
	// OnSubscribed is called just before the subscription of a group is made, with the endpoints that the subscription is made with (nil: nothing is recorded). The
	// keeper compares the instances of the cluster with what it recorded, so that a standby that was not running at the prepare and comes back raises the connection hint.
	OnSubscribed func(ctx context.Context, g GroupPlan) error
	TargetMajor  int
	TargetSuper  bool
	// Structure gives the statements that make one table on the target (the structure of the normaliser without the bucket level); the marker
	// comment is added by Prepare.
	Structure func(Table) ([]Stmt, error)
	// Adopt names the tables, schema.name, that exist empty on the target and are filled as they are: nothing is made, marked or dropped.
	Adopt       map[string]bool
	MaxRetained int64
	// Support are the types, domains and sequences that the tables need, made before the tables (design section 27.16).
	// It is a function because reading it runs the dump of the schema, which only the step that makes the tables needs (nil: nothing is needed).
	Support func() (Support, error)

	// RoleGen is the generation of the replication password that the record holds now (0 or 1: the role of the first generation). Rotation makes the run rotate it.
	RoleGen      int
	Rotation     Rotator
	MakeVerifier func(password string) (string, error)
	// MayRotate says whether the transfer is still in a state in which a rotation may touch the groups (copying or streaming); it is asked before each phase, so an
	// abandon that began meanwhile is never raced (nil: always).
	MayRotate func(ctx context.Context) error

	Journal Journal
	Source  Source
	Target  Target
}

func (r *OutRun) groupIDs() []int {
	ids := make([]int, len(r.Groups))
	for i, g := range r.Groups {
		ids[i] = g.Group
	}
	return ids
}

// done is the set of objects already made, by key.
func (r *OutRun) done(ctx context.Context) (map[string]Object, error) {
	objs, err := r.Journal.Objects(ctx)
	if err != nil {
		return nil, err
	}
	m := make(map[string]Object, len(objs))
	for _, o := range objs {
		m[o.key()] = o
	}
	return m, nil
}

// make records an object as planned, runs f and marks it created. An object that is already created is not made again, so a step that
// is run again after a crash goes on where it stopped.
func (r *OutRun) make(ctx context.Context, have map[string]Object, o Object, f func() error) error {
	if have[o.key()].State == ObjCreated {
		return nil
	}
	o.State = ObjPlanned
	if err := r.Journal.Plan(ctx, o); err != nil {
		return err
	}
	if err := f(); err != nil {
		return err
	}
	return r.Journal.Mark(ctx, o, ObjCreated)
}

// Prepare makes the role, the publication and the slot on every group that publishes something, then the subscriptions on the target.
// The state goes to copying when all of it exists. The three parts are also steps of the task transfer.out.prepare, run one by one.
func (r *OutRun) Prepare(ctx context.Context) error {
	if err := r.PrepareRoles(ctx); err != nil {
		return err
	}
	if err := r.PrepareSource(ctx); err != nil {
		return err
	}
	return r.PreparePush(ctx)
}

// placedFor is the placement of the publications and the connection limit of the role, the two things that the parts of the preparation share.
func (r *OutRun) placedFor() (map[int][]Table, int, error) {
	placed, err := PlacePublications(r.Tables, r.groupIDs(), r.MapGroup)
	if err != nil {
		return nil, 0, err
	}
	limit, err := ConnectionLimit(len(r.Groups), r.SyncWorkers)
	return placed, limit, err
}

// PrepareRoles makes the replication role on every group that publishes something and moves the state to preparing.
func (r *OutRun) PrepareRoles(ctx context.Context) error {
	if err := r.Journal.Transition(ctx, StatePreparing, ""); err != nil {
		return err
	}
	if h := StepHook; h != nil {
		h(ctx, StepPrepareRolesPreparing)
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	have, err := r.done(ctx)
	if err != nil {
		return err
	}
	placed, limit, err := r.placedFor()
	if err != nil {
		return err
	}
	role, _ := RoleNameGen(r.Identity.ID, r.RoleGen)
	for _, g := range r.Groups {
		ts := placed[g.Group]
		if len(ts) == 0 {
			continue
		}
		roleStmts, err := CreateRole(RoleSpec{ID: r.Identity.ID, Role: role, Database: r.Database, SCRAMVerifier: r.Verifier, ConnLimit: limit, ValidUntil: r.ValidUntil, Tables: ts})
		if err != nil {
			return err
		}
		if err := r.makeOnSource(ctx, have, Object{Side: SideSource, Kind: KindRole, Name: role, Group: g.Group}, g.Group, roleStmts); err != nil {
			return err
		}
	}
	return nil
}

// PrepareSource makes the publication and then the slot on every group that publishes something. The slot is the object that holds WAL, so it is made
// last on each group and only after its role and publication exist.
func (r *OutRun) PrepareSource(ctx context.Context) error {
	have, err := r.done(ctx)
	if err != nil {
		return err
	}
	placed, _, err := r.placedFor()
	if err != nil {
		return err
	}
	pub, _ := PublicationName(r.Identity.ID)
	for _, g := range r.Groups {
		ts := placed[g.Group]
		if len(ts) == 0 {
			continue
		}
		slot, err := SlotName(r.Identity.ID, g.Group)
		if err != nil {
			return err
		}
		pubStmt, err := CreatePublication(r.Identity.ID, ts)
		if err != nil {
			return err
		}
		slotStmt, err := CreateSlot(r.Identity.ID, g.Group, g.Major, r.Failover)
		if err != nil {
			return err
		}
		if err := r.makeOnSource(ctx, have, Object{Side: SideSource, Kind: KindPublication, Name: pub, Group: g.Group}, g.Group, []Stmt{pubStmt}); err != nil {
			return err
		}
		if err := r.makeOnSource(ctx, have, Object{Side: SideSource, Kind: KindSlot, Name: slot, Group: g.Group}, g.Group, []Stmt{slotStmt}); err != nil {
			return err
		}
	}
	return nil
}

// PreparePush makes the tables and then the subscriptions on the target, and moves the state to copying.
func (r *OutRun) PreparePush(ctx context.Context) error {
	have, err := r.done(ctx)
	if err != nil {
		return err
	}
	placed, _, err := r.placedFor()
	if err != nil {
		return err
	}
	if err := r.makeTargetSupport(ctx, have); err != nil {
		return err
	}
	if err := r.makeTargetTables(ctx, have); err != nil {
		return err
	}
	for _, g := range r.Groups {
		if len(placed[g.Group]) == 0 {
			continue
		}
		if err := r.subscribe(ctx, have, g); err != nil {
			return err
		}
	}
	return r.Journal.Transition(ctx, StateCopying, "")
}

// makeOnSource records one object, runs its statements on the primary of a group and marks it created.
func (r *OutRun) makeOnSource(ctx context.Context, have map[string]Object, o Object, group int, stmts []Stmt) error {
	return r.make(ctx, have, o, func() error {
		for _, st := range stmts {
			if err := r.Source.Exec(ctx, group, st); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *OutRun) subscribe(ctx context.Context, have map[string]Object, g GroupPlan) error {
	name, err := SubscriptionName(r.Identity, g.Group)
	if err != nil {
		return err
	}
	role, _ := RoleNameGen(r.Identity.ID, r.RoleGen)
	spec := SubscriptionSpec{Identity: r.Identity, Group: g.Group, Endpoints: g.Endpoints, Database: r.Database, Role: role, Password: r.Password,
		RootCert: r.RootCert, Major: r.TargetMajor, Failover: r.Failover}
	create, err := CreateSubscription(spec)
	if err != nil {
		return err
	}
	oidStmt, err := ReadSubscriptionOID(r.Identity, g.Group)
	if err != nil {
		return err
	}
	o := Object{Side: SideTarget, Kind: KindSubscription, Name: name, Group: g.Group}
	return r.make(ctx, have, o, func() error {
		if r.OnSubscribed != nil {
			if err := r.OnSubscribed(ctx, g); err != nil {
				return err
			}
		}
		if err := r.Target.ExecSecret(ctx, SessionHardening(r.TargetSuper), create); err != nil {
			return err
		}
		oid, err := r.Target.QueryOID(ctx, oidStmt)
		if err != nil {
			return err
		}
		// The OID is recorded in the same step as the subscription: it names the tablesync slots.
		return r.Journal.SetOID(ctx, o, oid)
	})
}

// Status is what one pass of the observer found.
type Status struct {
	Copying    bool // a table of a subscription is not ready
	Retention  map[int]Cap
	Stop       []int // groups whose slot passed the cap
	NotReady   []string
	SlotsAhead map[int]LSN
}

// Observe reads the slots and the tables of the target once. A slot at its cap is reported in Stop; the caller drops it and breaks the
// transfer. A transfer is streaming only when no table is copying (the position alone is never the proof).
func (r *OutRun) Observe(ctx context.Context) (Status, error) {
	slots, retained, err := r.Source.SlotStates(ctx)
	if err != nil {
		return Status{}, err
	}
	states, err := r.Target.TableStates(ctx, r.Identity)
	if err != nil {
		return Status{}, err
	}
	st := Status{Retention: map[int]Cap{}, SlotsAhead: map[int]LSN{}}
	for _, s := range slots {
		st.SlotsAhead[s.Group] = s.Confirmed
	}
	for g, n := range retained {
		c := CheckRetention(n, r.MaxRetained)
		st.Retention[g] = c
		if c == CapStop {
			st.Stop = append(st.Stop, g)
		}
	}
	sort.Ints(st.Stop)
	for _, t := range states {
		if t.State != 'r' {
			st.Copying = true
			st.NotReady = append(st.NotReady, fmt.Sprintf("group %d: %s.%s", t.Group, t.Schema, t.Name))
		}
	}
	return st, nil
}

// expected lists the tables each group publishes, in the form the level test compares.
func (r *OutRun) expected() (map[int][]string, error) {
	placed, err := PlacePublications(r.Tables, r.groupIDs(), r.MapGroup)
	if err != nil {
		return nil, err
	}
	out := map[int][]string{}
	for g, ts := range placed {
		for _, t := range ts {
			out[g] = append(out[g], t.Schema+"."+t.Name)
		}
	}
	return out, nil
}

// Cut makes the restore point and reports whether the target is level at it. The caller keeps the cut positions and asks again with
// LevelNow until it is level or the cutover's time is over.
func (r *OutRun) Cut(ctx context.Context) (map[int]LSN, error) {
	name, err := CutName(r.Identity.ID)
	if err != nil {
		return nil, err
	}
	cuts, err := r.Source.RestorePoint(ctx, name)
	if err != nil {
		return nil, err
	}
	if len(cuts) == 0 {
		return nil, errors.New("livetransfer: the restore point gave no position")
	}
	return cuts, nil
}

// LevelNow reads the slots and the tables and applies the rule of the level.
func (r *OutRun) LevelNow(ctx context.Context, cuts map[int]LSN) (LevelResult, error) {
	slots, _, err := r.Source.SlotStates(ctx)
	if err != nil {
		return LevelResult{}, err
	}
	states, err := r.Target.TableStates(ctx, r.Identity)
	if err != nil {
		return LevelResult{}, err
	}
	exp, err := r.expected()
	if err != nil {
		return LevelResult{}, err
	}
	return LevelAtCut(cuts, slots, exp, states), nil
}

// Mismatch is a table whose counts differ.
type Mismatch struct {
	Table         string
	Source, Found int64
}

// Compare counts every table on both sides. A difference is verification_failed naming the tables. There is no mode that skips it.
func (r *OutRun) Compare(ctx context.Context) ([]Mismatch, error) {
	var out []Mismatch
	for _, t := range r.Tables {
		a, err := r.Source.Count(ctx, t)
		if err != nil {
			return nil, err
		}
		b, err := r.Target.Count(ctx, t)
		if err != nil {
			return nil, err
		}
		if a != b {
			out = append(out, Mismatch{Table: t.Schema + "." + t.Name, Source: a, Found: b})
		}
	}
	return out, nil
}

// TeardownOptions say what an abandon was asked to do. A finish never removes tables of the target.
type TeardownOptions struct {
	RemoveTargetTables bool
	DropUntracked      []string
	Finished           bool
	// TargetGone is the acknowledgement of an administrator that the target will never answer again (review F7): the target is not touched and not verified, its
	// subscriptions, tables and support objects are recorded as left (a target that is still reachable keeps its subscriptions, which the administrator drops by hand), and the transfer ends abandoned with the names.
	TargetGone bool
	// Sweep is the janitor's pass over an ended transfer: the same removals, and no change of the state (an ended transfer stays finished, failed or
	// abandoned, whatever it still had to remove).
	Sweep bool
}

// Remaining is what a teardown could not remove; it is retried at the next pass and raised as an alert.
type Remaining struct {
	Slots     []string // "group N: name"
	Untracked []string // slots of the form of a tablesync slot that no record claims, listed and never guessed at
	Target    []string // target objects left because the target was unreachable
}

// Empty says that nothing of the transfer is left. A slot that no record claims is listed for the administrator and does not keep the
// transfer from ending: it is not the transfer's.
func (m Remaining) Empty() bool {
	return len(m.Slots) == 0 && len(m.Target) == 0
}

// Teardown removes what the transfer made, in the order that keeps the groups safe:
//  1. stop the target from reconnecting (disable the subscriptions, when it is reachable) and, whether or not it is, make the role
//     NOLOGIN and end its sessions on every group;
//  2. drop the main slot and every tablesync slot of a recorded subscription OID on every group;
//  3. on the target, detach and drop the subscriptions, then drop the tables that carry this transfer's marker when asked;
//  4. drop the publications and the role.
//
// A step that fails does not stop the others on the other side: the groups are made safe first, because a slot that holds WAL is the
// danger. The transfer ends in finished or abandoned only when nothing is left.
func (r *OutRun) Teardown(ctx context.Context, opt TeardownOptions) (Remaining, error) {
	var rem Remaining
	end := StateAbandoned
	if opt.Finished {
		end = StateFinished
	} else if !opt.Sweep {
		if err := r.Journal.Transition(ctx, StateAbandoning, ""); err != nil {
			return rem, err
		}
	}
	objs, err := r.Journal.Objects(ctx)
	if err != nil {
		return rem, err
	}
	var subs []Object
	var oids []uint32
	for _, o := range objs {
		if o.Side == SideTarget && o.Kind == KindSubscription && o.State != ObjDropped {
			// A subscription left behind (the target was gone) still names this transfer's tablesync slots by its OID, so a later sweep recognises
			// them (fifth review N1); it is not stopped, dropped or contacted again.
			if o.OID != 0 {
				oids = append(oids, o.OID)
			}
			if o.State != ObjLeft {
				subs = append(subs, o)
			}
		}
	}
	targetUp := !opt.TargetGone
	// 1. stop the target and the role
	for _, s := range subs {
		stop, err := StopSubscription(r.Identity, s.Group)
		if err == nil && targetUp {
			if err := r.Target.Exec(ctx, stop); err != nil {
				targetUp = false
			}
		}
	}
	roles := r.liveRoles(objs)
	var dis []Stmt
	if len(roles) == 1 && roles[0] == r.baseRole() {
		dis, err = DisableRole(r.Identity.ID)
		if err != nil {
			return rem, err
		}
	} else {
		for _, role := range roles {
			st, err := DisableRoleNamed(r.Identity.ID, role)
			if err != nil {
				return rem, err
			}
			dis = append(dis, st...)
		}
	}
	for _, g := range r.Groups {
		for _, st := range dis {
			_ = r.Source.Exec(ctx, g.Group, st) // a group that is down is found again at the slot step
		}
	}
	// 2. the slots
	tracked := map[string]bool{}
	for _, o := range objs {
		if o.Side == SideSource && o.Kind == KindSlot {
			tracked[fmt.Sprintf("%d/%s", o.Group, o.Name)] = true
		}
	}
	asked := map[string]bool{}
	for _, n := range opt.DropUntracked {
		asked[n] = true
	}
	for _, g := range r.Groups {
		names, err := r.Source.ListSlots(ctx, g.Group)
		if err != nil {
			rem.Slots = append(rem.Slots, fmt.Sprintf("group %d: unreadable", g.Group))
			continue
		}
		main, _ := SlotName(r.Identity.ID, g.Group)
		for _, n := range names {
			ours := (n == main && tracked[fmt.Sprintf("%d/%s", g.Group, n)]) || IsTablesyncSlot(n, oids)
			switch {
			case ours || (IsUntrackedTablesyncSlot(n, oids) && asked[n]):
				failed := false
				for _, st := range DropSlot(n) {
					if err := r.Source.Exec(ctx, g.Group, st); err != nil {
						failed = true
						break
					}
				}
				if failed {
					rem.Slots = append(rem.Slots, fmt.Sprintf("group %d: %s", g.Group, n))
				} else if n == main {
					_ = r.Journal.Mark(ctx, Object{Side: SideSource, Kind: KindSlot, Name: n, Group: g.Group}, ObjDropped)
				}
			case IsUntrackedTablesyncSlot(n, oids):
				rem.Untracked = append(rem.Untracked, fmt.Sprintf("group %d: %s", g.Group, n))
			}
		}
		// The group was read: a tracked slot that it does not list does not exist (planned and never made, or already gone, as after a failover to a server
		// without it), so its record is closed here; left open, the keeper would open the ended transfer at every pass for ever (fourth review G3).
		listed := map[string]bool{}
		for _, n := range names {
			listed[n] = true
		}
		for _, o := range objs {
			if o.Side == SideSource && o.Kind == KindSlot && o.Group == g.Group && slotClosable(o.State) && !listed[o.Name] {
				_ = r.Journal.Mark(ctx, o, ObjDropped)
			}
		}
	}
	// 3. the target
	for _, s := range subs {
		if opt.TargetGone {
			_ = r.Journal.Mark(ctx, s, ObjLeft) // the target is not contacted and not verified: the subscription is still there if the target is
			continue
		}
		drop, err := DropSubscription(r.Identity, s.Group)
		if err != nil || !targetUp {
			rem.Target = append(rem.Target, s.Name)
			continue
		}
		ok := true
		for _, st := range drop {
			if err := r.Target.Exec(ctx, st); err != nil {
				ok = false
				targetUp = false
				break
			}
		}
		if ok {
			_ = r.Journal.Mark(ctx, s, ObjDropped)
		} else {
			rem.Target = append(rem.Target, s.Name)
		}
	}
	// the tables first, then what they needed (the sequences, the domains, then the enum types), each only with this transfer's marker
	for _, kind := range []string{KindTable, KindSequence, KindDomain, KindType} {
		for _, o := range objs {
			if o.Side != SideTarget || o.Kind != kind || o.State == ObjDropped {
				continue
			}
			if !opt.RemoveTargetTables || opt.Finished || !targetUp {
				if o.State != ObjLeft {
					_ = r.Journal.Mark(ctx, o, ObjLeft)
				}
				continue
			}
			schema, name := splitTable(o.Name)
			rm, err := ReadObjectMarker(kind, schema, name)
			if err != nil {
				continue
			}
			c, err := r.Target.QueryText(ctx, rm)
			if err == nil && c == AbsentMarker {
				_ = r.Journal.Mark(ctx, o, ObjDropped) // gone already (a sequence goes with the table that owns it)
				continue
			}
			if err != nil || !r.Identity.OwnsMarker(c) {
				_ = r.Journal.Mark(ctx, o, ObjLeft) // an object without this transfer's marker is never dropped
				continue
			}
			dt, _ := DropObject(kind, schema, name)
			if err := r.Target.Exec(ctx, dt); err != nil {
				_ = r.Journal.Mark(ctx, o, ObjLeft)
				continue
			}
			_ = r.Journal.Mark(ctx, o, ObjDropped)
		}
	}
	// 4. the publications and the role, only when the slots are gone
	if len(rem.Slots) == 0 {
		// A rotation that was running when the abandon began may have recorded and made a role after the list above was taken: read the records again, disable what is
		// new and drop it with the rest (review M7).
		if fresh, err := r.Journal.Objects(ctx); err == nil {
			known := map[string]bool{}
			for _, n := range roles {
				known[n] = true
			}
			for _, n := range r.liveRoles(fresh) {
				if known[n] {
					continue
				}
				roles = append(roles, n)
				if st, err := DisableRoleNamed(r.Identity.ID, n); err == nil {
					for _, g := range r.Groups {
						for _, s := range st {
							_ = r.Source.Exec(ctx, g.Group, s)
						}
					}
				}
			}
			sort.Strings(roles)
			objs = fresh
		}
		objs2 := []Object{}
		for _, o := range objs {
			if o.Side == SideSource && o.Kind == KindPublication {
				objs2 = append(objs2, o)
			}
		}
		drops, err := r.dropStatements(roles)
		if err != nil {
			return rem, err
		}
		for _, g := range r.Groups {
			for _, st := range drops {
				if err := r.Source.Exec(ctx, g.Group, st); err != nil {
					rem.Slots = append(rem.Slots, fmt.Sprintf("group %d: role", g.Group))
					break
				}
			}
		}
		for _, o := range objs2 {
			_ = r.Journal.Mark(ctx, o, ObjDropped)
		}
		if len(rem.Slots) == 0 {
			for _, o := range objs {
				if o.Side == SideSource && o.Kind == KindRole && o.State != ObjDropped {
					_ = r.Journal.Mark(ctx, o, ObjDropped)
				}
			}
		}
	}
	if rem.Empty() && !opt.Sweep {
		detail := ""
		if opt.TargetGone {
			detail = r.targetGoneDetail(ctx)
		}
		return rem, r.Journal.Transition(ctx, end, detail)
	}
	return rem, nil
}

func splitTable(s string) (schema, name string) {
	for i := 0; i < len(s); i++ {
		if s[i] == '.' {
			return s[:i], s[i+1:]
		}
	}
	return "public", s
}

// makeTargetTables makes each table of the transfer on the target once, with the marker comment, and records it before it is made. A
// table that exists and was adopted is not touched.
func (r *OutRun) makeTargetTables(ctx context.Context, have map[string]Object) error {
	for _, t := range r.Tables {
		name := t.Schema + "." + t.Name
		if r.Adopt[name] {
			continue
		}
		if r.Structure == nil {
			return errors.New("livetransfer: the structure of the tables is not available")
		}
		o := Object{Side: SideTarget, Kind: KindTable, Name: name, Group: -1}
		t := t
		if err := r.make(ctx, have, o, func() error {
			// A step that is run again finds what the earlier run made of this table. The table, its constraints and the marker are made by one multi-statement
			// command, which the server runs as one transaction, so a table that carries this transfer's marker is complete and one that does not is not this
			// transfer's (review N8): the first is removed and made again (no subscription exists yet, so nothing was copied into it), the second stops the step.
			if found, comment, err := r.Target.Exists(ctx, KindTable, name); err != nil {
				return err
			} else if found {
				if !r.Identity.OwnsMarker(comment) {
					return fmt.Errorf("%w: the table %s exists on the target and is not this transfer's", ErrPlan, name)
				}
				dt, err := DropTable(t.Schema, t.Name)
				if err != nil {
					return err
				}
				if err := r.Target.Exec(ctx, dt); err != nil {
					return err
				}
				// the sequences that the table owned went with it: they are made again before the table is
				if err := r.remakeOwned(ctx, name); err != nil {
					return err
				}
			}
			stmts, err := r.Structure(t)
			if err != nil {
				return err
			}
			mk, err := SetMarker(r.Identity, t.Schema, t.Name)
			if err != nil {
				return err
			}
			for _, st := range oneTransaction(append(stmts, mk)) {
				if err := r.Target.Exec(ctx, st); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func (r *OutRun) baseRole() string { n, _ := RoleName(r.Identity.ID); return n }

// liveRoles are the roles of the transfer that a teardown has to disable and drop: every role that the journal names and that is not dropped, and the role of the
// current generation and the next one (a rotation that was begun and not recorded yet), which a crash may have made before the journal said so. A transfer that was
// never rotated has the base role only.
func (r *OutRun) liveRoles(objs []Object) []string {
	seen := map[string]bool{}
	var out []string
	add := func(n string) {
		if n != "" && ValidRoleName(n) && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for _, o := range objs {
		if o.Side == SideSource && o.Kind == KindRole && o.State != ObjDropped {
			add(o.Name)
		}
	}
	cur, _ := RoleNameGen(r.Identity.ID, r.RoleGen)
	if r.RoleGen > 1 {
		add(cur)
	}
	if len(out) == 0 {
		add(r.baseRole())
	}
	sort.Strings(out)
	return out
}

// dropStatements remove the publication and the roles at the end of a teardown. A transfer with its base role only drops it as it always did; a rotated one drops
// every role by a statement that does nothing for a role that is gone.
func (r *OutRun) dropStatements(roles []string) ([]Stmt, error) {
	if len(roles) == 1 && roles[0] == r.baseRole() {
		return DropObjects(r.Identity.ID, r.Database)
	}
	pub, err := PublicationName(r.Identity.ID)
	if err != nil {
		return nil, err
	}
	out := []Stmt{{SQL: "DROP PUBLICATION IF EXISTS " + sqlx.MustIdent(pub).String()}}
	for _, role := range roles {
		st, err := DropRoleSafe(r.Identity.ID, role, r.Database)
		if err != nil {
			return nil, err
		}
		out = append(out, st...)
	}
	return out, nil
}

// oneTransaction joins statements into one command. The server runs a multi-statement command as one implicit transaction, so either every statement takes
// effect or none does, and a session is never left inside an aborted transaction. A statement with arguments cannot be joined: the statements are then
// returned as they are.
func oneTransaction(sts []Stmt) []Stmt {
	parts := make([]string, 0, len(sts))
	for _, s := range sts {
		if len(s.Args) > 0 {
			return sts
		}
		parts = append(parts, strings.TrimRight(strings.TrimSpace(s.SQL), "; \n\t"))
	}
	return []Stmt{{SQL: strings.Join(parts, ";\n")}}
}

// makeTargetSupport makes the types, the domains and the sequences that the tables need, each once, with the marker of the transfer, recorded before it is made (design
// section 27.16). The statement and its marker are one command, so an object that carries this transfer's marker is complete. A retry that finds the name drops it only when
// the marker is this transfer's (no table exists yet in this phase, so nothing depends on it); a name without the marker stops the step.
func (r *OutRun) makeTargetSupport(ctx context.Context, have map[string]Object) error {
	sup, err := r.support()
	if err != nil {
		return err
	}
	for _, so := range sup.Objects {
		schema, name := splitTable(so.Name)
		o := Object{Side: SideTarget, Kind: so.Kind, Name: so.Name, Group: -1}
		so := so
		if err := r.make(ctx, have, o, func() error {
			if found, comment, err := r.Target.Exists(ctx, so.Kind, so.Name); err != nil {
				return err
			} else if found {
				if !r.Identity.OwnsMarker(comment) {
					return fmt.Errorf("%w: the %s %s exists on the target and is not this transfer's", ErrPlan, so.Kind, so.Name)
				}
				dr, err := DropObject(so.Kind, schema, name)
				if err != nil {
					return err
				}
				if err := r.Target.Exec(ctx, dr); err != nil {
					return err
				}
			}
			mk, err := SetObjectMarker(r.Identity, so.Kind, schema, name)
			if err != nil {
				return err
			}
			for _, st := range oneTransaction(append(append([]Stmt(nil), so.Stmts...), mk)) {
				if err := r.Target.Exec(ctx, st); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// remakeOwned makes again the sequences that a table of the transfer owned and that were dropped with it (a sequence that is owned by a table is dropped with the table),
// each with its marker, when they are gone.
func (r *OutRun) remakeOwned(ctx context.Context, table string) error {
	sup, err := r.support()
	if err != nil {
		return err
	}
	for _, so := range sup.Objects {
		if so.Kind != KindSequence || so.Owner != table {
			continue
		}
		if found, _, err := r.Target.Exists(ctx, KindSequence, so.Name); err != nil {
			return err
		} else if found {
			continue
		}
		schema, name := splitTable(so.Name)
		mk, err := SetObjectMarker(r.Identity, KindSequence, schema, name)
		if err != nil {
			return err
		}
		for _, st := range oneTransaction(append(append([]Stmt(nil), so.Stmts...), mk)) {
			if err := r.Target.Exec(ctx, st); err != nil {
				return err
			}
		}
	}
	return nil
}

// support reads what the tables need (empty when the run was given no reader).
func (r *OutRun) support() (Support, error) {
	if r.Support == nil {
		return Support{}, nil
	}
	return r.Support()
}

// targetGoneDetail is the state detail of a transfer that was abandoned with the target gone: what stays on the target, by name (at most ten).
func (r *OutRun) targetGoneDetail(ctx context.Context) string {
	objs, err := r.Journal.Objects(ctx)
	if err != nil {
		return "target_gone"
	}
	var names, subs []string
	for _, o := range objs {
		switch {
		case o.Side == SideTarget && isTargetObject(o.Kind) && o.State == ObjLeft:
			names = append(names, o.Kind+" "+o.Name)
		case o.Side == SideTarget && o.Kind == KindSubscription && o.State == ObjLeft:
			subs = append(subs, o.Name)
		}
	}
	if len(names) == 0 && len(subs) == 0 {
		return "target_gone: nothing was left on the target"
	}
	out := "target_gone: left on the target: "
	if len(names) > 0 {
		more := ""
		if len(names) > 10 {
			names, more = names[:10], fmt.Sprintf(" and %d more", len(names)-10)
		}
		out += strings.Join(names, ", ") + more
	} else {
		out += "no table"
	}
	if len(subs) > 0 {
		// the target was not contacted, so a target that is still reachable keeps these; they are dropped by hand (the guide gives the commands)
		out += "; subscriptions to drop by hand if the target answers again: " + strings.Join(subs, ", ")
	}
	return out
}
