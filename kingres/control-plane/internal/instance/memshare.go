// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

// The memory of an instance that is made on a server the phase has touched (design section 13, "Instances created or rebuilt after an advice"). A
// standby is a copy of the settings of the server's own instance (K2), which would copy the whole quota as the share of the new instance; on a server
// with shares, a staged change or a profile other than balanced that would put two instances at 0.4 of a quota that is the whole memory. So a new
// instance there gets a share that the calculator of M15 accepts. The creation is never refused for memory (it is an operation of availability):
// when even 512 MiB breaks a bound the instance gets 512 MiB and the server is shown above its ceiling, as the report shows it.

// MinShareMB is the smallest share.
const MinShareMB = 512

// ExistingMem is an instance that already runs on the server.
type ExistingMem struct {
	// ShareMB is its share, 0 when it has none (it then uses the quota).
	ShareMB int
	// QuotaMB is the quota it holds.
	QuotaMB int
	// Mem is the memory it runs with.
	Mem InstanceMem
}

// ShareInput is what the share of a new instance is computed from.
type ShareInput struct {
	PhysicalMB     int64
	Existing       []ExistingMem
	Params         CalcParams
	Profile        Profile
	Custom         *CustomRatios
	MaxConnections int
}

// ServerTouched says whether the phase has touched the memory of a server: one of its instances has a share, a staged change, or a profile other than
// balanced. A server that is not touched makes its new instances as in 0.2.0.
func ServerTouched(all []ManagedSettings) bool {
	for _, s := range all {
		if s.MemoryTouched() {
			return true
		}
	}
	return false
}

// NewInstanceShare is the share of a new instance: the smallest share of the server's instances, or on a server without shares its memory less the
// reserve divided by the number of its instances with the new one, never above the quota; lowered until the server stays under its ceiling, the sum
// of the shares stays within the memory less the reserve and the shared buffers, the connections and the reserve stay within the memory; never below
// 512 MiB. constrained says that even the smallest share breaks one of the bounds.
func NewInstanceShare(in ShareInput) (shareMB int, constrained bool) {
	quota, smallest := 0, 0
	sumShares := 0
	for _, e := range in.Existing {
		quota = max(quota, e.QuotaMB)
		sh := e.ShareMB
		if sh > 0 && (smallest == 0 || sh < smallest) {
			smallest = sh
		}
		if sh <= 0 {
			sh = e.QuotaMB
		}
		sumShares += sh
	}
	avail := in.PhysicalMB * int64(100-in.Params.OSReservePercent) / 100
	cand := smallest
	if cand == 0 {
		cand = int(avail / int64(len(in.Existing)+1))
	}
	if quota > 0 {
		cand = min(cand, quota)
	}
	cand = max(cand, MinShareMB)
	now := make([]InstanceMem, 0, len(in.Existing)+1)
	for _, e := range in.Existing {
		now = append(now, e.Mem)
	}
	fits := func(share int) bool {
		v, err := MemoryPlan(MemoryInput{ShareMB: share, Profile: in.Profile, Custom: in.Custom, MaxConnections: in.MaxConnections})
		if err != nil {
			return false
		}
		after := append(append([]InstanceMem{}, now...), v.Mem(0, in.MaxConnections))
		f := figuresOf(in.PhysicalMB<<20, after, in.Params)
		if f.Taken > in.PhysicalMB*int64(in.Params.CeilingPercent)/100<<20 {
			return false
		}
		if f.Taken+f.Backends+f.Reserve > in.PhysicalMB<<20 {
			return false
		}
		return int64(sumShares+share) <= avail
	}
	if in.PhysicalMB <= 0 {
		return cand, false // the memory of the machine is not known: nothing to bound it with
	}
	if fits(cand) {
		return cand, false
	}
	lo, hi := MinShareMB, cand // the answer is the largest share in [lo, hi) that fits, if any does
	if !fits(lo) {
		return MinShareMB, true
	}
	for hi-lo > 1 {
		mid := (lo + hi) / 2
		if fits(mid) {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo, false
}

// ForNewInstance returns the settings of an instance that is made from s, a copy of the settings of the server's own instance (K2). The staged record
// of the copied instance is never taken over (a value nobody applied to the new instance). old is the record of the instance this one replaces in
// place (an unfinished copy that is made again): it keeps its own memory fields, the share, the profile, the staged record and its own lines of the
// memory settings. For a new instance on a server the phase has touched, shareMB is the computed share and the lines of the memory settings that the
// setup wrote are dropped, so that the share and the profile derive its values; on a plain server (shareMB 0) the copy is as in 0.2.0.
// The block of the WAL archive is never taken over: it names the instance it belongs to (the helper's --instance), and an instance that carried the block of another one
// would push its WAL into the other's lineage. The start of the new instance stages its own (enable.Provision).
func (s ManagedSettings) ForNewInstance(old *ManagedSettings, shareMB int) ManagedSettings {
	out := s
	out.Backup = nil
	out.Staged = nil
	out.WalToken = "" // the new instance makes its own directory below the WAL root and its own token (InitStandby)
	out.Extra = map[string]string{}
	for k, v := range s.Extra {
		out.Extra[k] = v
	}
	switch {
	case old != nil:
		out.MemoryShareMB, out.Profile, out.Custom, out.Staged = old.MemoryShareMB, old.Profile, old.Custom, old.Staged
		for _, k := range MemoryKeys {
			delete(out.Extra, k)
			if v, ok := old.Extra[k]; ok {
				out.Extra[k] = v
			}
		}
	case shareMB > 0:
		out.MemoryShareMB = shareMB
		for _, k := range MemoryKeys {
			delete(out.Extra, k)
		}
	default:
		out.MemoryShareMB = 0
	}
	return out
}
