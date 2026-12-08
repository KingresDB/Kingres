// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Fake is an in-memory kingres_shard for the tests: it implements Ext and Topology with the behaviour the seams document states (switching
// recording on is a gap, a node acknowledges a push by taking its version, the mode of a group follows to its standbys, the settings hash is computed from the node's
// own settings), and it can be told to misbehave. It is a stand-in for the later extension increment; it is not a model of the protocol itself.
type Fake struct {
	mu    sync.Mutex
	nodes []*FakeNode
	calls []Call
	// Err, when set, is asked before every call with the method name and the node; a non-nil answer is the error of the call.
	Err func(method string, n Node) error
	// BeforeSetMode, when set, runs before every SetMode call without the lock of the fake held, so that a test can let time pass or change the cluster at that instant.
	BeforeSetMode func(n Node)
}

// Call is one call that reached the fake, in order.
type Call struct {
	Method string
	Node   int32
	// Arg is a short text of the arguments ("record", "ready=false", ...).
	Arg string
}

func (c Call) String() string { return fmt.Sprintf("%s@%d(%s)", c.Method, c.Node, c.Arg) }

// FakeNode is one node of the fake.
type FakeNode struct {
	Node      Node
	Reachable bool
	Version   string
	// Missing lists the objects of atomic visibility this node lacks (capability.go); a node with any answers Status with the list and nothing else, as PGExt does.
	Missing []string
	// Instance settings.
	Kill      bool
	Action    Action
	DtxWindow time.Duration
	Slop      time.Duration
	Retention time.Duration
	// Events of the node.
	Young          bool
	ClockAnomaly   bool
	LastOverrun    *time.Duration
	Prepared       []PreparedTx
	MemberRows     int64
	DecidedPending *time.Duration
	Incidents      int64
	Rows           map[string][]MetricRow
	IgnorePush     bool
	Dbs            map[string]*FakeDB
}

// FakeDB is the node's state of one database.
type FakeDB struct {
	Mode           Mode
	Scope          Scope
	GroupReady     bool
	ReadyAge       time.Duration
	Note           string
	ClusterReady   bool
	ExpectedHash   string
	CatalogVersion int64
}

// NewFake returns a fake with the given nodes, all reachable, with every object of atomic visibility, with the defaults of the settings and every database off.
func NewFake(nodes ...Node) *Fake {
	f := &Fake{}
	for _, n := range nodes {
		f.nodes = append(f.nodes, &FakeNode{Node: n, Reachable: true, Version: "0.11", Action: ActionCount, DtxWindow: Defaults().DtxWindow, Slop: Defaults().Slop, Retention: Defaults().MemberRetention, Dbs: map[string]*FakeDB{}, Rows: map[string][]MetricRow{}})
	}
	return f
}

// ThreeGroups is a cluster of the map group and two more groups, a primary and a standby each (node ids 1 to 6).
func ThreeGroups() []Node {
	return []Node{
		{ID: 1, GroupID: 0, Host: "h1", Port: 5432, Primary: true}, {ID: 2, GroupID: 0, Host: "h2", Port: 5432},
		{ID: 3, GroupID: 1, Host: "h2", Port: 5433, Primary: true}, {ID: 4, GroupID: 1, Host: "h3", Port: 5433},
		{ID: 5, GroupID: 2, Host: "h3", Port: 5434, Primary: true}, {ID: 6, GroupID: 2, Host: "h1", Port: 5434},
	}
}

// With runs f on the node with the id while holding the lock; it reports false when there is no such node.
func (f *Fake) With(id int32, fn func(n *FakeNode)) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, n := range f.nodes {
		if n.Node.ID == id {
			fn(n)
			return true
		}
	}
	return false
}

// All runs fn on every node.
func (f *Fake) All(fn func(n *FakeNode)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, n := range f.nodes {
		fn(n)
	}
}

// Calls returns the calls so far.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Call(nil), f.calls...)
}

// ResetCalls forgets the calls.
func (f *Fake) ResetCalls() {
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
}

// Count returns how many calls of the method (all nodes) were made.
func (f *Fake) Count(method string) int {
	n := 0
	for _, c := range f.Calls() {
		if c.Method == method {
			n++
		}
	}
	return n
}

