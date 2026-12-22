// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnaming

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// Cluster-unique names of a mirror at its source (ADR 0086, decision 8). Two clusters that mirror one source must never choose the same slot, publication or MySQL replica id.
// The names are a stored fact of the mirror: they are chosen once, when the mirror is created, from the cluster id (NewNames), and written in the mirror's row (name_tag and
// replica_id of kingres_cp.cdc_mirror, migration 0063). A mirror that has no tag (made before 0.6.0) keeps the old names. Every later use reads the stored choice: the store of
// records calls Remember each time it reads a mirror, so SlotName and ReplicaID, which take the mirror id, find it. An id that was never read gets the old names, which only a
// test can reach: no task or request names a mirror it has not read.

var naming struct {
	mu        sync.RWMutex
	clusterID func() string
	byMirror  map[int64]stored
}

type stored struct {
	tag     string
	replica int64
}

// ErrNamingUnavailable is returned when the cluster id is not known (yet): a mirror is not created then, and the request can be repeated.
var ErrNamingUnavailable = errors.New("the cluster id is not known yet, so the names of a new mirror at its source cannot be chosen")

// SetNaming gives the source of the cluster id. nil (the default) means that no cluster id is used: a new mirror takes the old names (tests, a build without a cluster).
func SetNaming(clusterID func() string) {
	naming.mu.Lock()
	defer naming.mu.Unlock()
	naming.clusterID = clusterID
	naming.byMirror = nil
}

// Remember records the stored names of a mirror (tag "" and replica 0: the old names).
func Remember(mirrorID int64, tag string, replica int64) {
	naming.mu.Lock()
	defer naming.mu.Unlock()
	if naming.byMirror == nil {
		naming.byMirror = map[int64]stored{}
	}
	naming.byMirror[mirrorID] = stored{tag, replica}
}

// Forget drops what is remembered of a mirror (it was deleted).
func Forget(mirrorID int64) {
	naming.mu.Lock()
	defer naming.mu.Unlock()
	delete(naming.byMirror, mirrorID)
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

// NewNames chooses the names of a new mirror: the tag and the replica id. With no source of the cluster id set it answers the old names ("", 0, nil); with one set and no valid
// cluster id it answers ErrNamingUnavailable, and the mirror is not made.
func NewNames(mirrorID int64) (tag string, replica int64, err error) {
	naming.mu.RLock()
	cid := naming.clusterID
	naming.mu.RUnlock()
	if cid == nil {
		return "", 0, nil
	}
	id := cid()
	tag = ClusterTag(id)
	if tag == "" {
		return "", 0, ErrNamingUnavailable
	}
	return tag, DerivedReplicaID(id, mirrorID), nil
}

// ValidTag says whether a cluster id can name mirrors; used before a mirror row is inserted.
func ValidTag() error {
	naming.mu.RLock()
	cid := naming.clusterID
	naming.mu.RUnlock()
	if cid != nil && ClusterTag(cid()) == "" {
		return ErrNamingUnavailable
	}
	return nil
}

func lookup(mirrorID int64) stored {
	naming.mu.RLock()
	defer naming.mu.RUnlock()
	return naming.byMirror[mirrorID]
}

// SlotName is the name of the replication slot and of the publication of a mirror on its PostgreSQL source (one name for both: they are made and dropped together, and the
// mirror's record names them in kingres_cp.cdc_mirror_object before they are made, as phase 24's R13): kingres_cdc_<tag>_<mirror id>, or kingres_cdc_<mirror id> for a mirror
// made before 0.6.0.
func SlotName(mirrorID int64) string {
	if s := lookup(mirrorID); s.tag != "" {
		return fmt.Sprintf("kingres_cdc_%s_%d", s.tag, mirrorID)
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

// ReplicaID is the replica (server) id of a mirror's binlog reader: the stored one, or LegacyReplicaBase + id for a mirror made before 0.6.0.
func ReplicaID(mirrorID int64) int64 {
	if s := lookup(mirrorID); s.replica > 0 {
		return s.replica
	}
	return LegacyReplicaBase + mirrorID
}

// DerivedReplicaID is the derived replica id of a mirror of a cluster (a hash, so that two clusters differ with all but a chance of one in about the span).
func DerivedReplicaID(clusterID string, mirrorID int64) int64 {
	sum := sha256.Sum256([]byte(fmt.Sprintf("kingres-cdc-replica/1\x00%s\x00%d", strings.ToLower(clusterID), mirrorID)))
	return DerivedReplicaMin + int64(binary.BigEndian.Uint64(sum[:8])%DerivedReplicaSpan)
}
