// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"context"
	"errors"
	"slices"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The instance mapping (design ha-phase5-part2.md, section 3.7). An instance
// directory keeps its id for life; what it serves is in its role file. The first
// instance of a server (NodeID, "the home instance") is where everything that is
// per server lives: the credentials, the managed settings, the rules every other
// instance copies. It is the primary of the server's own group until a failover
// makes it a standby, and then another instance of the server may be a primary
// (a promoted standby). Code that needs "the primary of group g", "the instance
// that serves the system database" or "every instance that takes writes" asks
// here and never assumes instance 1.

// LocalInstance is one instance directory of this server with what it serves.
type LocalInstance struct {
	// ID is the directory id; Port the TCP port the instance listens on. Port 0 means "not chosen yet": a standby
	// whose copy is not complete (Unfinished) gets its port after the base backup, so a caller that connects to an
	// instance must skip one with Port 0 or Unfinished, never dial port 0.
	ID   int
	Port int
	Role instance.Role
	// Unfinished is true while the copy that makes the instance is not complete (instance.Manager.CopyUnfinished).
	Unfinished bool
	// StandbySignal is true while the data directory holds standby.signal.
	StandbySignal bool
}

// ActsAsPrimary is instance.ActsAsPrimary of the directory.
func (l LocalInstance) ActsAsPrimary() bool { return instance.ActsAsPrimary(l.Role, l.StandbySignal) }

// Unpromoted says that the role file says primary and the directory would start as a standby.
func (l LocalInstance) Unpromoted() bool { return l.Role.Writable() && !l.ActsAsPrimary() }

// HomeID is the directory id of the home instance.
func (s *Service) HomeID() int { return NodeID }

// LocalInstances lists the instance directories of this server, ascending by id.
func (s *Service) LocalInstances() []LocalInstance {
	if !s.Enabled() {
		return nil
	}
	var out []LocalInstance
	for _, id := range s.mgr.IDs() {
		li := LocalInstance{ID: id, Role: s.mgr.MustRole(id), Unfinished: s.mgr.CopyUnfinished(id), StandbySignal: s.mgr.StandbySignal(id)}
		if mk, err := s.mgr.Managed(id); err == nil {
			li.Port = mk.Port
		}
		if id == NodeID && li.Port == 0 {
			li.Port = s.cfg.PGPort
		}
		out = append(out, li)
	}
	return out
}

// WritableInstances lists the instances that are the primary of a group: the ones
// a statement that changes data, settings or access rules must reach. A standby
// receives all of that by replication or by the copy of the rules.
func (s *Service) WritableInstances() []LocalInstance {
	var out []LocalInstance
	for _, li := range s.LocalInstances() {
		if li.Role.Writable() {
			out = append(out, li)
		}
	}
	return out
}

// HasWritable tells whether this server runs the primary of any group. A server that runs only standbys has nothing to apply of a change that is made on the
// primaries (a database create or drop): it gets it by replication.
func (s *Service) HasWritable() bool { return len(s.WritableInstances()) > 0 }

// WritableIDs is the ids of WritableInstances. A server that has none (its home
// instance is a standby and it promoted nothing) answers the home instance, so
// that a caller that has to touch "the instance" of the server never gets
// nothing: it then meets the read-only instance's own refusal.
func (s *Service) WritableIDs() []int {
	var ids []int
	for _, li := range s.WritableInstances() {
		ids = append(ids, li.ID)
	}
	if len(ids) == 0 {
		ids = []int{NodeID}
	}
	return ids
}

// PrimaryOf returns the instance of this server that is the primary of group. An
// instance whose group is not known yet (the home instance of a server whose
// catalog row has not been read since the role file was added) stands in for any
// group when it is the only writable instance.
func (s *Service) PrimaryOf(group int32) (LocalInstance, bool) {
	// A directory that would start as a standby is nobody's primary (ADR 0091).
	w := slices.DeleteFunc(s.WritableInstances(), LocalInstance.Unpromoted)
	var found []LocalInstance
	for _, li := range w {
		if li.Role.Group == group {
			found = append(found, li)
		}
	}
	// Two directories that claim one group are a state nobody may act on (FO-09): neither is the primary here.
	if len(found) > 1 {
		s.log.Error("two instances of this server claim to be the primary of one group", "group", group, "instances", len(found))
		return LocalInstance{}, false
	}
	if len(found) == 1 {
		return found[0], true
	}
	if len(w) == 1 && w[0].Role.Group == instance.GroupUnknown {
		return w[0], true
	}
	return LocalInstance{}, false
}

