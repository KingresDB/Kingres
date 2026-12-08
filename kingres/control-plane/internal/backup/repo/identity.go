// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// FormatVersion is the version of the layout of this file. A repository of a higher version is refused: a reader that does not know it must not write.
const FormatVersion = 1

// Identity is the content of kingres-repository.json: it binds a repository to one cluster (design 8.1, R5). It holds no key, only the id of the key.
type Identity struct {
	Format    int       `json:"format"`
	ClusterID string    `json:"clusterId"`
	CreatedAt time.Time `json:"createdAt"`
	KeyID     string    `json:"keyId,omitempty"`
}

// Errors of the identity check.
var (
	// ErrBelongsToAnotherCluster is the problem code repository_belongs_to_another_cluster: the repository carries the identity of a different cluster.
	ErrBelongsToAnotherCluster = errors.New("repository_belongs_to_another_cluster")
	// ErrNotEmptyNoIdentity means the root holds objects but no identity file: it is not a repository of this product and nothing is written to it.
	ErrNotEmptyNoIdentity = errors.New("the repository path holds files but no identity file")
	// ErrIdentityUnreadable means the identity file is there and cannot be understood (damaged, or of a newer format).
	ErrIdentityUnreadable = errors.New("the identity file of the repository cannot be read")
)

// ReadIdentity reads the identity file; ErrNotExist when there is none.
func ReadIdentity(ctx context.Context, s Store) (Identity, error) {
	rc, _, err := s.Get(ctx, IdentityKey)
	if err != nil {
		return Identity{}, err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, 1<<16))
	if err != nil {
		return Identity{}, err
	}
	var id Identity
	if err := json.Unmarshal(b, &id); err != nil || id.ClusterID == "" || id.Format < 1 {
		return Identity{}, fmt.Errorf("%w: %v", ErrIdentityUnreadable, err)
	}
	if id.Format > FormatVersion {
		return Identity{}, fmt.Errorf("%w: format %d is newer than this version knows (%d)", ErrIdentityUnreadable, id.Format, FormatVersion)
	}
	return id, nil
}

// Adopt makes sure the repository belongs to the cluster clusterID before anything else is written to it (design 8.1):
//
//   - no identity file and an empty root: the identity is written (with IfAbsent, so that two clusters that adopt the same empty path at the same time cannot both
//     win: the second one reads the first one's file and is refused) and the repository is adopted;
//   - an identity file with this cluster's id: accepted, whatever else it holds;
//   - any other identity: refused with ErrBelongsToAnotherCluster, nothing is written;
//   - no identity file and a root that holds objects: refused with ErrNotEmptyNoIdentity.
//
// It returns the identity that is now in the repository.
func Adopt(ctx context.Context, s Store, clusterID, keyID string) (Identity, error) {
	if clusterID == "" {
		return Identity{}, errors.New("adopting a repository needs the id of the cluster")
	}
	id, err := ReadIdentity(ctx, s)
	switch {
	case err == nil:
		if id.ClusterID != clusterID {
			return Identity{}, fmt.Errorf("%w: the identity file names another cluster", ErrBelongsToAnotherCluster)
		}
		return id, nil
	case !errors.Is(err, ErrNotExist):
		return Identity{}, err
	}
	top, err := s.Children(ctx, "")
	if err != nil {
		return Identity{}, err
	}
	if len(top) > 0 {
		// another adopter may have written its identity file between the two reads: its file decides
		if again, rerr := ReadIdentity(ctx, s); rerr == nil {
			if again.ClusterID != clusterID {
				return Identity{}, fmt.Errorf("%w: the identity file names another cluster", ErrBelongsToAnotherCluster)
			}
			return again, nil
		}
		return Identity{}, fmt.Errorf("%w (%d entries at the top)", ErrNotEmptyNoIdentity, len(top))
	}
	n := Identity{Format: FormatVersion, ClusterID: clusterID, CreatedAt: time.Now().UTC().Truncate(time.Second), KeyID: keyID}
	b, _ := json.MarshalIndent(n, "", "  ")
	if _, err := s.Put(ctx, IdentityKey, bytes.NewReader(b), PutOptions{IfAbsent: true}); err != nil {
		if errors.Is(err, ErrExist) {
			// another adopter was first: its file decides (it may be between the claim and the publication of its file: it is waited for a moment)
			again, rerr := ReadIdentity(ctx, s)
			for i := 0; i < 50 && errors.Is(rerr, ErrNotExist); i++ {
				select {
				case <-ctx.Done():
					return Identity{}, ctx.Err()
				case <-time.After(100 * time.Millisecond):
				}
				again, rerr = ReadIdentity(ctx, s)
			}
			if rerr != nil {
				return Identity{}, rerr
			}
			if again.ClusterID != clusterID {
				return Identity{}, fmt.Errorf("%w: the identity file names another cluster", ErrBelongsToAnotherCluster)
			}
			return again, nil
		}
		return Identity{}, err
	}
	return n, nil
}
