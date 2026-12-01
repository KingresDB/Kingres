// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package local

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// MemoryHost is what the memory calls need of the instances of this server: their managed settings, the staged record, the override file and
// the memory of the machine. The instance manager and the local settings give it; the tests give a map.
type MemoryHost interface {
	Settings(id int) (instance.ManagedSettings, error)
	Stage(id int, st instance.MemoryState, taskID int64, revision string, now time.Time) error
	Unstage(id int) (bool, error)
	// Overrides names the memory settings that the override file of the instance pins.
	Overrides(id int) []string
	// PhysicalMB is the memory of the machine in MiB, ok false when it is not known.
	PhysicalMB() (int64, bool)
}

// Fingerprint is the hash of the memory fields of the managed settings and of the staged record: the stage of an advice carries the one its check
// saw, so a stage never trusts a check that another step made earlier (design section 13, step 3 of the apply).
func Fingerprint(s instance.ManagedSettings) string {
	b, _ := json.Marshal(struct {
		State    instance.MemoryState
		Staged   *instance.StagedMemory
		MaxConns int
	}{instance.StateOf(s), s.Staged, s.MaxConnections})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

// MemoryFacts reads the memory of this server and of each of its instances; it opens no session.
func (s *Server) MemoryFacts() *wire.WarmServerMemory {
	if s.Memory == nil {
		return nil
	}
	out := &wire.WarmServerMemory{Instances: []wire.WarmMemoryInstance{}}
	if mb, ok := s.Memory.PhysicalMB(); ok {
		out.PhysicalMegabytes = mb
	}
	for _, ref := range s.Instances.List() {
		cur, err := s.Memory.Settings(ref.ID)
		if err != nil {
			continue
		}
		mi := wire.WarmMemoryInstance{InstanceID: ref.ID, Role: ref.Role, Group: ref.Group, QuotaMegabytes: cur.MemoryMegabytes,
			ShareMegabytes: cur.MemoryShareMB, Profile: string(cur.Profile), MaxConnections: cur.MaxConnections, Overrides: s.Memory.Overrides(ref.ID),
			Fingerprint: Fingerprint(cur)}
		if mi.MaxConnections == 0 {
			mi.MaxConnections = 100
		}
		if cur.Custom != nil {
			mi.Custom, _ = json.Marshal(cur.Custom)
		}
		mi.Staged = stagedOf(cur)
		if cur.Staged != nil {
			mi.StagedAt = cur.Staged.StagedAt.UTC().Format(time.RFC3339)
		}
		out.Instances = append(out.Instances, mi)
	}
	return out
}

func stagedOf(cur instance.ManagedSettings) []wire.WarmStagedSetting {
	var out []wire.WarmStagedSetting
	for _, c := range instance.StagedChanges(cur) {
		out = append(out, wire.WarmStagedSetting{Setting: c.Setting, Current: c.Current, Staged: c.Staged, RestartRequired: true})
	}
	return out
}

func callErr(status int, code, msg string, a ...any) error {
	return &internalapi.CallError{Status: status, Code: code, Message: fmt.Sprintf(msg, a...)}
}

// MemoryStage is POST /memory/stage on this server. It checks every instance first and writes only when every instance is accepted, so a refusal
// leaves this server as it was; it writes the staged record and nothing else (no configuration file, no reload, no signal).
func (s *Server) MemoryStage(_ context.Context, req wire.MemoryStageRequest) (wire.MemoryStageResponse, error) {
	var out wire.MemoryStageResponse
	if s.Memory == nil {
		return out, callErr(http.StatusNotImplemented, "not_available", "this server cannot stage memory")
	}
	if req.Mode != "stage" && req.Mode != "check" && req.Mode != "revert" {
		return out, callErr(http.StatusBadRequest, "validation_failed", "the mode must be stage, check or revert")
	}
	known := map[int]bool{}
	for _, ref := range s.Instances.List() {
		known[ref.ID] = true
	}
	type plan struct {
		in wire.MemoryStageInstance
		st instance.MemoryState
	}
	var plans []plan
	phys, havePhys := s.Memory.PhysicalMB()
	for _, in := range req.Instances {
		if !known[in.InstanceID] {
			return out, callErr(http.StatusNotFound, "not_found", "instance %d is not an instance of this server", in.InstanceID)
		}
		if req.Mode == "revert" {
			plans = append(plans, plan{in: in})
			continue
		}
		cur, err := s.Memory.Settings(in.InstanceID)
		if err != nil {
			return out, fmt.Errorf("reading the settings of instance %d: %w", in.InstanceID, err)
		}
		if in.ExpectedFingerprint == "" || in.ExpectedFingerprint != Fingerprint(cur) {
			return out, callErr(http.StatusConflict, "advice_stale", "the memory settings of instance %d changed since the advice was checked", in.InstanceID)
		}
		if in.QuotaMegabytes < 512 || in.QuotaMegabytes > 1<<24 {
			return out, callErr(http.StatusUnprocessableEntity, "invalid_value", "the quota must be 512 to %d MiB", 1<<24)
		}
		if havePhys && int64(in.QuotaMegabytes) > phys {
			return out, callErr(http.StatusUnprocessableEntity, "exceeds_memory", "this machine has %d MiB of memory", phys)
		}
		st := instance.MemoryState{MemoryMegabytes: in.QuotaMegabytes, MemoryShareMB: in.ShareMegabytes, Profile: instance.Profile(in.Profile)}
		if !st.Profile.Valid() {
			return out, callErr(http.StatusUnprocessableEntity, "invalid_value", "unknown memory profile %q", in.Profile)
		}
		if st.Profile == instance.ProfileBalanced {
			st.Profile = ""
		}
		if len(in.Custom) > 0 && string(in.Custom) != "null" {
			var c instance.CustomRatios
			if err := json.Unmarshal(in.Custom, &c); err != nil {
				return out, callErr(http.StatusUnprocessableEntity, "invalid_value", "the custom ratios are not valid")
			}
			st.Custom = &c
		}
		// The planned values must give valid settings: render them as the instance will, before anything is written.
		probe := cur
		probe.Staged = &instance.StagedMemory{MemoryState: st}
		next, _ := probe.Fold()
		if _, err := instance.EffectiveMemory(next); err != nil {
			return out, callErr(http.StatusUnprocessableEntity, "invalid_value", "%v", err)
		}
		plans = append(plans, plan{in: in, st: st})
	}
	now := time.Now()
	if req.Mode == "check" {
		for _, p := range plans {
			out.Instances = append(out.Instances, wire.MemoryStageResult{InstanceID: p.in.InstanceID, Staged: []wire.WarmStagedSetting{}})
		}
		return out, nil
	}
	for _, p := range plans {
		res := wire.MemoryStageResult{InstanceID: p.in.InstanceID, Staged: []wire.WarmStagedSetting{}}
		if req.Mode == "revert" {
			if req.TaskID != 0 {
				if cur, err := s.Memory.Settings(p.in.InstanceID); err == nil && (cur.Staged == nil || cur.Staged.TaskID != req.TaskID) {
					res.NothingStaged = true
					out.Instances = append(out.Instances, res)
					continue
				}
			}
			had, err := s.Memory.Unstage(p.in.InstanceID)
			if err != nil {
				return out, fmt.Errorf("removing the staged record of instance %d: %w", p.in.InstanceID, err)
			}
			res.NothingStaged = !had
			out.Instances = append(out.Instances, res)
			continue
		}
		if err := s.Memory.Stage(p.in.InstanceID, p.st, req.TaskID, req.AdviceRevision, now); err != nil {
			return out, fmt.Errorf("staging the memory of instance %d: %w", p.in.InstanceID, err)
		}
		cur, err := s.Memory.Settings(p.in.InstanceID)
		if err == nil {
			if st := stagedOf(cur); st != nil {
				res.Staged = st
			}
		}
		res.RestartRequired = cur.Staged != nil
		out.Instances = append(out.Instances, res)
	}
	return out, nil
}