// Unattributed lists the instances of this server that may be the primary of the group and that PrimaryOf cannot name
// (F2-06): a directory whose role file cannot be read (it may be a primary), two directories that claim the group, and
// a primary whose role file names another group than the catalog gives for its port. The lease must fail closed for
// them: the start gate holds them, the first fence of the group stops them, and a hand-over of the group's lease is
// refused while one runs. Only the groups the catalog names this server the primary of are judged (the catalog is read
// by SyncRoles); an instance is looked for by the port of the catalog's row.
func (s *Service) Unattributed(group int32) []LocalInstance {
	s.mu.Lock()
	ports := append([]int(nil), s.catalogPrimaries[group]...)
	s.mu.Unlock()
	if len(ports) == 0 {
		return nil
	}
	var out, claims []LocalInstance
	for _, li := range s.LocalInstances() {
		if li.Unfinished {
			continue // a copy that is being made has no port yet (Port 0 would match anything below)
		}
		switch {
		case li.Role.Role == instance.RoleUnknown:
			if li.Port == 0 || slices.Contains(ports, li.Port) {
				out = append(out, li)
			}
		case li.Unpromoted():
			continue
		case li.Role.Writable() && li.Role.Group == group:
			claims = append(claims, li)
		case li.Role.Writable() && li.Role.Group != group && li.Role.Group != instance.GroupUnknown && slices.Contains(ports, li.Port):
			out = append(out, li)
		}
	}
	if len(claims) > 1 {
		out = append(out, claims...)
	}
	return out
}

// UnpromotedOf are the directories of the group whose role file says primary and that would start as a standby: PrimaryOf does not name
// them, and a fence of the group still stops them, because a promotion that is still running would make them writable.
func (s *Service) UnpromotedOf(group int32) []LocalInstance {
	var out []LocalInstance
	for _, li := range s.LocalInstances() {
		if li.Role.Group == group && li.Unpromoted() {
			out = append(out, li)
		}
	}
	return out
}

// InstanceConn opens a service connection to the local instance with this id
// (the home instance included).
func (s *Service) InstanceConn(ctx context.Context, id int, db string) (*pgx.Conn, error) {
	if id == NodeID {
		return s.homeConn(ctx, db)
	}
	for _, li := range s.LocalInstances() {
		if li.ID == id {
			return s.ServiceConnAt(ctx, id, li.Port, db)
		}
	}
	return nil, errors.New("cluster: this server has no instance " + itoa(id))
}

// PrimaryConn opens a service connection to database db on the primary instance
// of group, which must run on this server.
func (s *Service) PrimaryConn(ctx context.Context, group int32, db string) (*pgx.Conn, error) {
	li, ok := s.PrimaryOf(group)
	if !ok {
		return nil, errors.New("cluster: this server does not run the primary of shard group " + itoa(int(group)))
	}
	return s.InstanceConn(ctx, li.ID, db)
}

// SystemConn opens a connection to the system database: on the instance of this
// server that is the primary of the map group when there is one, else on the home
// instance (a server that does not run the map group reads its own copy of the
// catalog there, and nothing is written through it).
func (s *Service) SystemConn(ctx context.Context) (*pgx.Conn, error) {
	if li, ok := s.PrimaryOf(0); ok && li.Role.Group == 0 {
		return s.InstanceConn(ctx, li.ID, sysdb.Database)
	}
	return s.homeConn(ctx, sysdb.Database)
}

