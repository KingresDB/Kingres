// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"crypto/md5" //nolint:gosec // a token that names the inputs of an advice, not a security hash
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// The memory advice (design section 13, "The memory advice"): for each server the quota, the profile and the share of each instance with which
// the demand of the warm tables fits the budget of every instance, never more than the machine can hold, or the plain statement that it cannot
// be done. This file is the arithmetic only (no I/O): it takes what the servers reported and gives the advice.

const mibBytes = int64(1) << 20

// AdviceInstance is what one instance reported.
type AdviceInstance struct {
	ID   int    `json:"id"`
	Role string `json:"role"`
	// DemandBytes is D_i: the size of the relations of every enabled policy that applies to the instance.
	DemandBytes int64 `json:"demandBytes"`
	// SharedBuffersBytes, WorkMemMB, MaintenanceWorkMemMB are what the instance runs now (pg_settings).
	SharedBuffersBytes   int64 `json:"sharedBuffersBytes"`
	WorkMemMB            int   `json:"workMemMB"`
	MaintenanceWorkMemMB int   `json:"maintenanceWorkMemMB"`
	MaxConnections       int   `json:"maxConnections"`
	// ShareMB is the share of the instance (0: none, the instance uses the quota, K2); QuotaMB the quota it holds.
	ShareMB int `json:"shareMB"`
	QuotaMB int `json:"quotaMB"`
	// Fingerprint is the fingerprint of its managed settings and staged record (an input of the revision).
	Fingerprint string `json:"fingerprint"`
}

// AdviceServer is what one server reported.
type AdviceServer struct {
	ServerID      string                 `json:"serverId"`
	Reachable     bool                   `json:"reachable"`
	PhysicalBytes int64                  `json:"physicalBytes"` // 0: not known
	Profile       instance.Profile       `json:"profile"`
	Custom        *instance.CustomRatios `json:"custom,omitempty"`
	Overrides     []string               `json:"overrides,omitempty"`
	// BudgetPercent and CeilingPercent are resolved: the override of the server, else the cluster setting.
	BudgetPercent  int              `json:"budgetPercent"`
	CeilingPercent int              `json:"ceilingPercent"`
	Instances      []AdviceInstance `json:"instances"`
}

// AdviceParams is the request and the settings of the calculator.
type AdviceParams struct {
	// Profile, when not empty, is the profile to propose for every server; empty keeps the profile of each server.
	Profile instance.Profile       `json:"profile,omitempty"`
	Custom  *instance.CustomRatios `json:"custom,omitempty"`
	// Reset proposes the removal of the instance shares and keeps the quota.
	Reset bool                `json:"reset,omitempty"`
	Calc  instance.CalcParams `json:"calc"`
	// BudgetPercent is the cluster setting budget.budgetPercent (the default of a server without an override).
	BudgetPercent int `json:"budgetPercent"`
}

// The reasons of cannotFit.
const (
	CannotPhysical = "exceeds_physical_memory"
	CannotCeiling  = "exceeds_ceiling"
	CannotOver     = "overcommitted"
	CannotSingle   = "single_instance_too_large"
	CannotUnreach  = "unreachable"
	CannotOverride = "override_present"
	CannotQuota    = "quota_range"
)