// Advance lets time pass on every node: ages grow, as the boot clock of the real node does.
func (f *Fake) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, n := range f.nodes {
		for _, db := range n.Dbs {
			if db.GroupReady {
				db.ReadyAge += d
			}
		}
		if n.LastOverrun != nil {
			v := *n.LastOverrun + d
			n.LastOverrun = &v
		}
		for i := range n.Prepared {
			n.Prepared[i].Age += d
		}
		if n.DecidedPending != nil {
			v := *n.DecidedPending + d
			n.DecidedPending = &v
		}
	}
}

// Promote makes the node the primary of its group and the old primary a standby. Like the extension (the seams document, section 4), the promoted group is
// marked not ready by the node itself, in every database, and only a call of SetGroupReady(true) clears it.
func (f *Fake) Promote(id int32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var g int32 = -1
	for _, n := range f.nodes {
		if n.Node.ID == id {
			g = n.Node.GroupID
		}
	}
	for _, n := range f.nodes {
		if n.Node.GroupID == g {
			n.Node.Primary = n.Node.ID == id
			for _, d := range n.Dbs {
				d.GroupReady, d.ReadyAge, d.Note = false, 0, "promoted"
			}
		}
	}
}

// Nodes implements Topology.
func (f *Fake) Nodes(context.Context) ([]Node, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Node, 0, len(f.nodes))
	for _, n := range f.nodes {
		out = append(out, n.Node)
	}
	return out, nil
}

var errFakeDown = errors.New("connection refused")

// find returns the node of n; the caller holds the lock. It records the call and applies the failure rules.
func (f *Fake) enter(method string, n Node, arg string) (*FakeNode, error) {
	f.calls = append(f.calls, Call{Method: method, Node: n.ID, Arg: arg})
	for _, x := range f.nodes {
		if x.Node.ID != n.ID {
			continue
		}
		if !x.Reachable {
			return nil, errFakeDown
		}
		if f.Err != nil {
			if err := f.Err(method, n); err != nil {
				return nil, err
			}
		}
		return x, nil
	}
	return nil, fmt.Errorf("no node %d", n.ID)
}

func (x *FakeNode) db(name string) *FakeDB {
	d, ok := x.Dbs[name]
	if !ok {
		d = &FakeDB{Mode: ModeOff, Scope: ScopeAutocommit}
		x.Dbs[name] = d
	}
	return d
}

// Status implements Ext.
func (f *Fake) Status(_ context.Context, n Node, db string) (NodeStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	x, err := f.enter("Status", n, db)
	if err != nil {
		return NodeStatus{}, err
	}
	if len(x.Missing) > 0 {
		return NodeStatus{Version: x.Version, Missing: append([]string(nil), x.Missing...)}, nil
	}
	d := x.db(db)
	st := NodeStatus{
		Version: x.Version, Mode: d.Mode, Scope: d.Scope, Recording: d.Mode.Recording(), Kill: x.Kill, Action: x.Action, DtxWindow: x.DtxWindow, Slop: x.Slop, Retention: x.Retention,
		SettingsHash: SettingsHash(d.Mode.Recording(), x.DtxWindow, x.Slop, x.Retention, x.Action),
		GroupReady:   d.GroupReady, ReadyAge: d.ReadyAge, GroupNote: d.Note,
		ClusterReady: d.ClusterReady, ExpectedHash: d.ExpectedHash, CatalogVersion: d.CatalogVersion,
		Young: x.Young, ClockAnomaly: x.ClockAnomaly, MemberRows: x.MemberRows, IncidentRows: x.Incidents,
	}
	if x.LastOverrun != nil {
		v := *x.LastOverrun
		st.LastOverrunAge = &v
	}
	if x.DecidedPending != nil {
		v := *x.DecidedPending
		st.DecidedPendingAge = &v
	}
	if len(x.Prepared) > 0 {
		old := x.Prepared[0].Age
		for _, p := range x.Prepared {
			if p.Age > old {
				old = p.Age
			}
		}
		st.OldestPreparedAge = &old
	}
	return st, nil
}

