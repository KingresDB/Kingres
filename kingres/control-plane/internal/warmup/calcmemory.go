// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"context"
	"encoding/json"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The what-if tool of the memory calculator (design section 13, "The memory calculator", M15): the administrator chooses a quota, a profile or
// shares and sees, per server and instance, the four figures against the ceiling and what would be refused, before anything is applied. It computes
// from the figures of the last stored report and reads no server.

// CalcShare is one instance share of a calculation.
type CalcShare struct {
	ServerID       string `json:"serverId"`
	InstanceID     int    `json:"instanceId"`
	ShareMegabytes int    `json:"shareMegabytes"`
}

// CalcChanges are the changes of a calculation.
type CalcChanges struct {
	QuotaMegabytes *int                   `json:"quotaMegabytes"`
	Profile        *string                `json:"profile"`
	Custom         *instance.CustomRatios `json:"custom"`
	Shares         []CalcShare            `json:"shares"`
	Policies       []json.RawMessage      `json:"policies"`
}

// CalcRequest is the body of calculateMemory.
type CalcRequest struct {
	Servers []string    `json:"servers"`
	Changes CalcChanges `json:"changes"`
	Fresh   bool        `json:"fresh"`
}

// Calculation is the schema MemoryCalculation.
type Calculation struct {
	GeneratedAt       time.Time           `json:"generatedAt"`
	FiguresObservedAt *time.Time          `json:"figuresObservedAt"`
	Servers           []ServerCalculation `json:"servers"`
}

// Validate checks the shape of a request.
func (r CalcRequest) Validate() error {
	bad := func(field, msg string) error {
		return problem.Validation("The memory calculation request is invalid.", problem.FieldError{Field: field, Message: msg, Code: "invalid_value"})
	}
	if r.Changes.QuotaMegabytes != nil && (*r.Changes.QuotaMegabytes < 512 || *r.Changes.QuotaMegabytes > 1<<24) {
		return bad("/changes/quotaMegabytes", "must be 512 to 16777216")
	}
	if r.Changes.Profile != nil && !instance.Profile(*r.Changes.Profile).Valid() {
		return bad("/changes/profile", "must be balanced, cache, analytic or custom")
	}
	if r.Changes.Profile != nil && instance.Profile(*r.Changes.Profile) == instance.ProfileCustom {
		if r.Changes.Custom == nil {
			return bad("/changes/custom", "the profile custom needs its ratios")
		}
		if err := r.Changes.Custom.Validate(); err != nil {
			return bad("/changes/custom", err.Error())
		}
	}
	for _, s := range r.Changes.Shares {
		if s.ShareMegabytes < 512 || s.ShareMegabytes > 1<<24 {
			return bad("/changes/shares", "a share must be 512 to 16777216 MiB")
		}
	}
	return nil
}

// CalculateMemory computes the calculator for the servers of the stored report with the changes applied. Without a stored report it answers an empty
// list and no time: a cluster that never read a server has no figure to compute from.
func (c *Core) CalculateMemory(ctx context.Context, req CalcRequest, now time.Time) (Calculation, error) {
	if err := req.Validate(); err != nil {
		return Calculation{}, err
	}
	s, err := c.Reader.Read(ctx)
	if err != nil {
		return Calculation{}, UnreadableProblem()
	}
	rep, err := c.StoredReport(ctx)
	if err != nil {
		return Calculation{}, err
	}
	out := Calculation{GeneratedAt: now.UTC(), FiguresObservedAt: rep.GeneratedAt, Servers: []ServerCalculation{}}
	want := map[string]bool{}
	for _, id := range req.Servers {
		want[id] = true
	}
	over, err := c.ServerSettings(ctx)
	if err != nil {
		return Calculation{}, err
	}
	ceil := map[string]int{}
	for _, o := range over {
		if o.MemoryCeilingPercent != nil {
			ceil[o.ServerID] = *o.MemoryCeilingPercent
		}
	}
	shares := map[[2]any]int{}
	for _, sh := range req.Changes.Shares {
		shares[[2]any{sh.ServerID, sh.InstanceID}] = sh.ShareMegabytes
	}
	for _, sv := range rep.Servers {
		if (len(want) > 0 && !want[sv.ServerID]) || sv.PhysicalMemoryMegabytes == nil || len(sv.Instances) == 0 {
			continue
		}
		cp := CalcParamsOf(s)
		if v, ok := ceil[sv.ServerID]; ok {
			cp.CeilingPercent = v
		}
		prof := instance.Profile(sv.Profile)
		var custom *instance.CustomRatios
		if req.Changes.Profile != nil {
			prof, custom = instance.Profile(*req.Changes.Profile), req.Changes.Custom
		}
		var now, after []instance.InstanceMem
		roles := map[int]string{}
		for _, in := range sv.Instances {
			roles[in.InstanceID] = in.Role
			mem := instance.InstanceMem{ID: in.InstanceID, MaxConnections: in.MaxConnections}
			if in.SharedBuffersBytes != nil {
				mem.SharedBuffersMB = int(*in.SharedBuffersBytes / mibBytes)
			}
			if in.WorkMemBytes != nil {
				mem.WorkMemMB = int(*in.WorkMemBytes / mibBytes)
			}
			if in.MaintenanceWorkBytes != nil {
				mem.MaintenanceWorkMemMB = int(*in.MaintenanceWorkBytes / mibBytes)
			}
			now = append(now, mem)
			// The share the instance would have: a named share, else its own share, else the quota (changed or not).
			share := 0
			if in.ShareMegabytes != nil {
				share = int(*in.ShareMegabytes)
			}
			if v, ok := shares[[2]any{sv.ServerID, in.InstanceID}]; ok {
				share = v
			} else if req.Changes.QuotaMegabytes != nil && share == 0 {
				share = *req.Changes.QuotaMegabytes
			}
			if share == 0 && sv.QuotaMegabytes != nil {
				share = int(*sv.QuotaMegabytes)
			}
			if share == 0 {
				after = append(after, mem)
				continue
			}
			a, _ := planned(AdviceInstance{ID: in.InstanceID, MaxConnections: in.MaxConnections}, share, prof, custom)
			if a.SharedBuffersMB == 0 {
				a = mem
			}
			after = append(after, a)
		}
		res := instance.MemoryCalc(*sv.PhysicalMemoryMegabytes*mibBytes, now, after, cp)
		out.Servers = append(out.Servers, BuildCalculation(sv.ServerID, res, now, after, roles, cp))
	}
	return out, nil
}
