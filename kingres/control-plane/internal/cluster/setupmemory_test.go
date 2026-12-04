// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"encoding/json"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

func withPhysical(t *testing.T, mb int64) {
	t.Helper()
	old := PhysicalMB
	PhysicalMB = func() (int64, bool) { return mb, mb > 0 }
	t.Cleanup(func() { PhysicalMB = old })
}

// balanced and a quota alone are accepted as in 0.2.0, even when the quota is the whole memory of the machine; a profile that puts the new server
// above a bound is refused, and the answer names the largest quota the profile fits with.
func TestTheSetupAcceptsBalancedAndRefusesAProfileTheCalculatorRefuses(t *testing.T) {
	withPhysical(t, 4096)
	for _, q := range []api.MemoryQuota{{TotalMegabytes: 4096}, {TotalMegabytes: 4096, Profile: "balanced"}} {
		if p := SetupMemoryProblem(q); p != nil {
			t.Errorf("%+v refused: %v", q, p)
		}
	}
	p := SetupMemoryProblem(api.MemoryQuota{TotalMegabytes: 4096, Profile: "analytic"})
	if p == nil || p.Code != problem.MemoryOvercommitted || p.Status != 409 {
		t.Fatalf("analytic on a quota that is the whole memory: %v", p)
	}
	res, err := SetupMemory(api.MemoryQuota{TotalMegabytes: 4096, Profile: "analytic"}, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if res.LargestQuotaMB <= 0 || res.LargestQuotaMB >= 4096 {
		t.Fatalf("the largest quota %d", res.LargestQuotaMB)
	}
	// the largest quota is accepted and one more MiB is refused
	if r, _ := SetupMemory(api.MemoryQuota{TotalMegabytes: res.LargestQuotaMB, Profile: "analytic"}, 4096); len(r.Refused) != 0 {
		t.Errorf("the largest quota %d is refused: %v", res.LargestQuotaMB, r.Refused)
	}
	if r, _ := SetupMemory(api.MemoryQuota{TotalMegabytes: res.LargestQuotaMB + 1, Profile: "analytic"}, 4096); len(r.Refused) == 0 {
		t.Errorf("a quota of %d is accepted", res.LargestQuotaMB+1)
	}
	// the ceiling: the 40 percent pool of cache on a quota of the whole memory is above the 50 percent ceiling only when it is more than half
	withPhysical(t, 8192)
	if p := SetupMemoryProblem(api.MemoryQuota{TotalMegabytes: 8192, Profile: "cache"}); p != nil {
		t.Errorf("cache at 40 percent is under the ceiling of 50 percent: %v", p)
	}
	custom := &api.MemoryCustomRatios{SharedBuffers: 0.4, EffectiveCacheSize: 0.5, MaintenanceWorkMem: 0.05, MaintenanceWorkMemMaxMB: 512}
	two := api.MemoryQuota{TotalMegabytes: 8192, Profile: "custom", Custom: custom}
	if p := SetupMemoryProblem(two); p != nil {
		t.Errorf("custom at 40 percent: %v", p)
	}
}

// A machine whose memory is not known has nothing to bound a profile with: nothing is refused and the figures say so.
func TestTheSetupOnAMachineOfUnknownMemory(t *testing.T) {
	withPhysical(t, 0)
	if p := SetupMemoryProblem(api.MemoryQuota{TotalMegabytes: 4096, Profile: "analytic"}); p != nil {
		t.Errorf("refused without a memory figure: %v", p)
	}
}

func TestTheProfileOfTheSetupRequestsIsValidated(t *testing.T) {
	good := &api.MemoryCustomRatios{SharedBuffers: 0.3, EffectiveCacheSize: 0.5, MaintenanceWorkMem: 0.05, MaintenanceWorkMemMaxMB: 512}
	for name, tc := range map[string]struct {
		q     api.MemoryQuota
		field string
	}{
		"unknown profile":   {api.MemoryQuota{TotalMegabytes: 2048, Profile: "fast"}, "/memoryQuota/profile"},
		"custom no ratios":  {api.MemoryQuota{TotalMegabytes: 2048, Profile: "custom"}, "/memoryQuota/custom"},
		"ratios with cache": {api.MemoryQuota{TotalMegabytes: 2048, Profile: "cache", Custom: good}, "/memoryQuota/custom"},
		"ratios no profile": {api.MemoryQuota{TotalMegabytes: 2048, Custom: good}, "/memoryQuota/custom"},
		"pool too large":    {api.MemoryQuota{TotalMegabytes: 2048, Profile: "custom", Custom: &api.MemoryCustomRatios{SharedBuffers: 0.6, EffectiveCacheSize: 0.7, MaintenanceWorkMem: 0.05, MaintenanceWorkMemMaxMB: 512}}, "/memoryQuota/custom"},
	} {
		errs := validateMemoryProfile(tc.q, "/memoryQuota")
		if len(errs) != 1 || errs[0].Field != tc.field {
			t.Errorf("%s: %v", name, errs)
		}
	}
	for _, q := range []api.MemoryQuota{{TotalMegabytes: 2048}, {TotalMegabytes: 2048, Profile: "balanced"}, {TotalMegabytes: 2048, Profile: "cache"},
		{TotalMegabytes: 2048, Profile: "custom", Custom: good}} {
		if errs := validateMemoryProfile(q, "/memoryQuota"); len(errs) != 0 {
			t.Errorf("%+v: %v", q, errs)
		}
	}
	// both setup requests carry the check
	req := api.InitClusterRequest{ClusterName: "c", Admin: api.AdminAccount{Username: "admin", Password: "a-long-password"},
		DataPaths: api.DataPaths{DataDirectory: "/d"}, MemoryQuota: api.MemoryQuota{TotalMegabytes: 2048, Profile: "fast"}}
	found := false
	for _, e := range ValidateInit(req, "/d") {
		found = found || e.Field == "/memoryQuota/profile"
	}
	if !found {
		t.Error("ValidateInit lets an unknown profile through")
	}
	found = false
	for _, e := range ValidateJoin(api.JoinClusterRequest{ExistingNodeAddress: "10.0.0.1:8091", Admin: api.AdminAccount{Username: "admin", Password: "x"},
		DataPaths: api.DataPaths{DataDirectory: "/d"}, MemoryQuota: &api.MemoryQuota{TotalMegabytes: 2048, Profile: "fast"}}, "/d") {
		found = found || e.Field == "/memoryQuota/profile"
	}
	if !found {
		t.Error("ValidateJoin lets an unknown profile through")
	}
}

func TestTheProfileOfTheSetupGivesTheInstanceItsValues(t *testing.T) {
	p, c := MemoryProfileOf(api.MemoryQuota{Profile: "balanced"})
	if p != "" || c != nil {
		t.Errorf("balanced is the empty profile: %q", p)
	}
	p, c = MemoryProfileOf(api.MemoryQuota{Profile: "custom", Custom: &api.MemoryCustomRatios{SharedBuffers: 0.3, EffectiveCacheSize: 0.5, MaintenanceWorkMem: 0.05, MaintenanceWorkMemMaxMB: 512}})
	if p != instance.ProfileCustom || c == nil || c.SharedBuffers != 0.3 {
		t.Errorf("custom: %q %+v", p, c)
	}
	// a request without a profile is balanced, byte for byte the three lines of 0.2.0
	prof, cu := MemoryProfileOf(api.MemoryQuota{TotalMegabytes: 4096})
	got := instance.MemoryExtra(4096, prof, cu)
	if got["shared_buffers"] != "1024MB" || got["effective_cache_size"] != "2048MB" || got["maintenance_work_mem"] != "256MB" || len(got) != 3 {
		t.Errorf("balanced lines: %v", got)
	}
}

func TestTheSetupMemoryRequestIsParsedClosed(t *testing.T) {
	q, errs := ParseSetupMemoryRequest(json.RawMessage(`{"totalMegabytes":4096,"profile":"cache"}`))
	if len(errs) != 0 || q == nil || q.Profile != "cache" {
		t.Fatalf("%+v %v", q, errs)
	}
	for _, bad := range []string{`{"totalMegabytes":4096,"x":1}`, `{"totalMegabytes":100}`, `{"totalMegabytes":4096,"profile":"custom"}`, `[1]`} {
		if _, errs := ParseSetupMemoryRequest(json.RawMessage(bad)); len(errs) == 0 {
			t.Errorf("%s accepted", bad)
		}
	}
	if q, errs := ParseSetupMemoryRequest(nil); q != nil || errs != nil {
		t.Error("a missing member is nil")
	}
}
