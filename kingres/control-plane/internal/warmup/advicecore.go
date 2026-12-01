// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The memory advice over the servers of the cluster (design section 13): the inputs are read from every server (the inspect call with the memory
// facts), the arithmetic is advice.go, and the last advice is kept so that the apply can check that it is the one the administrator saw and that its
// inputs have not changed since.

const adviceKey = "warmup.advice"

// AdviceRequest is the body of computeMemoryAdvice (schema MemoryAdviceRequest).
type AdviceRequest struct {
	Profile       *string  `json:"profile"`
	BudgetPercent *int     `json:"budgetPercent"`
	Servers       []string `json:"servers"`
	Reset         bool     `json:"reset"`
}

// StoredAdvice is the last advice with the parameters that made it.
type StoredAdvice struct {
	Advice  Advice       `json:"advice"`
	Params  AdviceParams `json:"params"`
	Servers []string     `json:"servers"`
	// BudgetPercent is the budget the request asked for (nil: the settings), applied again when the apply checks the advice.
	BudgetPercent *int `json:"budgetPercent,omitempty"`
}

// Validate checks the shape of a request.
func (r AdviceRequest) Validate() error {
	if r.Profile != nil {
		p := instance.Profile(*r.Profile)
		if !p.Valid() {
			return problem.Validation("The memory advice request is invalid.", problem.FieldError{Field: "/profile", Message: "must be balanced, cache, analytic or custom", Code: "enum"})
		}
		if p == instance.ProfileCustom {
			return problem.Validation("The memory advice request is invalid.", problem.FieldError{Field: "/profile", Message: "the profile custom needs its ratios, which the advice does not take; choose the ratios on the server page", Code: "invalid_value"})
		}
	}
	if r.BudgetPercent != nil && (*r.BudgetPercent < 5 || *r.BudgetPercent > 90) {
		return problem.Validation("The memory advice request is invalid.", problem.FieldError{Field: "/budgetPercent", Message: "must be 5 to 90", Code: "out_of_range"})
	}
	return nil
}

// CalcParamsOf are the settings of the calculator.
func CalcParamsOf(s Settings) instance.CalcParams {
	return instance.CalcParams{CeilingPercent: s.Budget.ServerMemoryCeilingPercent, OSReservePercent: s.Budget.OSReservePercent,
		WorkMemFactor: s.Budget.BackendWorkMemFactor, BackendBaseMB: s.Budget.BackendBaseMegabytes}
}

