// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradebackend

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
)

// The ports of the observer. Each reads one kind of fact from the real system (the system database, the databases of the cluster, the other servers, phase 8) and is implemented in
// cmd/kingresd; the observer below joins them and says which facts it could not read.

// CatalogPort reads the cluster's own records.
type CatalogPort interface {
	// Groups reads the shard groups: whether their databases commit synchronously, whether a ready standby exists and streams synchronously.
	Groups(ctx context.Context) ([]upgradesvc.GroupFacts, error)
	// FailoverRunning says whether a failover or a restore of the preferred primaries is unfinished.
	FailoverRunning(ctx context.Context) (bool, error)
	// LeaseLost says whether an alert of a lost lease is open.
	LeaseLost(ctx context.Context) (bool, error)
	// CriticalAlerts counts the open alerts of severity critical.
	CriticalAlerts(ctx context.Context) (int, error)
	// ActiveTaskKinds lists the kinds of the unfinished tasks.
	ActiveTaskKinds(ctx context.Context) ([]string, error)
}

// DatabasePort reads the databases of the cluster.
type DatabasePort interface {
	Databases(ctx context.Context) ([]string, error)
	// CheckCluster returns the lines of kingres.check_cluster() of the database (each is a problem), or an error when it cannot be run.
	CheckCluster(ctx context.Context, db string) ([]string, error)
	// Extensions lists the KingresDB extensions installed in the database with their versions.
	Extensions(ctx context.Context, db string) ([]upgradesvc.ExtensionFacts, error)
}

// VisibilityPort reads and changes the atomic visibility modes of phase 8. A tree without phase 8 has none, and its port says so by answering an empty list.
type VisibilityPort interface {
	Modes(ctx context.Context) ([]upgradesvc.VisibilityDB, error)
	// SetOff records the modes above off durably and sets them off; Restore sets the recorded ones back and returns the databases it could not restore.
	SetOff(ctx context.Context) error
	Restore(ctx context.Context) ([]string, error)
}

// ServerPort reads one other server directly.
type ServerPort interface {
	// Flags says whether the service and the instances of the server run, and whether it was stopped on purpose.
	Flags(ctx context.Context, server string) (ServerFlags, error)
	// Instances reads what the wait step needs of a server: every instance running, every standby on it streaming and in the synchronous set where the durability requires it
	// (and the standby of its own group on the next server), the leases held.
	Instances(ctx context.Context, server string) (InstanceHealth, error)
}

// InstanceHealth is the part of the health of a server that only the cluster's records and the instance manager can say.
type InstanceHealth struct {
	InstancesRunning, StandbysInSync, LeasesHeld bool
	Detail                                       string
}

// ClusterObserver is the Observer: it joins the ports. A port that is nil is a fact that is not read, and is named in Unread.
type ClusterObserver struct {
	Catalog    CatalogPort
	Databases  DatabasePort
	Visibility VisibilityPort
	Servers    ServerPort
	Members    Members
	// InternalVersion and SysdbReadableMax are the constants of the installed code.
	InternalVersion  string
	SysdbReadableMax int
	// Release loads the signed release (for the extension versions of the final check).
	Release func(ctx context.Context, version string) (Release, error)
}

var _ Observer = ClusterObserver{}

// Cluster reads the facts of the preflight.
func (o ClusterObserver) Cluster(ctx context.Context) (ClusterFacts, error) {
	f := ClusterFacts{InternalVersion: o.InternalVersion, SysdbReadableMax: o.SysdbReadableMax, Servers: map[string]ServerFlags{}}
	unread := func(what string) { f.Unread = append(f.Unread, what) }
	if o.Catalog == nil {
		unread("the groups, their standbys, the failover and lease state, the alerts and the unfinished tasks")
	} else {
		var err error
		if f.Groups, err = o.Catalog.Groups(ctx); err != nil {
			return f, fmt.Errorf("the groups: %w", err)
		}
		if f.FailoverRunning, err = o.Catalog.FailoverRunning(ctx); err != nil {
			return f, fmt.Errorf("the failover state: %w", err)
		}
		if f.LeaseLost, err = o.Catalog.LeaseLost(ctx); err != nil {
			return f, fmt.Errorf("the leases: %w", err)
		}
		if f.CriticalAlerts, err = o.Catalog.CriticalAlerts(ctx); err != nil {
			return f, fmt.Errorf("the alerts: %w", err)
		}
		if f.ActiveTaskKinds, err = o.Catalog.ActiveTaskKinds(ctx); err != nil {
			return f, fmt.Errorf("the unfinished tasks: %w", err)
		}
		for _, k := range f.ActiveTaskKinds {
			if strings.HasPrefix(k, "ledger.key.") {
				f.KeyOpRunning = true
			}
		}
	}
	if o.Databases == nil {
		unread("check_cluster() and the extensions of each database")
	} else {
		dbs, err := o.Databases.Databases(ctx)
		if err != nil {
			return f, fmt.Errorf("the databases: %w", err)
		}
		for _, db := range dbs {
			lines, err := o.Databases.CheckCluster(ctx, db)
			if err != nil {
				// a database that cannot be checked is a database that is not clean
				f.CheckClusterBad = append(f.CheckClusterBad, db+" (check_cluster() could not run: "+err.Error()+")")
			} else if len(lines) > 0 {
				f.CheckClusterBad = append(f.CheckClusterBad, db+" ("+strings.Join(lines, "; ")+")")
			}
			exts, err := o.Databases.Extensions(ctx, db)
			if err != nil {
				return f, fmt.Errorf("the extensions of %s: %w", db, err)
			}
			f.Extensions = append(f.Extensions, exts...)
		}
	}
	if o.Visibility == nil {
		unread("the atomic visibility modes")
	} else {
		var err error
		if f.Visibility, err = o.Visibility.Modes(ctx); err != nil {
			return f, fmt.Errorf("the visibility modes: %w", err)
		}
	}
	if o.Servers == nil || o.Members == nil {
		unread("the service state of the servers")
	} else {
		members, err := o.Members.Servers(ctx)
		if err != nil {
			return f, err
		}
		for _, m := range members {
			if !m.Reachable {
				continue // P1 names it
			}
			fl, err := o.Servers.Flags(ctx, m.ID)
			if err != nil {
				return f, fmt.Errorf("server %s: %w", m.ID, err)
			}
			f.Servers[m.ID] = fl
		}
	}
	return f, nil
}

