// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"sort"
)

// A failover leaves out the private database of an incoming transfer, as that of an import (dbimport_catalog.go): after a failover or a switchover of a shard group the
// private catalog still names the old primary. The transfer must not write through such a catalog and must not give the database its final name with it.

// MovedPrimary is a primary of a private catalog that is not a primary of the cluster any more.
type MovedPrimary struct {
	Group    int32  // the shard group, in the numbering of the cluster; -1 when the cluster does not know the old server
	Old, New string // host:port; New is empty when the cluster names no primary for the group
}

// movedPrimaries compares the primaries by host and port. Flags and weights are not compared: they do not decide where a write goes.
func movedPrimaries(private, system []catalogNode) []MovedPrimary {
	if len(system) == 0 {
		return nil
	}
	sys := map[string]catalogNode{}
	primaryOf := map[int32]string{}
	for _, n := range system {
		sys[n.addr()] = n
		if n.Role == "primary" {
			primaryOf[n.Group] = n.addr()
		}
	}
	var out []MovedPrimary
	for _, n := range private {
		if n.Role != "primary" {
			continue
		}
		s, ok := sys[n.addr()]
		switch {
		case !ok:
			out = append(out, MovedPrimary{Group: -1, Old: n.addr()})
		case s.Role != "primary":
			out = append(out, MovedPrimary{Group: s.Group, Old: n.addr(), New: primaryOf[s.Group]})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Old < out[j].Old })
	return out
}

// IncomingPrimaries says which primaries of the private catalog of an incoming transfer the cluster has moved, and whether a failover or a planned switchover is not
// over (a standby that is promoted before the system catalog says so would pass the comparison).
func (o *Ops) IncomingPrimaries(ctx context.Context, priv string) (moved []MovedPrimary, failover bool, err error) {
	b, err := o.readBothCatalogs(ctx, priv)
	if err != nil || !b.hasPrivate || !b.hasSystem {
		return nil, false, err
	}
	return movedPrimaries(b.private, b.system), b.failovers > 0, nil
}
