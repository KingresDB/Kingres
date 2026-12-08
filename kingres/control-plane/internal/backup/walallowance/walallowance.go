// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package walallowance is the term of backup in the size of the WAL device of phase 20 (backup design 9.4a, rule 1): with archive_mode = always every instance of a server keeps
// its whole WAL while the repository cannot be reached, so one outage fills the shared WAL device of every instance at once. The term is archive.walAllowanceSegments segments per
// instance on the server; phase 20's formula (walcheck.NeedBytes) takes it as its AllowanceFunc, and the switch-on and the configuration push refuse when the device does not
// have room for it.
package walallowance

import (
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
)

// SegmentBytes is the size of a WAL segment: instances are made with the default of 16 MiB, and the console never changes it.
const SegmentBytes int64 = 16 << 20

// Bytes is the allowance of one instance for a number of segments (0 for none or less).
func Bytes(segments int) int64 {
	if segments <= 0 {
		return 0
	}
	return int64(segments) * SegmentBytes
}

// Func is the AllowanceFunc of backup for the size check of phase 20: the same number of segments for every instance of the server. segments is
// archive.walAllowanceSegments; while backup is off the caller passes none and gets nil, so that nothing is added (rule R1, "off means nothing").
func Func(enabled bool, segments int) walcheck.AllowanceFunc {
	if !enabled || segments <= 0 {
		return nil
	}
	b := Bytes(segments)
	return func(int) int64 { return b }
}

// Reading is what a server reports about its shared WAL device.
type Reading struct {
	Server string
	// Device is the mount source and the file system type of the WAL root, for the words of the refusal.
	Device string
	// FreeBytes is the room left on the device, NeedBytes the size of phase 20's formula for the instances of the server without the allowance of backup, and Instances
	// the instances of the server whose WAL is on the device.
	FreeBytes, NeedBytes int64
	Instances            int
}

// Shortfall is a server whose device cannot take the allowance.
type Shortfall struct {
	Server, Device           string
	NeedBytes, FreeBytes     int64
	AllowanceBytes, Segments int64
	Instances                int
}

// Text says in words what is short.
func (s Shortfall) Text() string {
	return fmt.Sprintf("%s: the WAL device %s has %d bytes free and the instances need %d for their WAL (%d of them for the archive backlog: %d segments for each of %d instances)",
		s.Server, s.Device, s.FreeBytes, s.NeedBytes, s.AllowanceBytes, s.Segments, s.Instances)
}

// Check applies the allowance to the readings: a server whose free room is below its need plus segments for each instance is a shortfall. A reading with no instance on the
// device is skipped (the server has no shared device).
func Check(readings []Reading, segments int) []Shortfall {
	var out []Shortfall
	for _, r := range readings {
		if r.Instances <= 0 {
			continue
		}
		allow := Bytes(segments) * int64(r.Instances)
		if need := r.NeedBytes + allow; r.FreeBytes < need {
			out = append(out, Shortfall{Server: r.Server, Device: r.Device, NeedBytes: need, FreeBytes: r.FreeBytes, AllowanceBytes: allow, Segments: int64(segments), Instances: r.Instances})
		}
	}
	return out
}
