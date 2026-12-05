// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package walcheck

// InstanceNeed is what one instance of a server may keep in the shared WAL device.
type InstanceNeed struct {
	// MaxWalSizeBytes and WalKeepSizeBytes are the settings in force (or about to be written) of the instance.
	MaxWalSizeBytes, WalKeepSizeBytes int64
	// Standbys is the number of standbys of the group of the instance: each physical slot may retain up to SlotLimitBytes before the agent drops it.
	Standbys int
}

// AllowanceFunc is the WAL allowance of other features per instance (design section 17): zero in 0.3.0; a later phase adds a term for its own feature
// and refuses to switch itself on when the term does not fit the device.
type AllowanceFunc func(instance int) int64

// SumAllowances composes the terms of the features that keep WAL (backup, live transfer, ...) into one AllowanceFunc: the allowances of an instance are added, never replaced
// (design section 17). A nil term adds nothing, and no term at all gives nil. This is the one place where the terms of the phases meet; a phase adds its term to the list that
// kingresd passes to ops.SumWalAllowances, and does not set the allowance of the size check itself.
func SumAllowances(terms ...AllowanceFunc) AllowanceFunc {
	var live []AllowanceFunc
	for _, t := range terms {
		if t != nil {
			live = append(live, t)
		}
	}
	switch len(live) {
	case 0:
		return nil
	case 1:
		return live[0]
	}
	return func(instance int) int64 {
		var n int64
		for _, t := range live {
			n += t(instance)
		}
		return n
	}
}

// NeedBytes is the size the WAL device of a server needs: the sum over its instances of max_wal_size, wal_keep_size, the slot retention of the
// standbys of the group and the allowance of other features, plus one max_wal_size as the margin for the logical slot of a bucket move.
func NeedBytes(instances []InstanceNeed, slotLimitBytes int64, allowance AllowanceFunc) int64 {
	var sum, margin int64
	for i, in := range instances {
		sum += in.MaxWalSizeBytes + in.WalKeepSizeBytes + int64(in.Standbys)*slotLimitBytes
		if allowance != nil {
			sum += allowance(i)
		}
		if in.MaxWalSizeBytes > margin {
			margin = in.MaxWalSizeBytes
		}
	}
	return sum + margin
}
