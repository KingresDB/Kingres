// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgconfig

import (
	"context"
	"fmt"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
)

// The warning of the Configuration push about the WAL device (phase 20, design section 17): the instances of a server share one WAL device, so a value of
// max_wal_size or wal_keep_size that makes the sum larger than the device is a warning (never a refusal: the push is the administrator's, and the figure
// is the one the size check of the setup uses, so that both say the same; the allowance of the features that keep WAL, backup among them, is in it).

// WarnWalDeviceTooSmall is the code of that warning.
const WarnWalDeviceTooSmall = "config_wal_device_too_small"

// WalDeviceFacts is what a server says of its WAL device: the bytes free, how many instances keep their WAL there and how many of them are the primary of a
// group that has a standby (a physical slot may retain up to SlotLimitBytes of the primary's WAL).
type WalDeviceFacts struct {
	FreeBytes int64
	Instances int
	Standbys  int
	// AllowanceBytes is the WAL that other features may hold on the device (phase 24: the slots of live transfers), added to the need as the setup check adds it.
	AllowanceBytes int64
}

// WalDeviceReader reads the facts of the WAL device of a server; ok is false for a server that has no WAL root (no instance of it keeps its WAL there) or
// that cannot be read, which neither raises nor clears a warning.
type WalDeviceReader func(ctx context.Context, server string) (WalDeviceFacts, bool)

func isWalName(name string) bool {
	return strings.EqualFold(name, "max_wal_size") || strings.EqualFold(name, "wal_keep_size")
}

// walDeviceWarnings reports the first server whose WAL device would be too small for the values after the change. It is attached to the last change of the
// request that touches one of the two parameters.
func walDeviceWarnings(ctx context.Context, read WalDeviceReader, allowance walcheck.AllowanceFunc, sn *snapshot, after []valueRow, cs []change, indexes []int) []api.ConfigWarning {
	if read == nil {
		return nil
	}
	at := -1
	for k, c := range cs {
		if isWalName(c.Name) {
			at = indexes[k]
		}
	}
	if at < 0 {
		return nil
	}
	const mib = int64(1) << 20
	slot := config.DefaultHA().SlotLimitBytes
	var first string
	var others []string
	for _, s := range sn.servers {
		f, ok := read(ctx, s.ID)
		if !ok || f.Instances == 0 {
			continue
		}
		maxWal, ok1 := effectiveInt(sn, after, s, "max_wal_size")
		keep, ok2 := effectiveInt(sn, after, s, "wal_keep_size")
		if !ok1 || !ok2 {
			continue
		}
		// The same figure as the setup: every instance of the server keeps max_wal_size and wal_keep_size, each primary with a standby may retain a slot of
		// SlotLimitBytes, and one max_wal_size is the margin of the logical slot of a bucket move.
		in := make([]walcheck.InstanceNeed, f.Instances)
		for i := range in {
			in[i] = walcheck.InstanceNeed{MaxWalSizeBytes: maxWal * mib, WalKeepSizeBytes: keep * mib}
			if i < f.Standbys {
				in[i].Standbys = 1
			}
		}
		need := walcheck.NeedBytes(in, slot, allowance) + f.AllowanceBytes // the term of the live transfers (phase 24) comes with the facts, the other terms through allowance
		if f.FreeBytes < need {
			if first == "" {
				first = fmt.Sprintf("On server %s the WAL device has %d MiB free and the %d instance(s) there would need %d MiB with these values (max_wal_size %d MiB, wal_keep_size %d MiB).",
					s.ID, f.FreeBytes/mib, f.Instances, need/mib, maxWal, keep)
			} else {
				others = append(others, s.ID)
			}
		}
	}
	if first == "" {
		return nil
	}
	if len(others) > 0 {
		first += " The same holds on " + strings.Join(others, ", ") + "."
	}
	return []api.ConfigWarning{warn(at, WarnWalDeviceTooSmall, first)}
}