// CannotFit is one reason a server cannot be advised.
type CannotFit struct {
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

// ProposedInstance is the memory proposed for one instance.
type ProposedInstance struct {
	InstanceID              int    `json:"instanceId"`
	ShareMegabytes          *int   `json:"shareMegabytes"`
	SharedBuffersBytes      int64  `json:"sharedBuffersBytes"`
	EffectiveCacheSizeBytes int64  `json:"effectiveCacheSizeBytes"`
	MaintenanceWorkMemBytes int64  `json:"maintenanceWorkMemBytes"`
	WorkMemBytes            int64  `json:"workMemBytes"`
	Role                    string `json:"-"`
}

// Lowered is an instance whose shared buffers the advice makes smaller.
type Lowered struct {
	InstanceID               int   `json:"instanceId"`
	CurrentSharedBuffersByte int64 `json:"currentSharedBuffersBytes"`
	ProposedSharedBufferByte int64 `json:"proposedSharedBuffersBytes"`
}

// ServerAdvice is one server of the advice.
type ServerAdvice struct {
	ServerID string `json:"serverId"`
	Current  struct {
		QuotaMegabytes int64  `json:"quotaMegabytes"`
		Profile        string `json:"profile"`
	} `json:"current"`
	Proposed struct {
		QuotaMegabytes int64              `json:"quotaMegabytes"`
		Profile        string             `json:"profile"`
		Instances      []ProposedInstance `json:"instances"`
	} `json:"proposed"`
	Calculation  ServerCalculation `json:"calculation"`
	CanFit       bool              `json:"canFit"`
	CannotFit    []CannotFit       `json:"cannotFit"`
	NeedsRestart bool              `json:"needsRestart"`
	Changes      []string          `json:"changes"`
	// Lowered lists the instances whose shared buffers become smaller: the apply needs acknowledgeLowering when it is not empty.
	Lowered []Lowered `json:"lowered"`
	// DemandNotExact is true when a demand is an estimate (it does not by itself make cannotFit).
	DemandNotExact bool `json:"-"`
}

// Advice is the schema MemoryAdvice.
type Advice struct {
	AdviceID    string    `json:"adviceId"`
	Revision    string    `json:"revision"`
	GeneratedAt time.Time `json:"generatedAt"`
	Assumptions struct {
		BudgetPercent              int    `json:"budgetPercent"`
		ServerMemoryCeilingPercent int    `json:"serverMemoryCeilingPercent"`
		Profile                    string `json:"profile"`
	} `json:"assumptions"`
	Servers []ServerAdvice `json:"servers"`
	Summary string         `json:"summary"`
}

// ceilDiv is ceil(a / b) for positive b.
func ceilDiv(a, b int64) int64 {
	if a <= 0 {
		return 0
	}
	return (a + b - 1) / b
}

// shareFor is the smallest share in MiB whose profile gives at least sbMB of shared buffers (m* = ceil(Target / r_sb), found by the formula itself so
// that the rounding of the formula never leaves it short).
func shareFor(sbMB int, p instance.Profile, c *instance.CustomRatios, conns int) (int, error) {
	if sbMB <= 0 {
		return 512, nil
	}
	probe := 1 << 20
	v, err := instance.MemoryPlan(instance.MemoryInput{ShareMB: probe, Profile: p, Custom: c, MaxConnections: conns})
	if err != nil {
		return 0, err
	}
	ratio := float64(v.SharedBuffersMB) / float64(probe)
	if ratio <= 0 {
		return 0, fmt.Errorf("the profile gives no shared buffers")
	}
	m := int(float64(sbMB)/ratio) - 2
	if m < 1 {
		m = 1
	}
	for {
		v, err := instance.MemoryPlan(instance.MemoryInput{ShareMB: m, Profile: p, Custom: c, MaxConnections: conns})
		if err != nil {
			return 0, err
		}
		if v.SharedBuffersMB >= sbMB {
			return m, nil
		}
		m++
	}
}

func sbOf(share int, p instance.Profile, c *instance.CustomRatios, conns int) int {
	v, err := instance.MemoryPlan(instance.MemoryInput{ShareMB: share, Profile: p, Custom: c, MaxConnections: conns})
	if err != nil {
		return 0
	}
	return v.SharedBuffersMB
}

// planned is the memory of an instance after the change, as the calculator takes it.
func planned(in AdviceInstance, share int, p instance.Profile, c *instance.CustomRatios) (instance.InstanceMem, instance.MemoryValues) {
	v, err := instance.MemoryPlan(instance.MemoryInput{ShareMB: share, Profile: p, Custom: c, MaxConnections: in.MaxConnections})
	if err != nil {
		return instance.InstanceMem{ID: in.ID}, v
	}
	wm := 4
	if v.WorkMemMB != nil {
		wm = *v.WorkMemMB
	}
	return instance.InstanceMem{ID: in.ID, SharedBuffersMB: v.SharedBuffersMB, WorkMemMB: wm, MaintenanceWorkMemMB: v.MaintenanceWorkMemMB, MaxConnections: in.MaxConnections}, v
}

func running(in AdviceInstance) instance.InstanceMem {
	return instance.InstanceMem{ID: in.ID, SharedBuffersMB: int(in.SharedBuffersBytes / mibBytes), WorkMemMB: in.WorkMemMB,
		MaintenanceWorkMemMB: in.MaintenanceWorkMemMB, MaxConnections: in.MaxConnections}
}

// AdviseServer is the advice for one server (design section 13, steps 1 to 7).
func AdviseServer(sv AdviceServer, par AdviceParams) ServerAdvice {
	out := ServerAdvice{ServerID: sv.ServerID, CannotFit: []CannotFit{}, Changes: []string{}, Lowered: []Lowered{}}
	quota := 0
	for _, in := range sv.Instances {
		quota = max(quota, in.QuotaMB)
	}
	out.Current.QuotaMegabytes = int64(quota)
	out.Current.Profile = profileName(sv.Profile)
	prof, custom := sv.Profile, sv.Custom
	if par.Profile != "" {
		prof, custom = par.Profile, par.Custom
	}
	out.Proposed.Profile = profileName(prof)
	out.Proposed.Instances = []ProposedInstance{}
	if !sv.Reachable || sv.PhysicalBytes <= 0 || len(sv.Instances) == 0 {
		out.CannotFit = append(out.CannotFit, CannotFit{CannotUnreach, "the server could not be read, or does not know its memory"})
		out.Proposed.QuotaMegabytes = out.Current.QuotaMegabytes
		return out
	}
	if len(sv.Overrides) > 0 {
		out.CannotFit = append(out.CannotFit, CannotFit{CannotOverride, fmt.Sprintf("the Configuration page overrides %v, and an override wins over the derived value", sv.Overrides)})
	}
	ins := append([]AdviceInstance(nil), sv.Instances...)
	sort.Slice(ins, func(i, j int) bool { return ins[i].ID < ins[j].ID })
	P := sv.PhysicalBytes
	rho := int64(par.Calc.OSReservePercent)
	availMB := (P / mibBytes) * (100 - rho) / 100
	budget := int64(sv.BudgetPercent)
	if budget <= 0 {
		budget = int64(par.BudgetPercent)
	}
	hasShares := false
	for _, in := range ins {
		if in.ShareMB > 0 {
			hasShares = true
		}
	}
	shares := make([]int, len(ins))
	failed := false
	switch {
	case par.Reset:
		// The shares are removed and the quota is kept: every instance goes back to the quota as its share.
		for i := range ins {
			shares[i] = quota
		}
	case hasShares:
		for i, in := range ins {
			cur := in.ShareMB
			if cur <= 0 {
				cur = in.QuotaMB
			}
			needMB := int(ceilDiv(ceilDiv(in.DemandBytes*100, budget), mibBytes))
			shares[i] = max(cur, 512) // an advice for a server that has shares never lowers a share
			if needMB > sbOf(cur, prof, custom, in.MaxConnections) {
				m, err := shareFor(needMB, prof, custom, in.MaxConnections)
				if err != nil {
					failed = true
					break
				}
				shares[i] = max(m, cur)
			}
		}
	default:
		// A server without shares: the first advice divides it (every instance runs with the whole quota today, K2).
		type need struct{ i, ns int }
		var set []need
		fixed := make([]bool, len(ins))
		for i, in := range ins {
			needMB := int(ceilDiv(ceilDiv(in.DemandBytes*100, budget), mibBytes))
			ns, err := shareFor(needMB, prof, custom, in.MaxConnections)
			if err != nil {
				failed = true
				break
			}
			set = append(set, need{i, ns})
		}
		remaining := int(availMB)
		for {
			left := 0
			for _, n := range set {
				if !fixed[n.i] {
					left++
				}
			}
			if left == 0 {
				break
			}
			eq := remaining / left
			moved := false
			for _, n := range set {
				if !fixed[n.i] && n.ns > eq && ins[n.i].DemandBytes > 0 {
					shares[n.i], fixed[n.i] = n.ns, true
					remaining -= n.ns
					moved = true
					break
				}
			}
			if moved {
				continue
			}
			for _, n := range set {
				if !fixed[n.i] {
					cap := ins[n.i].QuotaMB
					shares[n.i] = min(max(eq, 512), max(cap, 512))
					fixed[n.i] = true
				}
			}
			break
		}
	}
	if failed {
		out.CannotFit = append(out.CannotFit, CannotFit{CannotQuota, "the profile cannot be planned for this server"})
		out.Proposed.QuotaMegabytes = out.Current.QuotaMegabytes
		return out
	}
	// The proposal, the calculator and the lowered instances.
	var now, after []instance.InstanceMem
	var sumShares int64
	var sumTarget int64
	for i, in := range ins {
		a, v := planned(in, shares[i], prof, custom)
		now = append(now, running(in))
		after = append(after, a)
		sumShares += int64(shares[i])
		sumTarget += int64(a.SharedBuffersMB)
		var share *int
		if !par.Reset {
			s := shares[i]
			share = &s
		}
		ecs := int64(v.EffectiveCacheSizeMB) * mibBytes
		wm := int64(a.WorkMemMB) * mibBytes
		out.Proposed.Instances = append(out.Proposed.Instances, ProposedInstance{InstanceID: in.ID, ShareMegabytes: share,
			SharedBuffersBytes: int64(a.SharedBuffersMB) * mibBytes, EffectiveCacheSizeBytes: ecs,
			MaintenanceWorkMemBytes: int64(a.MaintenanceWorkMemMB) * mibBytes, WorkMemBytes: wm, Role: in.Role})
		if int64(a.SharedBuffersMB)*mibBytes < in.SharedBuffersBytes {
			out.Lowered = append(out.Lowered, Lowered{InstanceID: in.ID, CurrentSharedBuffersByte: in.SharedBuffersBytes, ProposedSharedBufferByte: int64(a.SharedBuffersMB) * mibBytes})
			out.Changes = append(out.Changes, fmt.Sprintf("lowers the shared buffers of instance %d from %d to %d MiB", in.ID, in.SharedBuffersBytes/mibBytes, a.SharedBuffersMB))
		}
		eff := in.ShareMB
		if eff <= 0 {
			eff = in.QuotaMB
		}
		if !par.Reset && eff != shares[i] {
			out.Changes = append(out.Changes, fmt.Sprintf("sets the share of instance %d to %d MiB", in.ID, shares[i]))
		}
	}
	propQuota := max(sumShares, 512)
	if par.Reset {
		propQuota = int64(quota)
	}
	out.Proposed.QuotaMegabytes = propQuota
	if propQuota != out.Current.QuotaMegabytes {
		out.Changes = append(out.Changes, fmt.Sprintf("changes the quota from %d to %d MiB", out.Current.QuotaMegabytes, propQuota))
	}
	if out.Proposed.Profile != out.Current.Profile {
		out.Changes = append(out.Changes, fmt.Sprintf("changes the profile from %s to %s", out.Current.Profile, out.Proposed.Profile))
	}
	cp := par.Calc
	if sv.CeilingPercent > 0 {
		cp.CeilingPercent = sv.CeilingPercent
	}
	calc := instance.MemoryCalc(P, now, after, cp)
	out.Calculation = BuildCalculation(sv.ServerID, calc, now, after, rolesOf(ins), cp)
	ceilingBytes := calc.CeilingBytes
	if !par.Reset && sumShares > availMB {
		out.CannotFit = append(out.CannotFit, CannotFit{CannotPhysical, fmt.Sprintf("the shares need %d MiB and the server may give %d MiB (its memory less the reserve)", sumShares, availMB)})
	}
	for _, a := range after {
		if int64(a.SharedBuffersMB)*mibBytes > ceilingBytes {
			out.CannotFit = append(out.CannotFit, CannotFit{CannotSingle, fmt.Sprintf("instance %d needs %d MiB of shared buffers and the ceiling of the server is %d MiB: fewer tables, more memory, or more servers and a rebalance", a.ID, a.SharedBuffersMB, ceilingBytes/mibBytes)})
			break
		}
	}
	for _, r := range calc.Refused {
		reason := CannotCeiling
		if r.Reason == instance.ReasonOvercommitted {
			reason = CannotOver
		}
		out.CannotFit = append(out.CannotFit, CannotFit{reason, r.Detail})
	}
	if propQuota > instanceMaxQuota {
		out.CannotFit = append(out.CannotFit, CannotFit{CannotQuota, fmt.Sprintf("the quota would be %d MiB, above the largest %d MiB", propQuota, instanceMaxQuota)})
	}
	out.CanFit = len(out.CannotFit) == 0
	out.NeedsRestart = len(out.Changes) > 0
	_ = sumTarget
	return out
}

// instanceMaxQuota is the largest quota of the contract in MiB.
const instanceMaxQuota = 1 << 24

func profileName(p instance.Profile) string {
	if p == "" {
		return string(instance.ProfileBalanced)
	}
	return string(p)
}

func rolesOf(ins []AdviceInstance) map[int]string {
	m := map[int]string{}
	for _, in := range ins {
		m[in.ID] = in.Role
	}
	return m
}

// Advise is the advice for the servers of the cluster; servers is the list the request named (all when empty).
func Advise(servers []AdviceServer, par AdviceParams, now time.Time) Advice {
	var adv Advice
	adv.GeneratedAt = now.UTC()
	adv.Assumptions.BudgetPercent = par.BudgetPercent
	adv.Assumptions.ServerMemoryCeilingPercent = par.Calc.CeilingPercent
	adv.Assumptions.Profile = profileName(par.Profile)
	adv.Servers = []ServerAdvice{}
	sort.Slice(servers, func(i, j int) bool { return servers[i].ServerID < servers[j].ServerID })
	cannot, changed := 0, 0
	for _, sv := range servers {
		a := AdviseServer(sv, par)
		if !a.CanFit {
			cannot++
		} else if a.NeedsRestart {
			changed++
		}
		adv.Servers = append(adv.Servers, a)
	}
	adv.Revision = Revision(servers, par)
	adv.AdviceID = adv.Revision[:12] + now.UTC().Format("150405")
	switch {
	case len(servers) == 0:
		adv.Summary = "There is no server to advise."
	case cannot == 0 && changed == 0:
		adv.Summary = "Every server already has the memory its warm tables need."
	case cannot == 0:
		adv.Summary = fmt.Sprintf("%d of %d servers need a change of memory; every one of them can be advised.", changed, len(servers))
	default:
		adv.Summary = fmt.Sprintf("%d of %d servers cannot hold their warm tables with the memory they have; see the reasons of each. When some servers have room, a rebalance can divide the demand.", cannot, len(servers))
	}
	return adv
}

// Revision is the token of every input of an advice (the instances, their sizes rounded up to a MiB, their settings, overrides, staged records and
// the parameters): the apply is refused when the inputs changed since the advice was made.
func Revision(servers []AdviceServer, par AdviceParams) string {
	type inst struct {
		AdviceInstance
		DemandMB int64 `json:"demandMB"`
	}
	type srv struct {
		AdviceServer
		Instances []inst `json:"instances"`
	}
	cp := make([]srv, 0, len(servers))
	for _, s := range servers {
		x := srv{AdviceServer: s}
		x.AdviceServer.Instances = nil
		for _, in := range s.Instances {
			d := in.DemandBytes
			in.DemandBytes = 0
			x.Instances = append(x.Instances, inst{in, ceilDiv(d, mibBytes)})
		}
		sort.Slice(x.Instances, func(i, j int) bool { return x.Instances[i].ID < x.Instances[j].ID })
		cp = append(cp, x)
	}
	sort.Slice(cp, func(i, j int) bool { return cp[i].ServerID < cp[j].ServerID })
	b, _ := json.Marshal(struct {
		S []srv
		P AdviceParams
	}{cp, par})
	h := md5.Sum(b) //nolint:gosec // see the import
	return hex.EncodeToString(h[:])
}

// ServerCalculation is the schema ServerMemoryCalculation.
type ServerCalculation struct {
	ServerID        string               `json:"serverId"`
	PhysicalBytes   int64                `json:"physicalBytes"`
	CeilingPercent  int                  `json:"ceilingPercent"`
	CeilingBytes    int64                `json:"ceilingBytes"`
	Now             MemoryFigures        `json:"now"`
	After           MemoryFigures        `json:"after"`
	AboveCeilingNow bool                 `json:"aboveCeilingNow"`
	Refused         []CalculationRefusal `json:"refused"`
	Instances       []CalculationInst    `json:"instances"`
}

// MemoryFigures is the schema MemoryFigures.
type MemoryFigures struct {
	TakenBytes    int64 `json:"takenBytes"`
	BackendsBytes int64 `json:"backendsBytes"`
	ReserveBytes  int64 `json:"reserveBytes"`
	LeftBytes     int64 `json:"leftBytes"`
}

// CalculationRefusal is a reason of the calculator.
type CalculationRefusal struct {
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

// CalculationInst is one instance of a calculation.
type CalculationInst struct {
	InstanceID         int    `json:"instanceId"`
	Role               string `json:"role"`
	SharedBuffersBytes int64  `json:"sharedBuffersBytes"`
	BackendsBytes      int64  `json:"backendsBytes"`
	WorkMemBytes       int64  `json:"workMemBytes"`
	MaxConnections     int    `json:"maxConnections"`
	After              struct {
		SharedBuffersBytes int64 `json:"sharedBuffersBytes"`
		BackendsBytes      int64 `json:"backendsBytes"`
	} `json:"after"`
}

func figs(f instance.Figures) MemoryFigures {
	return MemoryFigures{TakenBytes: f.Taken, BackendsBytes: f.Backends, ReserveBytes: f.Reserve, LeftBytes: f.Left}
}

// BuildCalculation turns the result of the calculator into the schema (the advice and the what-if tool give the same figures).
func BuildCalculation(serverID string, r instance.CalcResult, now, after []instance.InstanceMem, roles map[int]string, p instance.CalcParams) ServerCalculation {
	c := ServerCalculation{ServerID: serverID, PhysicalBytes: r.PhysicalBytes, CeilingPercent: p.CeilingPercent, CeilingBytes: r.CeilingBytes,
		Now: figs(r.Now), After: figs(r.After), AboveCeilingNow: r.AboveCeilingNow, Refused: []CalculationRefusal{}, Instances: []CalculationInst{}}
	for _, x := range r.Refused {
		c.Refused = append(c.Refused, CalculationRefusal{Reason: x.Reason, Detail: x.Detail})
	}
	for i, n := range now {
		one := func(m instance.InstanceMem) int64 {
			return instance.BackendsBytes([]instance.InstanceMem{m}, p)
		}
		ci := CalculationInst{InstanceID: n.ID, Role: roles[n.ID], SharedBuffersBytes: int64(n.SharedBuffersMB) * mibBytes, BackendsBytes: one(n),
			WorkMemBytes: int64(max(n.WorkMemMB, 4)) * mibBytes, MaxConnections: max(n.MaxConnections, 0)}
		if ci.MaxConnections == 0 {
			ci.MaxConnections = 100
		}
		if i < len(after) {
			ci.After.SharedBuffersBytes = int64(after[i].SharedBuffersMB) * mibBytes
			ci.After.BackendsBytes = one(after[i])
		}
		c.Instances = append(c.Instances, ci)
	}
	return c
}