// Metrics implements Ext.
func (f *Fake) Metrics(_ context.Context, n Node, db string) ([]MetricRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	x, err := f.enter("Metrics", n, db)
	if err != nil {
		return nil, err
	}
	return append([]MetricRow(nil), x.Rows[db]...), nil
}

// Prepared implements Ext.
func (f *Fake) Prepared(_ context.Context, n Node, db string, minAge time.Duration) ([]PreparedTx, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	x, err := f.enter("Prepared", n, db)
	if err != nil {
		return nil, err
	}
	var out []PreparedTx
	for _, p := range x.Prepared {
		if p.Age > minAge {
			out = append(out, p)
		}
	}
	return out, nil
}

// SetMode implements Ext. The mode of a group follows to its standbys (it is a database setting, which the write-ahead log carries). Switching recording
// on or off is a gap: the group is not ready afterwards, as the extension records it.
func (f *Fake) SetMode(_ context.Context, n Node, db string, mode Mode, scope Scope) error {
	if f.BeforeSetMode != nil {
		f.BeforeSetMode(n)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !n.Primary {
		f.calls = append(f.calls, Call{Method: "SetMode", Node: n.ID, Arg: string(mode) + " on a standby"})
		return errors.New("kingres.av_set_mode: cannot write on a standby")
	}
	x, err := f.enter("SetMode", n, string(mode)+","+string(scope))
	if err != nil {
		return err
	}
	if !mode.Valid() || !scope.Valid() {
		return errors.New("kingres.av_set_mode: invalid mode or scope")
	}
	for _, y := range f.nodes {
		if y.Node.GroupID != x.Node.GroupID {
			continue
		}
		d := y.db(db)
		if d.Mode.Recording() != mode.Recording() {
			d.GroupReady, d.ReadyAge, d.Note = false, 0, "recording changed"
		}
		d.Mode, d.Scope = mode, scope
	}
	return nil
}

// SetWindowAction implements Ext.
func (f *Fake) SetWindowAction(_ context.Context, n Node, action Action) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	x, err := f.enter("SetWindowAction", n, string(action))
	if err != nil {
		return err
	}
	if !action.Valid() {
		return errors.New("kingres.av_set_window_action: invalid action")
	}
	x.Action = action
	return nil
}

// SetKill implements Ext.
func (f *Fake) SetKill(_ context.Context, n Node, on bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	x, err := f.enter("SetKill", n, fmt.Sprintf("%t", on))
	if err != nil {
		return err
	}
	x.Kill = on
	return nil
}

// SetGroupReady implements Ext. Becoming ready starts the age at zero; the group's standbys follow.
func (f *Fake) SetGroupReady(_ context.Context, n Node, db string, ready bool, note string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	x, err := f.enter("SetGroupReady", n, fmt.Sprintf("ready=%t", ready))
	if err != nil {
		return err
	}
	for _, y := range f.nodes {
		if y.Node.GroupID != x.Node.GroupID {
			continue
		}
		d := y.db(db)
		if ready && !d.GroupReady {
			d.ReadyAge = 0
		}
		d.GroupReady, d.Note = ready, note
	}
	return nil
}

// PushCluster implements Ext. A node that ignores pushes (IgnorePush) answers without error and keeps its state, which the control plane must notice
// by reading the version back; a lower version than the node's is not applied.
func (f *Fake) PushCluster(_ context.Context, n Node, db string, c ClusterState) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	x, err := f.enter("PushCluster", n, fmt.Sprintf("ready=%t,v=%d", c.Ready, c.CatalogVersion))
	if err != nil {
		return err
	}
	if x.IgnorePush {
		return nil
	}
	// The state is a table of the database: the standbys of the group take it with the write-ahead log.
	for _, y := range f.nodes {
		if y.Node.GroupID != x.Node.GroupID {
			continue
		}
		d := y.db(db)
		if c.CatalogVersion < d.CatalogVersion {
			continue
		}
		d.ClusterReady, d.ExpectedHash, d.CatalogVersion = c.Ready, c.SettingsHash, c.CatalogVersion
	}
	return nil
}

var _ Ext = (*Fake)(nil)
var _ Topology = (*Fake)(nil)
