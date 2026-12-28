// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restorestate

import (
	"encoding/json"
	"strings"
)

// What a marker forbids (design 13.3): while a restore is under way a task that changes the servers, the configuration or where the primaries run is not started and, if it
// was claimed, does not run. This is the first line of the fence (the exclusion rows KX013 to KX016 of the system database are the second: that database is the one that is
// replaced). The sets are the ones of the exclusion rows.
var (
	// serverChanging are the kinds that a restore of an instance or of a cluster refuses whatever their input says (KX014).
	serverChanging = map[string]bool{
		"server.add": true, "server.remove": true, "server.leave": true, "config.restart": true, "config.apply": true, "preload.update": true, "preload.check": true,
		"rebalance": true, "bucket.split": true, "networkAccess.apply": true, "schema.move": true, "wal.move": true, "cluster.upgrade": true, "cluster.upgrade.image": true,
	}
	// failoverKinds are refused while a cluster restore is under way, and while an instance restore is under way when the groups they concern include its group (KX016).
	failoverKinds = map[string]bool{"server.failover": true, "replication.restorePreferredPrimaries": true}
)

// Restoring says which kind of restore holds the marker the caller read: the kind of restore task whose name the refusal gives.
func (m Marker) restoreKind() string {
	if m.Scope == ScopeCluster {
		return "backup.restore.cluster"
	}
	return "backup.restore.instance"
}

// Refusal is what a marker says about a task of a kind: Refused is true when the task must not start or run here, and Other names the restore that holds it back.
type Refusal struct {
	Refused bool
	Other   string
}

// Forbids says whether the marker forbids a task of the kind with the input. A failover names the groups it concerns in the member `groups` of its input; none named means
// every group. The restore kinds and every kind that is not in the sets are never forbidden here.
func (m Marker) Forbids(kind string, input json.RawMessage) Refusal {
	switch {
	case strings.HasPrefix(kind, "backup."):
		return Refusal{}
	case serverChanging[kind]:
		return Refusal{Refused: true, Other: m.restoreKind()}
	case failoverKinds[kind]:
		if m.Scope == ScopeCluster {
			return Refusal{Refused: true, Other: m.restoreKind()}
		}
		var in struct {
			Groups []int `json:"groups"`
		}
		_ = json.Unmarshal(input, &in)
		if len(in.Groups) == 0 {
			return Refusal{Refused: true, Other: m.restoreKind()}
		}
		for _, g := range in.Groups {
			if m.Holds(g) {
				return Refusal{Refused: true, Other: m.restoreKind()}
			}
		}
	}
	return Refusal{}
}

// ForbidsTask reads the marker of this server now and says whether it forbids a task of the kind. A marker that cannot be read forbids the kinds that every scope forbids
// (it fails closed, as HoldsGroup does).
func ForbidsTask(dataDir, kind string, input json.RawMessage) Refusal {
	m, ok, err := ReadMarker(dataDir)
	if err != nil {
		return Marker{Scope: ScopeCluster, RestoreID: 1}.Forbids(kind, input)
	}
	if !ok {
		return Refusal{}
	}
	return m.Forbids(kind, input)
}
