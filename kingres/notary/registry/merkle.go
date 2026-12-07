// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package registry

import (
	"crypto/sha256"
	"errors"
	"math/bits"
)

// Hash is a SHA-256 digest.
type Hash = [32]byte

// The Merkle tree of RFC 6962 / RFC 9162 (SHA-256, 0x00 for leaves and 0x01 for nodes). The registry's state hash is the root of such a
// tree over the records of the state, and an inclusion proof is the path of RFC 9162 section 2.1.3. It is the same tree the checkpoints of
// the ledger use, written again here so that the package has nothing to import for it.

// LeafHash is the hash of a leaf.
func LeafHash(data []byte) Hash {
	h := sha256.New()
	h.Write([]byte{0})
	h.Write(data)
	var out Hash
	h.Sum(out[:0])
	return out
}

// NodeHash is the hash of an inner node.
func NodeHash(l, r Hash) Hash {
	h := sha256.New()
	h.Write([]byte{1})
	h.Write(l[:])
	h.Write(r[:])
	var out Hash
	h.Sum(out[:0])
	return out
}

// EmptyRoot is the root of the empty tree.
func EmptyRoot() Hash { return sha256.Sum256(nil) }

// split is the largest power of two below n (n >= 2).
func split(n int) int { return 1 << (bits.Len(uint(n-1)) - 1) }

// Root is the root over leaf hashes.
func Root(leaves []Hash) Hash {
	switch len(leaves) {
	case 0:
		return EmptyRoot()
	case 1:
		return leaves[0]
	}
	k := split(len(leaves))
	return NodeHash(Root(leaves[:k]), Root(leaves[k:]))
}

// InclusionPath is the audit path of the leaf at index m in the tree over leaves.
func InclusionPath(m int, leaves []Hash) ([]Hash, error) {
	if m < 0 || m >= len(leaves) {
		return nil, errors.New("leaf index out of range")
	}
	if len(leaves) == 1 {
		return nil, nil
	}
	k := split(len(leaves))
	if m < k {
		p, err := InclusionPath(m, leaves[:k])
		return append(p, Root(leaves[k:])), err
	}
	p, err := InclusionPath(m-k, leaves[k:])
	return append(p, Root(leaves[:k])), err
}

// ConsistencyProof is the proof that the tree of the first m leaves is a prefix of the tree over all of them (RFC 9162 2.1.4.1).
func ConsistencyProof(m int, leaves []Hash) ([]Hash, error) {
	n := len(leaves)
	if m < 0 || m > n {
		return nil, errors.New("consistency proof: size out of range")
	}
	if m == 0 || m == n {
		return nil, nil
	}
	return subProof(m, leaves, true), nil
}

func subProof(m int, leaves []Hash, complete bool) []Hash {
	n := len(leaves)
	if m == n {
		if complete {
			return nil
		}
		return []Hash{Root(leaves)}
	}
	k := split(n)
	if m <= k {
		return append(subProof(m, leaves[:k], complete), Root(leaves[k:]))
	}
	return append(subProof(m-k, leaves[k:], false), Root(leaves[:k]))
}

// VerifyInclusion checks that leaf is at index in the tree of size whose root is root, given the audit path (RFC 9162 2.1.3.2).
func VerifyInclusion(leaf Hash, index, size uint64, path []Hash, root Hash) error {
	if index >= size {
		return errors.New("inclusion proof: index is not below the size")
	}
	fn, sn := index, size-1
	r := leaf
	for _, p := range path {
		if sn == 0 {
			return errors.New("inclusion proof: the path is longer than the tree is deep")
		}
		if fn&1 == 1 || fn == sn {
			r = NodeHash(p, r)
			if fn&1 == 0 {
				for fn&1 == 0 && fn != 0 {
					fn >>= 1
					sn >>= 1
				}
			}
		} else {
			r = NodeHash(r, p)
		}
		fn >>= 1
		sn >>= 1
	}
	if sn != 0 {
		return errors.New("inclusion proof: the path is shorter than the tree is deep")
	}
	if r != root {
		return errors.New("inclusion proof: the root does not match")
	}
	return nil
}
