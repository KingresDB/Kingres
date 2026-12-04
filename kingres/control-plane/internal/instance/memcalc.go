// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"strconv"
	"strings"
)

// The memory calculator of M15 (design section 13, ADR 0049): one piece of arithmetic for one server, from its physical memory and the
// planned memory of every instance on it. The physical memory comes from serverinfo.Resources (memory.totalBytes, which phase 21's change
// K21-C2 makes the smaller of MemTotal and the cgroup limit, with memory.limitBytes and memory.source) through the PhysicalMemoryMB of the
// local settings; this file never reads the machine itself.

const mib = int64(1) << 20

// Reasons of a refusal (the problem codes memory_ceiling_exceeded and memory_overcommitted).
const (
	ReasonCeiling       = "memory_ceiling_exceeded"
	ReasonOvercommitted = "memory_overcommitted"
)

// InstanceMem is the planned memory of one instance (the staged value where one is staged, else the value in force, with the change applied).
type InstanceMem struct {
	ID                   int
	SharedBuffersMB      int
	WorkMemMB            int // 0: the default of PostgreSQL, 4 MB
	MaintenanceWorkMemMB int
	AutovacuumWorkMemMB  int // 0 or -1: maintenance_work_mem
	MaxConnections       int // 0: 100
	AutovacuumMaxWorkers int // 0: 3
}

// CalcParams are the settings of the budget (section 6).
type CalcParams struct {
	CeilingPercent   int // 10..60, default 50
	OSReservePercent int // 5..50, default 10
	WorkMemFactor    int // 1..8, default 2
	BackendBaseMB    int // 1..64, default 8
}

// DefaultCalcParams are the provisional defaults.
func DefaultCalcParams() CalcParams {
	return CalcParams{CeilingPercent: 50, OSReservePercent: 10, WorkMemFactor: 2, BackendBaseMB: 8}
}

// Figures are the four figures of the calculator, in bytes.
type Figures struct {
	Taken    int64 // the sum of shared_buffers
	Backends int64 // the nominal case of the connections and the autovacuum workers
	Reserve  int64 // max(osReservePercent x M, 1 GiB)
	Left     int64 // M - taken - backends - reserve; shown, never refused (it can be negative)
}

// Refusal is one reason a change is refused.
type Refusal struct {
	Reason string
	Detail string
}

// CalcResult is the answer for one server.
type CalcResult struct {
	PhysicalBytes   int64
	CeilingBytes    int64
	Now, After      Figures
	AboveCeilingNow bool
	Refused         []Refusal
}

func figuresOf(m int64, ins []InstanceMem, p CalcParams) Figures {
	var f Figures
	for _, in := range ins {
		f.Taken += int64(in.SharedBuffersMB) * mib
		wm := in.WorkMemMB
		if wm <= 0 {
			wm = 4
		}
		c := in.MaxConnections
		if c <= 0 {
			c = 100
		}
		w := in.AutovacuumMaxWorkers
		if w <= 0 {
			w = 3
		}
		av := in.AutovacuumWorkMemMB
		if av <= 0 {
			av = in.MaintenanceWorkMemMB
		}
		f.Backends += int64(c)*int64(p.BackendBaseMB+p.WorkMemFactor*wm)*mib + int64(w)*int64(av)*mib
	}
	f.Reserve = m * int64(p.OSReservePercent) / 100
	if f.Reserve < 1<<30 {
		f.Reserve = 1 << 30
	}
	f.Left = m - f.Taken - f.Backends - f.Reserve
	return f
}

// MemoryCalc computes the figures of a server before (now) and after (after) a change, and what the change would be refused for. It never
// refuses the existing state: a server above the ceiling is shown so (AboveCeilingNow), a change that does not raise the sum is accepted, and
// only a change that raises taken above the ceiling, or the overcommitted sum above the physical memory, is refused.
func MemoryCalc(physicalBytes int64, now, after []InstanceMem, p CalcParams) CalcResult {
	r := CalcResult{PhysicalBytes: physicalBytes}
	r.CeilingBytes = physicalBytes * int64(p.CeilingPercent) / 100
	r.Now = figuresOf(physicalBytes, now, p)
	r.After = figuresOf(physicalBytes, after, p)
	r.AboveCeilingNow = r.Now.Taken > r.CeilingBytes
	if r.After.Taken > r.CeilingBytes && r.After.Taken > r.Now.Taken {
		r.Refused = append(r.Refused, Refusal{ReasonCeiling, "the shared buffers of the server would be above its memory ceiling"})
	}
	sumNow := r.Now.Taken + r.Now.Backends + r.Now.Reserve
	sumAfter := r.After.Taken + r.After.Backends + r.After.Reserve
	if sumAfter > physicalBytes && sumAfter > sumNow {
		r.Refused = append(r.Refused, Refusal{ReasonOvercommitted, "the shared buffers, the connections and the reserve would be more than the memory of the server"})
	}
	return r
}

// BackendsBytes is the backends figure of the given instances (the nominal case of the connections and the autovacuum workers).
func BackendsBytes(ins []InstanceMem, p CalcParams) int64 { return figuresOf(0, ins, p).Backends }

// Mem is the planned memory of an instance from the four values of its profile.
func (v MemoryValues) Mem(id, maxConnections int) InstanceMem {
	wm := 4
	if v.WorkMemMB != nil {
		wm = *v.WorkMemMB
	}
	return InstanceMem{ID: id, SharedBuffersMB: v.SharedBuffersMB, WorkMemMB: wm, MaintenanceWorkMemMB: v.MaintenanceWorkMemMB, MaxConnections: maxConnections}
}

// MemOfSettings is the memory an instance runs with, from its managed settings (what a start would give it): the derived values with the lines of
// Extra above them, as RenderManaged writes them. It reads nothing from the instance and opens no session.
func MemOfSettings(id int, s ManagedSettings) (InstanceMem, error) {
	eff, err := effectiveMemory(s)
	if err != nil {
		return InstanceMem{}, err
	}
	out := InstanceMem{ID: id, MaxConnections: s.MaxConnections}
	mb := func(k string) int {
		v := strings.TrimSpace(eff[k])
		switch {
		case strings.HasSuffix(v, "GB"):
			n, _ := strconv.Atoi(strings.TrimSuffix(v, "GB"))
			return n * 1024
		case strings.HasSuffix(v, "kB"):
			n, _ := strconv.Atoi(strings.TrimSuffix(v, "kB"))
			return n / 1024
		}
		n, _ := strconv.Atoi(strings.TrimSuffix(v, "MB"))
		return n
	}
	out.SharedBuffersMB, out.WorkMemMB, out.MaintenanceWorkMemMB = mb("shared_buffers"), mb("work_mem"), mb("maintenance_work_mem")
	return out, nil
}
