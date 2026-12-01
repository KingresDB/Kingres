// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/serverinfo"
)

// The memory profile at the setup and the join (phase 20, design sections 13 and 15). It is an installation option and is not behind the switch of
// Warm-up. A profile other than balanced passes the memory calculator of M15 for the one instance the setup creates, with the provisional defaults of
// the budget (the system database does not exist yet); balanced and a quota alone are accepted as in 0.2.0.

// PhysicalMB is the memory of this machine in MiB (the test seam; serverinfo.Resources, bounded by the container limit).
var PhysicalMB = func() (int64, bool) {
	r := serverinfo.Resources(nil, nil)
	if r.Memory.TotalBytes == nil || *r.Memory.TotalBytes <= 0 {
		return 0, false
	}
	return *r.Memory.TotalBytes >> 20, true
}

// MemoryProfileOf is the profile and ratios of a memory quota as the instance package names them (balanced is the empty profile).
func MemoryProfileOf(q api.MemoryQuota) (instance.Profile, *instance.CustomRatios) {
	p := instance.Profile(q.Profile)
	if p == instance.ProfileBalanced {
		p = ""
	}
	if q.Custom == nil {
		return p, nil
	}
	return p, &instance.CustomRatios{SharedBuffers: q.Custom.SharedBuffers, EffectiveCacheSize: q.Custom.EffectiveCacheSize,
		MaintenanceWorkMem: q.Custom.MaintenanceWorkMem, MaintenanceWorkMemMaxMB: q.Custom.MaintenanceWorkMemMaxMB, WorkMemMB: q.Custom.WorkMemMB}
}

// validateMemoryProfile checks the profile and the ratios of a memory quota under the field path prefix (a profile that is left out is balanced).
func validateMemoryProfile(q api.MemoryQuota, prefix string) []FieldError {
	var errs []FieldError
	p := instance.Profile(q.Profile)
	if q.Profile != "" && !p.Valid() {
		return append(errs, FieldError{prefix + "/profile", "must be balanced, cache, analytic or custom", "enum"})
	}
	switch {
	case p == instance.ProfileCustom && q.Custom == nil:
		return append(errs, FieldError{prefix + "/custom", "the profile custom needs its ratios", "required"})
	case p != instance.ProfileCustom && q.Custom != nil:
		return append(errs, FieldError{prefix + "/custom", "only the profile custom has ratios", "unknown_property"})
	}
	if _, c := MemoryProfileOf(q); c != nil {
		if err := c.Validate(); err != nil {
			errs = append(errs, FieldError{prefix + "/custom", err.Error(), "out_of_range"})
		}
	}
	return errs
}

// SetupMemoryResult is the calculator for the instance the setup creates.
type SetupMemoryResult struct {
	PhysicalMB int64 // 0: not known
	Params     instance.CalcParams
	Calc       instance.CalcResult
	// LargestQuotaMB is the largest quota the profile fits with on this machine (0: not known).
	LargestQuotaMB int
	// Refused is what the calculator refuses for the profile; it is empty for balanced and for a machine whose memory is not known.
	Refused []instance.Refusal
}

// setupInstanceMem is the memory the one instance of the setup would run with.
func setupInstanceMem(q api.MemoryQuota, quotaMB int) (instance.InstanceMem, error) {
	prof, custom := MemoryProfileOf(q)
	v, err := instance.MemoryPlan(instance.MemoryInput{ShareMB: quotaMB, Profile: prof, Custom: custom})
	if err != nil {
		return instance.InstanceMem{}, err
	}
	return v.Mem(1, 100), nil
}

// SetupMemory evaluates a quota and a profile on a machine with physicalMB of memory (0: not known). It never refuses balanced.
func SetupMemory(q api.MemoryQuota, physicalMB int64) (SetupMemoryResult, error) {
	res := SetupMemoryResult{PhysicalMB: physicalMB, Params: instance.DefaultCalcParams()}
	mem, err := setupInstanceMem(q, q.TotalMegabytes)
	if err != nil {
		return res, err
	}
	if physicalMB <= 0 {
		return res, nil
	}
	res.Calc = instance.MemoryCalc(physicalMB<<20, nil, []instance.InstanceMem{mem}, res.Params)
	if prof, _ := MemoryProfileOf(q); prof != "" {
		res.Refused = res.Calc.Refused
	}
	// The largest quota that is not refused: the refusals grow with the quota, so the search is a bisection.
	lo, hi := instance.MinShareMB, int(min(physicalMB, 1<<24))
	refused := func(quota int) bool {
		m, err := setupInstanceMem(q, quota)
		if err != nil {
			return true
		}
		return len(instance.MemoryCalc(physicalMB<<20, nil, []instance.InstanceMem{m}, res.Params).Refused) > 0
	}
	switch {
	case refused(lo):
		res.LargestQuotaMB = 0
	case !refused(hi):
		res.LargestQuotaMB = hi
	default:
		for hi-lo > 1 {
			if mid := (lo + hi) / 2; refused(mid) {
				hi = mid
			} else {
				lo = mid
			}
		}
		res.LargestQuotaMB = lo
	}
	return res, nil
}

// SetupMemoryProblem is the refusal of a setup or join request whose profile the calculator refuses on this machine (409), nil otherwise.
func SetupMemoryProblem(q api.MemoryQuota) *problem.Problem {
	phys, _ := PhysicalMB()
	res, err := SetupMemory(q, phys)
	if err != nil {
		return problem.Validation("The memory profile is invalid.", problem.FieldError{Field: "/memoryQuota", Message: err.Error(), Code: "invalid_value"})
	}
	if len(res.Refused) == 0 {
		return nil
	}
	code := problem.MemoryCeilingExceeded
	if res.Refused[0].Reason == instance.ReasonOvercommitted {
		code = problem.MemoryOvercommitted
	}
	msg := "The memory profile is refused by the memory calculator for this machine."
	if res.LargestQuotaMB > 0 {
		msg += fmt.Sprintf(" The largest quota this profile fits with here is %d MiB.", res.LargestQuotaMB)
	}
	p := problem.New(code, msg)
	var reasons []string
	for _, r := range res.Refused {
		reasons = append(reasons, r.Reason+": "+r.Detail)
	}
	p.Reasons = reasons
	return p
}

// ParseSetupMemoryRequest reads the memoryQuota of a setup memory check (a missing or null member is nil).
func ParseSetupMemoryRequest(raw json.RawMessage) (*api.MemoryQuota, []FieldError) {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil
	}
	var q api.MemoryQuota
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&q); err != nil {
		return nil, []FieldError{{"/memoryQuota", "is not a valid memory quota: " + err.Error(), "type"}}
	}
	if q.TotalMegabytes < 512 || q.TotalMegabytes > 1<<24 {
		return nil, []FieldError{{"/memoryQuota/totalMegabytes", "must be 512 to 16777216", "out_of_range"}}
	}
	if errs := validateMemoryProfile(q, "/memoryQuota"); len(errs) > 0 {
		return nil, errs
	}
	return &q, nil
}
