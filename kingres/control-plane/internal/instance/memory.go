// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"fmt"
	"strconv"
)

// The memory formula of phase 20 (design section 15) and the memory calculator of M15 (section 13), in one place. Every other package asks
// this one; a test fails when the expression mb/4, mb/2 or mb/16 appears in internal/cluster or internal/localsettings.
// All ratios are provisional until the measurements of task 21; the profile table below is the only place to change them.

// Profile is a memory profile of a server.
type Profile string

// The profiles. The empty profile is balanced, which is today's values byte for byte.
const (
	ProfileBalanced Profile = "balanced"
	ProfileCache    Profile = "cache"
	ProfileAnalytic Profile = "analytic"
	ProfileCustom   Profile = "custom"
)

// Valid says whether p is a profile ("" counts as balanced).
func (p Profile) Valid() bool {
	switch p {
	case "", ProfileBalanced, ProfileCache, ProfileAnalytic, ProfileCustom:
		return true
	}
	return false
}

// Provisional says whether the profile carries the label "provisional until measured" (every profile but balanced).
func (p Profile) Provisional() bool { return p != "" && p != ProfileBalanced }

// CustomRatios are the ratios of the profile custom (design section 6 gives the ranges).
type CustomRatios struct {
	SharedBuffers           float64 `json:"sharedBuffers"`           // 0.05..0.40 of the share
	EffectiveCacheSize      float64 `json:"effectiveCacheSize"`      // 0.10..0.90
	MaintenanceWorkMem      float64 `json:"maintenanceWorkMem"`      // 0.01..0.25
	MaintenanceWorkMemMaxMB int     `json:"maintenanceWorkMemMaxMB"` // 64..8192
	WorkMemMB               *int    `json:"workMemMB"`               // 1..1024, or none
}

// MemoryInput is what the formula needs for one instance.
type MemoryInput struct {
	// ShareMB is the share of the instance, or the quota of the server when no share is set (K2).
	ShareMB        int
	Profile        Profile
	Custom         *CustomRatios
	MaxConnections int // for the work_mem of analytic; 0 is 100
}

// MemoryValues are the four settings a profile derives, in MiB.
type MemoryValues struct {
	SharedBuffersMB      int
	EffectiveCacheSizeMB int
	MaintenanceWorkMemMB int
	WorkMemMB            *int // nil: not set (PostgreSQL's default of 4 MB)
}

// CustomWarning is the text of the warning that a shared_buffers ratio above 0.25 gets.
const CustomWarning = "a shared_buffers share above 25 percent holds a second copy of the hot pages next to the cache of the operating system"

// Validate checks the ranges of the custom ratios and the rules between them.
func (c CustomRatios) Validate() error {
	if c.SharedBuffers < 0.05 || c.SharedBuffers > 0.40 {
		return fmt.Errorf("sharedBuffers must be 0.05 to 0.40")
	}
	if c.EffectiveCacheSize < 0.10 || c.EffectiveCacheSize > 0.90 {
		return fmt.Errorf("effectiveCacheSize must be 0.10 to 0.90")
	}
	if c.MaintenanceWorkMem < 0.01 || c.MaintenanceWorkMem > 0.25 {
		return fmt.Errorf("maintenanceWorkMem must be 0.01 to 0.25")
	}
	if c.MaintenanceWorkMemMaxMB < 64 || c.MaintenanceWorkMemMaxMB > 8192 {
		return fmt.Errorf("maintenanceWorkMemMaxMB must be 64 to 8192")
	}
	if c.WorkMemMB != nil && (*c.WorkMemMB < 1 || *c.WorkMemMB > 1024) {
		return fmt.Errorf("workMemMB must be 1 to 1024")
	}
	if c.SharedBuffers+c.MaintenanceWorkMem > 0.9 {
		return fmt.Errorf("sharedBuffers plus maintenanceWorkMem must not exceed 0.9")
	}
	if c.EffectiveCacheSize < c.SharedBuffers {
		return fmt.Errorf("effectiveCacheSize must not be below sharedBuffers")
	}
	return nil
}

// Warning returns the warning of a valid custom profile, or "".
func (c CustomRatios) Warning() string {
	if c.SharedBuffers > 0.25 {
		return CustomWarning
	}
	return ""
}

// MemoryPlan is the one formula. balanced is the values of MemorySettings of 0.2.0, byte for byte.
func MemoryPlan(in MemoryInput) (MemoryValues, error) {
	m := in.ShareMB
	if m <= 0 {
		return MemoryValues{}, fmt.Errorf("the memory share must be positive")
	}
	switch in.Profile {
	case "", ProfileBalanced:
		return MemoryValues{SharedBuffersMB: m / 4, EffectiveCacheSizeMB: m / 2, MaintenanceWorkMemMB: min(m/16, 2048)}, nil
	case ProfileCache:
		return MemoryValues{SharedBuffersMB: m * 2 / 5, EffectiveCacheSizeMB: m * 3 / 5, MaintenanceWorkMemMB: min(m/16, 2048)}, nil
	case ProfileAnalytic:
		c := in.MaxConnections
		if c <= 0 {
			c = 100
		}
		sb := m / 4
		w := min(max((m-sb)/4/c, 4), 256)
		return MemoryValues{SharedBuffersMB: sb, EffectiveCacheSizeMB: m * 3 / 5, MaintenanceWorkMemMB: min(m/8, 4096), WorkMemMB: &w}, nil
	case ProfileCustom:
		if in.Custom == nil {
			return MemoryValues{}, fmt.Errorf("the profile custom needs its ratios")
		}
		if err := in.Custom.Validate(); err != nil {
			return MemoryValues{}, err
		}
		fm := float64(m)
		v := MemoryValues{
			SharedBuffersMB:      int(fm * in.Custom.SharedBuffers),
			EffectiveCacheSizeMB: int(fm * in.Custom.EffectiveCacheSize),
			MaintenanceWorkMemMB: min(int(fm*in.Custom.MaintenanceWorkMem), in.Custom.MaintenanceWorkMemMaxMB),
			WorkMemMB:            in.Custom.WorkMemMB,
		}
		return v, nil
	}
	return MemoryValues{}, fmt.Errorf("unknown memory profile %q", string(in.Profile))
}

// Settings renders the values as the settings of the managed configuration.
func (v MemoryValues) Settings() map[string]string {
	out := map[string]string{
		"shared_buffers":       strconv.Itoa(v.SharedBuffersMB) + "MB",
		"effective_cache_size": strconv.Itoa(v.EffectiveCacheSizeMB) + "MB",
		"maintenance_work_mem": strconv.Itoa(v.MaintenanceWorkMemMB) + "MB",
	}
	if v.WorkMemMB != nil {
		out["work_mem"] = strconv.Itoa(*v.WorkMemMB) + "MB"
	}
	return out
}

// MemoryExtra is what the setup and the join write into the Extra settings of the first instance: the derived values of the profile. For
// balanced (and for an input that does not plan) it is the three lines of 0.2.0.
func MemoryExtra(mb int, p Profile, c *CustomRatios) map[string]string {
	v, err := MemoryPlan(MemoryInput{ShareMB: mb, Profile: p, Custom: c})
	if err != nil {
		v, _ = MemoryPlan(MemoryInput{ShareMB: max(mb, 1)})
	}
	return v.Settings()
}