// EachWritable calls f with a connection to database db of every writable
// instance of this server, in the order of the ids, and stops at the first error.
// A database or a role made on a server is made on every primary the server runs;
// the standbys get it by replication.
func (s *Service) EachWritable(ctx context.Context, db string, f func(c *pgx.Conn) error) error {
	for _, id := range s.WritableIDs() {
		c, err := s.InstanceConn(ctx, id, db)
		if err != nil {
			return err
		}
		err = f(c)
		_ = c.Close(context.WithoutCancel(ctx))
		if err != nil {
			return err
		}
	}
	return nil
}

// CatalogRow is what the role files need of one row of kingres.node.
type CatalogRow struct {
	Host  string
	Port  int
	Group int32
	Role  string
}

// SyncRoles brings the role files in line with the catalog's rows of this
// server's host: an instance without a role file gets one (the layout of the code
// before the files existed: directory 1 a primary, a directory from 100 up a
// standby of group id-100), and an instance whose group is not known yet gets the
// group the catalog names for its port. It never changes the role or the origin of
// a file that exists: a promotion or a demotion writes those, with the instance
// it concerns, at the moment it happens. It returns the instances that changed.
func (s *Service) SyncRoles(host string, rows []CatalogRow) []int {
	if !s.Enabled() {
		return nil
	}
	var changed []int
	prim := map[int32][]int{}
	for _, r := range rows {
		if r.Host == host && r.Role == "primary" {
			prim[r.Group] = append(prim[r.Group], r.Port)
		}
	}
	s.mu.Lock()
	s.catalogPrimaries = prim
	s.mu.Unlock()
	for _, li := range s.LocalInstances() {
		cur, exists, err := s.mgr.RoleOf(li.ID)
		if err != nil {
			s.log.Warn("the role file of an instance is not valid; it is left as it is", "instance", li.ID, "error", err)
			continue
		}
		next := cur
		if cur.Group == instance.GroupUnknown || !exists {
			for _, r := range rows {
				if r.Host == host && r.Port == li.Port && r.Role == cur.Role {
					next.Group = r.Group
				}
			}
		}
		if exists && next == cur {
			continue
		}
		if err := s.mgr.WriteRole(li.ID, next); err != nil {
			s.log.Warn("writing the role file of an instance", "instance", li.ID, "error", err)
			continue
		}
		changed = append(changed, li.ID)
	}
	sort.Ints(changed)
	return changed
}