// MemoryInputs reads every server (or the named ones): the demand of the enabled policies of the databases that are on, the settings the instances run
// and their managed memory settings. A server that cannot be read is listed with Reachable false.
func (c *Core) MemoryInputs(ctx context.Context, insp Inspector, s Settings, only []string) ([]AdviceServer, error) {
	dbs, err := c.databasesOn(ctx)
	if err != nil {
		return nil, err
	}
	var live []boundPolicy
	if len(dbs) > 0 {
		ps, err := c.policiesOf(ctx, dbs)
		if err != nil {
			return nil, err
		}
		enabled, err := c.enabledPolicyIDs(ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range ps {
			if enabled[p.ID] && p.Binding == "ok" {
				live = append(live, p)
			}
		}
	}
	servers, err := insp.Inspect(ctx, wire.WarmInspectRequest{Databases: refsOf(live), Exact: true, ReadMemory: true, MaxRelations: s.Limits.MaxRelationsPerPolicy})
	if err != nil {
		return nil, problem.New(problem.WarmupBusy, "A server could not be read for the advice; try again.").WithRetryAfter(5)
	}
	over, err := c.ServerSettings(ctx)
	if err != nil {
		return nil, err
	}
	ov := map[string]ServerSettings{}
	for _, o := range over {
		ov[o.ServerID] = o
	}
	want := map[string]bool{}
	for _, id := range only {
		want[id] = true
	}
	var out []AdviceServer
	for _, sv := range servers {
		if len(want) > 0 && !want[sv.ServerID] {
			continue
		}
		as := AdviceServer{ServerID: sv.ServerID, Reachable: true, BudgetPercent: s.Budget.BudgetPercent, CeilingPercent: s.Budget.ServerMemoryCeilingPercent}
		if o, ok := ov[sv.ServerID]; ok {
			if o.BudgetPercent != nil {
				as.BudgetPercent = *o.BudgetPercent
			}
			if o.MemoryCeilingPercent != nil {
				as.CeilingPercent = *o.MemoryCeilingPercent
			}
		}
		if sv.Memory == nil {
			as.Reachable = false
			out = append(out, as)
			continue
		}
		as.PhysicalBytes = sv.Memory.PhysicalMegabytes * mibBytes
		facts := map[int]wire.WarmMemoryInstance{}
		for _, m := range sv.Memory.Instances {
			facts[m.InstanceID] = m
		}
		over := map[string]bool{}
		for _, in := range sv.Instances {
			if in.Error != "" {
				as.Reachable = false
				continue
			}
			m, ok := facts[in.InstanceID]
			if !ok {
				as.Reachable = false
				continue
			}
			ai := AdviceInstance{ID: in.InstanceID, Role: in.Role, ShareMB: m.ShareMegabytes, QuotaMB: m.QuotaMegabytes, MaxConnections: m.MaxConnections, Fingerprint: m.Fingerprint}
			if v, ok := in.Settings["shared_buffers"]; ok {
				ai.SharedBuffersBytes = unitBytes(v.Setting, v.Unit)
			}
			if v, ok := in.Settings["work_mem"]; ok {
				ai.WorkMemMB = int(unitBytes(v.Setting, v.Unit) / mibBytes)
			}
			if v, ok := in.Settings["maintenance_work_mem"]; ok {
				ai.MaintenanceWorkMemMB = int(unitBytes(v.Setting, v.Unit) / mibBytes)
			}
			if ai.QuotaMB <= 0 {
				ai.QuotaMB = max(int(ai.SharedBuffersBytes/mibBytes)*4, 1024)
			}
			for _, p := range in.Policies {
				if p.State == "ok" {
					ai.DemandBytes += p.ExpectedBytes
				}
			}
			as.Instances = append(as.Instances, ai)
			as.Profile = instance.Profile(m.Profile)
			if len(m.Custom) > 0 {
				var cr instance.CustomRatios
				if json.Unmarshal(m.Custom, &cr) == nil {
					as.Custom = &cr
				}
			}
			for _, n := range m.Overrides {
				over[n] = true
			}
		}
		for n := range over {
			as.Overrides = append(as.Overrides, n)
		}
		sort.Strings(as.Overrides)
		out = append(out, as)
	}
	return out, nil
}

// ComputeAdvice makes the advice (a read: nothing is changed) and keeps it as the last one.
func (c *Core) ComputeAdvice(ctx context.Context, insp Inspector, req AdviceRequest, now time.Time) (Advice, error) {
	if err := req.Validate(); err != nil {
		return Advice{}, err
	}
	s, err := c.Reader.Read(ctx)
	if err != nil {
		return Advice{}, UnreadableProblem()
	}
	par := AdviceParams{Reset: req.Reset, Calc: CalcParamsOf(s), BudgetPercent: s.Budget.BudgetPercent}
	if req.BudgetPercent != nil {
		par.BudgetPercent = *req.BudgetPercent
	}
	if req.Profile != nil {
		par.Profile = instance.Profile(*req.Profile)
	}
	servers, err := c.MemoryInputs(ctx, insp, s, req.Servers)
	if err != nil {
		return Advice{}, err
	}
	for i := range servers {
		if req.BudgetPercent != nil {
			servers[i].BudgetPercent = *req.BudgetPercent
		}
	}
	adv := Advise(servers, par, now)
	raw, _ := json.Marshal(StoredAdvice{Advice: adv, Params: par, Servers: req.Servers, BudgetPercent: req.BudgetPercent})
	err = c.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ($1, $2) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, adviceKey, raw)
		return err
	})
	return adv, err
}

// LoadAdvice returns the last advice, or nil when none was made.
func (c *Core) LoadAdvice(ctx context.Context) (*StoredAdvice, error) {
	var raw []byte
	err := c.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = $1`, adviceKey).Scan(&raw)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var st StoredAdvice
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, nil
	}
	return &st, nil
}

// CheckedAdvice is an advice that the apply verified against the servers now.
type CheckedAdvice struct {
	Advice  Advice
	Servers []AdviceServer
}

// CheckAdvice is the first step of the apply (design section 13): the advice named must be the last one made, and its inputs must not have changed
// (the revision is made again from what the servers report now). It returns the advice as computed now, which equals the stored one.
func (c *Core) CheckAdvice(ctx context.Context, insp Inspector, adviceID string, now time.Time) (CheckedAdvice, error) {
	st, err := c.LoadAdvice(ctx)
	if err != nil {
		return CheckedAdvice{}, err
	}
	if st == nil || st.Advice.AdviceID != adviceID {
		return CheckedAdvice{}, problem.New(problem.AdviceStale, "This is not the last advice that was made; compute it again.")
	}
	s, err := c.Reader.Read(ctx)
	if err != nil {
		return CheckedAdvice{}, UnreadableProblem()
	}
	par := st.Params
	par.Calc = CalcParamsOf(s)
	servers, err := c.MemoryInputs(ctx, insp, s, st.Servers)
	if err != nil {
		return CheckedAdvice{}, err
	}
	if st.BudgetPercent != nil {
		for i := range servers {
			servers[i].BudgetPercent = *st.BudgetPercent
		}
	}
	rev := Revision(servers, par)
	if rev != st.Advice.Revision {
		return CheckedAdvice{}, problem.New(problem.AdviceStale, "A server, a table or a setting changed since the advice was made; compute it again.")
	}
	adv := Advise(servers, par, now)
	adv.AdviceID, adv.Revision = st.Advice.AdviceID, rev
	return CheckedAdvice{Advice: adv, Servers: servers}, nil
}

// Describe names an advice server for the messages of a refusal.
func (a ServerAdvice) Describe() string { return fmt.Sprintf("server %s", a.ServerID) }
