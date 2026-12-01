// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package localsettings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The memory profile of a server (phase 20, design sections 13 and 15). A request that carries a profile, and a change of the quota on a server whose
// profile in force is not balanced, is checked by the calculator of M15 against bounds read from the system database and STAGED whole for every
// instance of the server: the staged record is written beside the managed settings and nothing else (no configuration file, no reload), so a running
// instance, and an instance that starts for another reason, keeps the values in force. A quota alone on a server that the phase has not touched is
// written as in 0.2.0 (the plain path of Update).

// MemoryAccess gives the instances of this server and their staged records.
type MemoryAccess interface {
	// InstanceIDs lists the instances of this server that are complete (a copy that is still being made is not one).
	InstanceIDs() []int
	Settings(id int) (instance.ManagedSettings, error)
	Stage(id int, st instance.MemoryState, taskID int64, revision string, now time.Time) error
	Unstage(id int) (bool, error)
}

// BoundsFunc reads the bounds of the calculator (the ceiling of this server, the reserve and the two factors) from the system database. profileChange
// says that the request changes the profile, which needs the switch "profiles" of Warm-up (409 warmup_disabled). It never answers a default: a read
// that fails is an error (503), and nothing is staged.
type BoundsFunc func(ctx context.Context, profileChange bool) (instance.CalcParams, error)

// stagePlan is a memory change that passed every check and is ready to be staged.
type stagePlan struct {
	ids   []int
	state instance.MemoryState
}

func profileName(p instance.Profile) string {
	if p == "" {
		return string(instance.ProfileBalanced)
	}
	return string(p)
}

func customOf(c *instance.CustomRatios) *api.MemoryCustomRatios {
	if c == nil {
		return nil
	}
	return &api.MemoryCustomRatios{SharedBuffers: c.SharedBuffers, EffectiveCacheSize: c.EffectiveCacheSize, MaintenanceWorkMem: c.MaintenanceWorkMem,
		MaintenanceWorkMemMaxMB: c.MaintenanceWorkMemMaxMB, WorkMemMB: c.WorkMemMB}
}

func quotaOf(total int, p instance.Profile, c *instance.CustomRatios) api.MemoryQuota {
	return api.MemoryQuota{TotalMegabytes: total, Profile: profileName(p), Custom: customOf(c)}
}

// stagedOf is the staged memory change of an instance as the answer shows it.
func stagedOf(cur instance.ManagedSettings) *api.StagedMemory {
	st := cur.Staged
	if st == nil {
		return nil
	}
	total := st.MemoryMegabytes
	if total <= 0 {
		total = Quota(cur)
	}
	out := &api.StagedMemory{MemoryQuota: quotaOf(total, st.Profile, st.Custom), StagedAt: st.StagedAt.UTC(), Settings: []api.StagedMemorySetting{}}
	for _, c := range instance.StagedChanges(cur) {
		out.Settings = append(out.Settings, api.StagedMemorySetting{Setting: c.Setting, Current: c.Current, Staged: c.Staged, RestartRequired: true})
	}
	return out
}

// parseProfile reads the members profile and custom of memoryQuota. A custom profile needs its ratios, any other profile refuses them.
func parseProfile(mq map[string]json.RawMessage, p *parsed) []problem.FieldError {
	rawProfile, hasProfile := mq["profile"]
	rawCustom, hasCustom := mq["custom"]
	customGiven := hasCustom && string(bytes.TrimSpace(rawCustom)) != "null"
	var errs []problem.FieldError
	if !hasProfile {
		if customGiven {
			errs = append(errs, fieldErr("/memoryQuota/custom", "needs the member profile", "required"))
		}
		return errs
	}
	var s string
	if err := json.Unmarshal(rawProfile, &s); err != nil {
		return append(errs, fieldErr("/memoryQuota/profile", "must be a string", "type"))
	}
	prof := instance.Profile(s)
	if s == "" || !prof.Valid() {
		return append(errs, fieldErr("/memoryQuota/profile", "must be balanced, cache, analytic or custom", "enum"))
	}
	if prof == instance.ProfileBalanced {
		prof = ""
	}
	switch {
	case s == string(instance.ProfileCustom) && !customGiven:
		return append(errs, fieldErr("/memoryQuota/custom", "the profile custom needs its ratios", "required"))
	case s != string(instance.ProfileCustom) && customGiven:
		return append(errs, fieldErr("/memoryQuota/custom", "only the profile custom has ratios", "unknown_property"))
	case s != string(instance.ProfileCustom):
		p.profile = &prof
		return errs
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rawCustom, &fields); err != nil || fields == nil {
		return append(errs, fieldErr("/memoryQuota/custom", "must be an object", "type"))
	}
	for _, k := range []string{"sharedBuffers", "effectiveCacheSize", "maintenanceWorkMem", "maintenanceWorkMemMaxMB"} {
		if _, ok := fields[k]; !ok {
			errs = append(errs, fieldErr("/memoryQuota/custom/"+k, "is required", "required"))
		}
	}
	var c instance.CustomRatios
	dec := json.NewDecoder(bytes.NewReader(rawCustom))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return append(errs, fieldErr("/memoryQuota/custom", "is not a valid set of ratios: "+err.Error(), "type"))
	}
	if len(errs) > 0 {
		return errs
	}
	if err := c.Validate(); err != nil {
		return append(errs, fieldErr("/memoryQuota/custom", err.Error(), "out_of_range"))
	}
	p.profile, p.custom = &prof, &c
	return errs
}

// sameMemory says whether two memory targets are the same.
func sameMemory(quota int, prof instance.Profile, c *instance.CustomRatios, cur instance.ManagedSettings) bool {
	return quota == Quota(cur) && norm(prof) == norm(cur.Profile) && reflect.DeepEqual(c, cur.Custom)
}