// reloadAll reloads every local instance that runs (a changed certificate, CA,
// revocation list or rule is read by all of them, standbys included).
func (s *Service) reloadAll(ctx context.Context) error {
	var first error
	for _, li := range s.LocalInstances() {
		if up, _ := s.mgr.Running(ctx, li.ID); up {
			if err := s.mgr.Reload(ctx, li.ID); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}

// ruleIDs are the instances that hold the rules and the mapped roles of this
// server: every writable instance. A standby gets them by SyncAccess from one of
// these.
func (s *Service) ruleIDs() []int { return s.WritableIDs() }

// ConnectID is the instance a signed-in role's connection goes to: the primary of
// the map group when this server runs it, else the first writable instance.
func (s *Service) ConnectID() int {
	if li, ok := s.PrimaryOf(0); ok && li.Role.Group == 0 {
		return li.ID
	}
	return s.WritableIDs()[0]
}

// AccessSourceID is the instance whose pg_hba.conf and pg_ident.conf the standbys
// of this server copy.
func (s *Service) AccessSourceID() int { return s.WritableIDs()[0] }

// portOf is the TCP port of a local instance.
func (s *Service) portOf(id int) int {
	for _, li := range s.LocalInstances() {
		if li.ID == id {
			return li.Port
		}
	}
	return s.cfg.PGPort
}

// writeIdentAll writes pg_ident.conf of every instance that holds the mapped
// roles (the map of the other servers is added by the manager).
func (s *Service) writeIdentAll(osUser string, roles []string) error {
	for _, id := range s.ruleIDs() {
		if err := s.mgr.WriteIdent(id, osUser, roles); err != nil {
			return err
		}
	}
	return nil
}

// stopStandbys stops every local instance that is not a primary (StopInstance; the orderly stop of the service does not use it) (a server stops
// its standbys first, so that nothing replicates from a primary that is going
// away), and returns the first error.
func (s *Service) stopStandbys(ctx context.Context) error {
	var first error
	for _, li := range s.LocalInstances() {
		if li.Role.Writable() {
			continue
		}
		if err := s.mgr.Stop(ctx, li.ID); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// startWritable starts every primary this server runs (the home instance when it
// is the only one). A primary whose group lease is not held is refused by the
// start gate (instance.ErrLeaseRequired): the lease manager starts it when it
// holds the lease; the others are still started.
func (s *Service) startWritable(ctx context.Context) error {
	var gated error
	for _, id := range s.WritableIDs() {
		if !s.mgr.Exists(id) {
			continue
		}
		if err := s.mgr.Start(ctx, id); err != nil {
			if errors.Is(err, instance.ErrLeaseRequired) {
				gated = err
				continue
			}
			if s.standbyStillStarting(ctx, id) {
				// pg_ctl gave up waiting and the standby runs on: it replays, or it lost the WAL it needs and the leader has it
				// copied again. A kingresd that ended here could never be asked to do that, and would start over for ever.
				s.log.Warn("the local standby does not accept connections yet; kingresd goes on", "instance", id, "reason", err)
				continue
			}
			return err
		}
	}
	return gated
}

// standbyStillStarting says whether directory id is a standby whose postmaster runs.
func (s *Service) standbyStillStarting(ctx context.Context, id int) bool {
	if !s.mgr.MustRole(id).IsStandby() {
		return false
	}
	up, err := s.mgr.Running(ctx, id)
	return err == nil && up
}

// SystemInstance is the instance SystemConn reads: the primary of the map group
// when this server runs it, else the home instance.
func (s *Service) SystemInstance() LocalInstance {
	if li, ok := s.PrimaryOf(0); ok && li.Role.Group == 0 {
		return li
	}
	for _, li := range s.LocalInstances() {
		if li.ID == NodeID {
			return li
		}
	}
	return LocalInstance{ID: NodeID, Port: s.cfg.PGPort, Role: instance.DefaultRole(NodeID)}
}

// GateInfo tells the start gate of the instance manager which group a directory
// is the primary of: primary is false for a standby, which the lease never holds back. An instance whose role file
// cannot be read is held back like a primary (it may be one). A primary whose role file names another group than the
// catalog gives for its port is judged as one of an unknown group (F2-06): any marker of any group holds it back.
func (s *Service) GateInfo(id int) (group int32, primary bool) {
	r := s.mgr.MustRole(id)
	if r.Writable() && r.Group != instance.GroupUnknown {
		if port := s.portOf(id); port != 0 {
			s.mu.Lock()
			for g, ps := range s.catalogPrimaries {
				if g != r.Group && slices.Contains(ps, port) {
					s.mu.Unlock()
					return instance.GroupUnknown, true
				}
			}
			s.mu.Unlock()
		}
	}
	return r.Group, !r.IsStandby() && !(r.Writable() && s.mgr.StandbySignal(id))
}

// RejectLdapRules turns the ldap rules of every instance that holds rules into reject rules in the file in force (and in the copy that a held instance keeps), without
// a database, and reloads the instances that changed (phase 16, design 4.3a A.9 (a)). It reports how many rules it changed.
func (s *Service) RejectLdapRules(ctx context.Context) (int, error) {
	total := 0
	var first error
	for _, id := range s.ruleIDs() {
		n, err := s.mgr.RejectLdap(id)
		if err != nil && first == nil {
			first = err
		}
		if n > 0 {
			total += n
			if up, _ := s.mgr.Running(ctx, id); up {
				if err := s.mgr.Reload(ctx, id); err != nil && first == nil {
					first = err
				}
			}
		}
	}
	return total, first
}

// HasLdapReject reports whether an ldap rule of this server is a reject rule that the check of the TLS made.
func (s *Service) HasLdapReject() bool {
	for _, id := range s.ruleIDs() {
		if s.mgr.HasLdapReject(id) {
			return true
		}
	}
	return false
}

// MapGroupCopyConn opens a connection to the copy of the map group's system database that this server keeps as a standby: a server that runs a standby of group 0 and
// no primary of it reads the system database there, and its home instance holds no rows of the tables that only the primary of the map group writes (the records of
// the credential store). ok is false when this server runs no such standby (or its copy is not finished); the caller then uses ServiceConn. A server that runs no
// instance of group 0 at all gets ok true and ErrNoMapGroupInstance: it has nothing to read, and the caller must not take the empty tables of its home instance for the
// records of the cluster.
func (s *Service) MapGroupCopyConn(ctx context.Context, db string) (c *pgx.Conn, ok bool, err error) {
	_, primary := s.PrimaryOf(0)
	route, li := routeMapGroup(s.LocalInstances(), primary)
	switch route {
	case routeCopy:
		c, err = s.ServiceConnAt(ctx, li.ID, li.Port, db)
		return c, true, err
	case routeNone:
		return nil, true, ErrNoMapGroupInstance
	}
	return nil, false, nil
}

// ErrNoMapGroupInstance is the answer of MapGroupCopyConn on a server that runs no instance of the map group at all (neither its primary nor a standby of it, and no
// instance whose group is still unknown): the system database of its home instance is the one of its own group and holds no record of the credential store, and there is
// no copy of the map group's system database on this server to read instead.
var ErrNoMapGroupInstance = errors.New("cluster: this server runs no instance of the map group")

type mapGroupRoute int

const (
	routeHome mapGroupRoute = iota // the system database as ServiceConn reaches it
	routeCopy                      // the finished standby of group 0 (the instance in the result)
	routeNone                      // no instance of group 0 on this server
)

// routeMapGroup decides where this server reads the system database of the map group from its instances. hasPrimary says that it runs the primary of group 0.
func routeMapGroup(lis []LocalInstance, hasPrimary bool) (mapGroupRoute, LocalInstance) {
	if hasPrimary || len(lis) == 0 {
		return routeHome, LocalInstance{}
	}
	uncertain := false
	for _, li := range lis {
		switch {
		case li.ID != NodeID && li.Role.Group == 0 && li.Role.IsStandby() && li.Port != 0 && !li.Unfinished:
			return routeCopy, li
		case li.Role.Group == 0, li.Role.Group == instance.GroupUnknown, li.Role.Role == instance.RoleUnknown, li.Unfinished:
			// an instance that is, or may be, of group 0 (an unfinished copy, a role file that cannot be read, a group the catalog has not told yet)
			uncertain = true
		}
	}
	if uncertain {
		return routeHome, LocalInstance{}
	}
	return routeNone, LocalInstance{}
}

// EachWritableSkippingMissing is EachWritable for a step that only acts where something exists: a primary that does not have database db (3D000) is skipped, and the
// instances that were skipped are returned, so that the caller can tell the operator. Any other error stops the walk.
func (s *Service) EachWritableSkippingMissing(ctx context.Context, db string, f func(c *pgx.Conn) error) (skipped []int, err error) {
	for _, id := range s.WritableIDs() {
		c, cerr := s.InstanceConn(ctx, id, db)
		if cerr != nil {
			var pe *pgconn.PgError
			if errors.As(cerr, &pe) && pe.Code == "3D000" {
				skipped = append(skipped, id)
				continue
			}
			return skipped, cerr
		}
		err = f(c)
		_ = c.Close(context.WithoutCancel(ctx))
		if err != nil {
			return skipped, err
		}
	}
	return skipped, nil
}

// AllLocalInstances is LocalInstances for a caller that draws a conclusion from what is missing: an error when the list may not be complete
// (instance.Manager.AllIDs).
func (s *Service) AllLocalInstances() ([]LocalInstance, error) {
	if !s.Enabled() {
		return nil, ErrDisabled
	}
	ids, err := s.mgr.AllIDs()
	if err != nil {
		return nil, err
	}
	var out []LocalInstance
	for _, id := range ids {
		out = append(out, LocalInstance{ID: id, Role: s.mgr.MustRole(id), Unfinished: s.mgr.CopyUnfinished(id), StandbySignal: s.mgr.StandbySignal(id)})
	}
	return out, nil
}
