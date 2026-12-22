// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"strings"
	"sync"
)

// Cluster-unique names of a mirror at its source (ADR 0086, decision 8). Two clusters that mirror one source must never choose the same slot, publication or MySQL replica id.
// A mirror made before the upgrade to 0.6.0 keeps its old names (they exist at its source): the boundary is the first mirror id that takes the new ones (kingres_cp.cdc_naming,
// migration 0063). Until the cluster id and the boundary are known (SetNaming), every mirror takes the old names, which is what a test with no cluster expects.

var naming struct {
	mu          sync.RWMutex
	clusterID   func() string
	firstUnique func() (int64, bool)
}

// SetNaming gives the source of the cluster id and of the boundary; firstUnique answers false while the boundary cannot be read (the old names are then used, which is only
// ever wrong for a mirror that is not made yet, and no mirror is made or started before the record is readable).
func SetNaming(clusterID func() string, firstUnique func() (int64, bool)) {
	naming.mu.Lock()
	defer naming.mu.Unlock()
	naming.clusterID, naming.firstUnique = clusterID, firstUnique
}

// ClusterTag is the first eight hex digits of the cluster id (a UUID): the part of the slot name that differs between clusters. "" when the id is not a UUID.
func ClusterTag(clusterID string) string {
	h := strings.ToLower(strings.ReplaceAll(clusterID, "-", ""))
	if len(h) != 32 {
		return ""
	}
	for _, c := range h {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return ""
		}
	}
	return h[:8]
}

// current returns the cluster id and whether mirror id takes the cluster-unique names.
func current(mirrorID int64) (clusterID string, unique bool) {
	naming.mu.RLock()
	cid, fu := naming.clusterID, naming.firstUnique
	naming.mu.RUnlock()
	if cid == nil || fu == nil {
		return "", false
	}
	id := cid()
	if ClusterTag(id) == "" {
		return "", false
	}
	first, ok := fu()
	if !ok || mirrorID < first {
		return "", false
	}
	return id, true
}

// SlotName is the name of the replication slot and of the publication of a mirror on its PostgreSQL source (one name for both: they are made and dropped together, and the
// mirror's record names them in kingres_cp.cdc_mirror_object before they are made, as phase 24's R13): kingres_cdc_<cluster tag>_<mirror id>, or kingres_cdc_<mirror id> for a
// mirror made before 0.6.0.
func SlotName(mirrorID int64) string {
	if cid, ok := current(mirrorID); ok {
		return fmt.Sprintf("kingres_cdc_%s_%d", ClusterTag(cid), mirrorID)
	}
	return fmt.Sprintf("kingres_cdc_%d", mirrorID)
}

// The replica ids of the binlog readers of MySQL and MariaDB are 32-bit; two readers with one id disconnect each other. The old ones are 4000000000 + mirror id (mirror ids are
// small), the derived ones are in [DerivedReplicaMin, DerivedReplicaMin + DerivedReplicaSpan).
const (
	LegacyReplicaBase  = 4_000_000_000
	DerivedReplicaMin  = 4_000_100_000
	DerivedReplicaSpan = 294_000_000
)

// ReplicaID is the replica (server) id of a mirror's binlog reader: LegacyReplicaBase + id for a mirror made before 0.6.0, else a number derived from the cluster id and the
// mirror id (a hash, so that two clusters differ with all but a chance of one in about the span).
func ReplicaID(mirrorID int64) int64 {
	cid, ok := current(mirrorID)
	if !ok {
		return LegacyReplicaBase + mirrorID
	}
	return DerivedReplicaID(cid, mirrorID)
}

// DerivedReplicaID is the derived replica id of a mirror of a cluster.
func DerivedReplicaID(clusterID string, mirrorID int64) int64 {
	sum := sha256.Sum256([]byte(fmt.Sprintf("kingres-cdc-replica/1\x00%s\x00%d", strings.ToLower(clusterID), mirrorID)))
	return DerivedReplicaMin + int64(binary.BigEndian.Uint64(sum[:8])%DerivedReplicaSpan)
}