// planStaging decides whether the request is a staged memory change and, if it is, checks it. It returns nil when the plain path applies (or
// nothing changes), a plan when the change passed every check, or the refusal. It writes nothing.
func (m *Manager) planStaging(ctx context.Context, p parsed, cur instance.ManagedSettings) (*stagePlan, error) {
	wantProfile := p.profile != nil
	quotaChange := p.quota != nil && *p.quota != Quota(cur)
	if !wantProfile && !(quotaChange && cur.Profile.Provisional()) {
		return nil, nil
	}
	quota := Quota(cur)
	if p.quota != nil {
		quota = *p.quota
	}
	prof, custom := cur.Profile, cur.Custom
	if wantProfile {
		prof, custom = *p.profile, p.custom
	}
	if sameMemory(quota, prof, custom, cur) {
		return nil, nil
	}
	if m.o.Memory == nil || m.o.Bounds == nil {
		return nil, problem.New(problem.UnsupportedOp, "This server cannot stage a memory profile.")
	}
	ids := m.o.Memory.InstanceIDs()
	all := make(map[int]instance.ManagedSettings, len(ids))
	for _, id := range ids {
		s, err := m.o.Memory.Settings(id)
		if err != nil {
			return nil, fmt.Errorf("reading the managed settings of instance %d: %w", id, err)
		}
		if s.Staged != nil {
			return nil, problem.New(problem.MemoryChangeStaged, "A memory change is staged and waits for a restart: revert it, or restart the instance, before the memory is changed again.")
		}
		if s.Shares() {
			return nil, problem.New(problem.MemorySharesPresent, "The memory of the instances of this server was divided by the advice of the Warm-up page; compute the advice again with reset to remove the shares.")
		}
		all[id] = s
	}
	params, err := m.o.Bounds(ctx, wantProfile)
	if err != nil {
		var pr *problem.Problem
		if errors.As(err, &pr) {
			return nil, pr
		}
		return nil, problem.New(problem.ServiceUnavailable, "The bounds of the memory calculator cannot be read now; nothing was staged. Try again.").WithRetryAfter(5)
	}
	var now, after []instance.InstanceMem
	for _, id := range ids {
		s := all[id]
		n, err := instance.MemOfSettings(id, s)
		if err != nil {
			return nil, fmt.Errorf("planning the memory of instance %d: %w", id, err)
		}
		v, err := instance.MemoryPlan(instance.MemoryInput{ShareMB: quota, Profile: prof, Custom: custom, MaxConnections: s.MaxConnections})
		if err != nil {
			return nil, problem.Validation("The memory change is invalid.", fieldErr("/memoryQuota", err.Error(), "invalid_value"))
		}
		now, after = append(now, n), append(after, v.Mem(id, s.MaxConnections))
	}
	if phys, ok := m.o.PhysicalMemoryMB(); ok {
		res := instance.MemoryCalc(phys<<20, now, after, params)
		if len(res.Refused) > 0 {
			code := problem.MemoryCeilingExceeded
			if res.Refused[0].Reason == instance.ReasonOvercommitted {
				code = problem.MemoryOvercommitted
			}
			pr := problem.New(code, "The memory change is refused by the memory calculator of this server; nothing was staged.")
			var reasons []string
			for _, r := range res.Refused {
				reasons = append(reasons, r.Reason+": "+r.Detail)
			}
			pr.Reasons = reasons
			return nil, pr
		}
	}
	return &stagePlan{ids: ids, state: instance.MemoryState{MemoryMegabytes: quota, Profile: prof, Custom: custom}}, nil
}

func (m *Manager) now() time.Time {
	if m.o.Now != nil {
		return m.o.Now()
	}
	return time.Now()
}

// stage writes the staged record of every instance of the plan (only the record: the writer of Stage changes only the Staged member of the
// managed settings). A failure removes the records written so far.
func (m *Manager) stage(plan *stagePlan) error {
	now := m.now()
	for i, id := range plan.ids {
		if err := m.o.Memory.Stage(id, plan.state, 0, "", now); err != nil {
			for _, done := range plan.ids[:i] {
				_, _ = m.o.Memory.Unstage(done)
			}
			return fmt.Errorf("staging the memory of instance %d: %w", id, err)
		}
	}
	return nil
}

// unstage removes the records of a plan (the undo of a request whose later write failed).
func (m *Manager) unstage(plan *stagePlan) error {
	if plan == nil {
		return nil
	}
	var errs []error
	for _, id := range plan.ids {
		if _, err := m.o.Memory.Unstage(id); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// quotaPlain is the plain path of a quota change (as in 0.2.0): the managed settings with the new quota, the lines the setup wrote for the memory
// settings dropped so that the derived values apply. It changes only MemoryMegabytes and the memory keys of Extra; changed says whether it did.
func quotaPlain(p parsed, cur instance.ManagedSettings, changed *bool) instance.ManagedSettings {
	next := cur
	next.Extra = map[string]string{}
	for k, v := range cur.Extra {
		next.Extra[k] = v
	}
	if p.quota != nil && *p.quota != Quota(cur) {
		next.MemoryMegabytes = *p.quota
		for k := range instance.MemorySettings(*p.quota) {
			delete(next.Extra, k)
		}
		*changed = true
	}
	return next
}

// withLogDirectory is the managed settings with another log directory; it changes only LogDirectory.
func withLogDirectory(s instance.ManagedSettings, dir string) instance.ManagedSettings {
	s.LogDirectory = dir
	return s
}

func norm(p instance.Profile) instance.Profile {
	if p == instance.ProfileBalanced {
		return ""
	}
	return p
}
