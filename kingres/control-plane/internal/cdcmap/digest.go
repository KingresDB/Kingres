// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcmap

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
)

// RowDigest is the digest of one row (design section 6, "One canonical form for both engines"): the first 8 bytes of SHA-256 over, for each mirrored column in the
// descriptor's order, a byte 0 for NULL or a byte 1, four bytes of length and the UTF-8 canonical text of the column's family. The values must already be canonical
// (Canon) and mapped (Mapping.Convert); a nil entry is NULL. The result is read as a big-endian number.
func RowDigest(values []*string) uint64 {
	h := sha256.New()
	var n [4]byte
	for _, v := range values {
		if v == nil {
			h.Write([]byte{0})
			continue
		}
		h.Write([]byte{1})
		binary.BigEndian.PutUint32(n[:], uint32(len(*v)))
		h.Write(n[:])
		h.Write([]byte(*v))
	}
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return binary.BigEndian.Uint64(sum[:8])
}

// TableDigest is the order-independent digest of a table: the number of rows, the sum of the row digests modulo 2^64 and their xor, so that the order of the rows does
// not matter and a difference in the rows moves two numbers. The zero value is the digest of an empty table.
type TableDigest struct {
	Rows uint64
	Sum  uint64
	Xor  uint64
}

// Add adds one row.
func (d *TableDigest) Add(row uint64) {
	d.Rows++
	d.Sum += row
	d.Xor ^= row
}

// AddValues adds the row made of values.
func (d *TableDigest) AddValues(values []*string) { d.Add(RowDigest(values)) }

// Merge adds the digest of another part of the same table (tables are read in parallel by ranges). Parts must not overlap.
func (d *TableDigest) Merge(o TableDigest) {
	d.Rows += o.Rows
	d.Sum += o.Sum
	d.Xor ^= o.Xor
}

// Equal reports whether two digests are the same.
func (d TableDigest) Equal(o TableDigest) bool { return d == o }

// String is the text form that the report prints and the plan's digest covers.
func (d TableDigest) String() string {
	return fmt.Sprintf("%d:%016x:%016x", d.Rows, d.Sum, d.Xor)
}

// Difference names the kind of a difference between the source side and the target side of a table (never a value): the strongest evidence first.
type Difference string

// The kinds of difference (the 422 verification_failed names one of them).
const (
	DiffNone     Difference = ""
	DiffCount    Difference = "count"
	DiffKeys     Difference = "keys"
	DiffChecksum Difference = "checksum"
)

// VerifyLevel is a level of the verification (design section 6 (c)).
type VerifyLevel string

// The levels. There is no level that skips the check.
const (
	LevelCounts    VerifyLevel = "counts"
	LevelKeys      VerifyLevel = "keys"
	LevelChecksums VerifyLevel = "checksums"
)

// Valid reports whether l is a level.
func (l VerifyLevel) Valid() bool { return l == LevelCounts || l == LevelKeys || l == LevelChecksums }

// ErrNoVerifyLevel is returned for a level that is not one of the three.
var ErrNoVerifyLevel = errors.New("verification level must be counts, keys or checksums")

// Compare compares the two sides of one table at a level. For counts only the row numbers are compared; for keys, `src` and `dst` are the digests over the key columns;
// for checksums they are the digests over every mirrored column (the counts are compared first in both).
func Compare(level VerifyLevel, src, dst TableDigest) (Difference, error) {
	if !level.Valid() {
		return DiffNone, ErrNoVerifyLevel
	}
	if src.Rows != dst.Rows {
		return DiffCount, nil
	}
	if level == LevelCounts {
		return DiffNone, nil
	}
	if src.Sum != dst.Sum || src.Xor != dst.Xor {
		if level == LevelKeys {
			return DiffKeys, nil
		}
		return DiffChecksum, nil
	}
	return DiffNone, nil
}