// Health reads one server directly: reachable and at the target by its own kingresd, the rest by the port.
func (o ClusterObserver) Health(ctx context.Context, server, target string) (clusterupgrade.Health, error) {
	members, err := o.Members.Servers(ctx)
	if err != nil {
		return clusterupgrade.Health{}, err
	}
	h := clusterupgrade.Health{Detail: "the server is not a member"}
	for _, m := range members {
		if m.ID != server {
			continue
		}
		h = clusterupgrade.Health{Reachable: m.Reachable, VersionIsTarget: m.Version == target}
		if !m.Reachable {
			h.Detail = "the kingresd of the server does not answer"
			return h, nil
		}
		if !h.VersionIsTarget {
			h.Detail = "the kingresd of the server reports " + m.Version + ", not " + target
		}
	}
	if !h.Reachable || o.Servers == nil {
		return h, nil
	}
	fl, err := o.Servers.Flags(ctx, server)
	if err != nil {
		return h, err
	}
	if fl.StoppedOnPurpose {
		h.StoppedOnPurpose = true
		h.Detail = "the server was stopped on purpose"
		return h, nil
	}
	ih, err := o.Servers.Instances(ctx, server)
	if err != nil {
		return h, err
	}
	h.InstancesRunning, h.StandbysInSync, h.LeasesHeld = ih.InstancesRunning, ih.StandbysInSync, ih.LeasesHeld
	if ih.Detail != "" {
		h.Detail = ih.Detail
	}
	return h, nil
}

// FinalCheck reads the whole cluster directly: every member at the target, check_cluster() clean in every database, every extension at the version of the release, every
// instance and standby healthy. The error lists what is wrong.
func (o ClusterObserver) FinalCheck(ctx context.Context, in clusterupgrade.Input) error {
	return o.Consistency(ctx, in.Version, nil)
}

// Consistency is the final check of a version, without the servers named in skip (a clear by hand leaves out the servers that never return).
func (o ClusterObserver) Consistency(ctx context.Context, version string, skip []string) error {
	in := clusterupgrade.Input{Version: version}
	left := map[string]bool{}
	for _, s := range skip {
		left[s] = true
	}
	var bad []string
	var rebuilding []string // servers whose only gap is a standby that the leader is still rebuilding
	members, err := o.Members.Servers(ctx)
	if err != nil {
		return err
	}
	for _, m := range members {
		if left[m.ID] {
			continue
		}
		h, err := o.Health(ctx, m.ID, in.Version)
		switch {
		case err != nil:
			bad = append(bad, m.ID+": "+err.Error())
		case !h.Ready() && h.Reachable && h.InstancesRunning && h.VersionIsTarget && h.LeasesHeld && !h.StandbysInSync:
			rebuilding = append(rebuilding, m.ID+" is not ready: "+h.Detail)
		case !h.Ready():
			bad = append(bad, m.ID+" is not ready: "+h.Detail)
		}
	}
	if o.Databases != nil {
		var rel *Release
		if o.Release != nil {
			if r, err := o.Release(ctx, in.Version); err == nil {
				rel = &r
			} else {
				bad = append(bad, "the release cannot be read: "+err.Error())
			}
		}
		dbs, err := o.Databases.Databases(ctx)
		if err != nil {
			return err
		}
		for _, db := range dbs {
			lines, err := o.Databases.CheckCluster(ctx, db)
			switch {
			case err != nil:
				bad = append(bad, db+": check_cluster() could not run: "+err.Error())
			case len(lines) > 0:
				bad = append(bad, db+": check_cluster() reports "+strings.Join(lines, "; "))
			}
			if rel == nil {
				continue
			}
			exts, err := o.Databases.Extensions(ctx, db)
			if err != nil {
				bad = append(bad, db+": the extensions cannot be read: "+err.Error())
				continue
			}
			for _, e := range exts {
				if want, ok := rel.Manifest.Extensions[e.Name]; ok && want.DefaultVersion != e.Version {
					bad = append(bad, fmt.Sprintf("%s: %s is at %s, the release has %s", db, e.Name, e.Version, want.DefaultVersion))
				}
			}
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		sort.Strings(rebuilding)
		return fmt.Errorf("the final check found: %s", strings.Join(append(bad, rebuilding...), "; "))
	}
	if len(rebuilding) > 0 {
		sort.Strings(rebuilding)
		var ids []string
		for _, r := range rebuilding {
			ids = append(ids, strings.SplitN(r, " ", 2)[0])
		}
		return &clusterupgrade.StandbysRebuilding{Servers: ids, Detail: "the final check found: " + strings.Join(rebuilding, "; ")}
	}
	return nil
}
