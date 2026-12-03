// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// legacyMemorySettings is the formula of 0.2.0, kept as the reference of test 15.1.
func legacyMemorySettings(mb int) map[string]string {
	return map[string]string{
		"shared_buffers":       strconv.Itoa(mb/4) + "MB",
		"effective_cache_size": strconv.Itoa(mb/2) + "MB",
		"maintenance_work_mem": strconv.Itoa(min(mb/16, 2048)) + "MB",
	}
}

// 15.1: balanced is the values of 0.2.0 byte for byte, for every power of two and its neighbours from 512 MiB to 2^24 MiB.
func TestBalancedIsTheValuesOf020(t *testing.T) {
	check := func(mb int) {
		for _, p := range []Profile{"", ProfileBalanced} {
			v, err := MemoryPlan(MemoryInput{ShareMB: mb, Profile: p})
			if err != nil {
				t.Fatal(err)
			}
			got, want := v.Settings(), legacyMemorySettings(mb)
			if len(got) != 3 {
				t.Fatalf("%d: %v has more than the three settings", mb, got)
			}
			for k, w := range want {
				if got[k] != w {
					t.Errorf("%d MiB %s: %s = %s, want %s", mb, p, k, got[k], w)
				}
			}
			g := MemorySettings(mb)
			for k, w := range want {
				if g[k] != w {
					t.Errorf("MemorySettings(%d): %s = %s, want %s", mb, k, g[k], w)
				}
			}
			if len(g) != 3 {
				t.Errorf("MemorySettings(%d) = %v", mb, g)
			}
		}
	}
	for n := 512; n <= 1<<24; n *= 2 {
		check(n - 1)
		check(n)
		check(n + 1)
	}
	for mb := 512; mb < 5000; mb += 7 {
		check(mb)
	}
}

func TestProfiles(t *testing.T) {
	v, _ := MemoryPlan(MemoryInput{ShareMB: 10000, Profile: ProfileCache})
	if v.SharedBuffersMB != 4000 || v.EffectiveCacheSizeMB != 6000 || v.MaintenanceWorkMemMB != 625 || v.WorkMemMB != nil {
		t.Errorf("cache: %+v", v)
	}
	v, _ = MemoryPlan(MemoryInput{ShareMB: 10000, Profile: ProfileAnalytic, MaxConnections: 100})
	// shared buffers 2500, (10000-2500)/4/100 = 18
	if v.SharedBuffersMB != 2500 || v.EffectiveCacheSizeMB != 6000 || v.MaintenanceWorkMemMB != 1250 || v.WorkMemMB == nil || *v.WorkMemMB != 18 {
		t.Errorf("analytic: %+v", v)
	}
	if s := v.Settings(); s["work_mem"] != "18MB" {
		t.Errorf("work_mem: %v", s)
	}
	v, _ = MemoryPlan(MemoryInput{ShareMB: 512, Profile: ProfileAnalytic, MaxConnections: 5000})
	if *v.WorkMemMB != 4 {
		t.Errorf("work_mem floor: %d", *v.WorkMemMB)
	}
	v, _ = MemoryPlan(MemoryInput{ShareMB: 1 << 24, Profile: ProfileAnalytic, MaxConnections: 10})
	if *v.WorkMemMB != 256 || v.MaintenanceWorkMemMB != 4096 {
		t.Errorf("analytic caps: %+v", v)
	}
	wm := 32
	c := &CustomRatios{SharedBuffers: 0.3, EffectiveCacheSize: 0.5, MaintenanceWorkMem: 0.1, MaintenanceWorkMemMaxMB: 500, WorkMemMB: &wm}
	v, err := MemoryPlan(MemoryInput{ShareMB: 10000, Profile: ProfileCustom, Custom: c})
	if err != nil || v.SharedBuffersMB != 3000 || v.EffectiveCacheSizeMB != 5000 || v.MaintenanceWorkMemMB != 500 || *v.WorkMemMB != 32 {
		t.Errorf("custom: %v %+v", err, v)
	}
	if c.Warning() == "" {
		t.Error("no warning for a shared_buffers share of 0.3")
	}
	if !ProfileCache.Provisional() || ProfileBalanced.Provisional() || Profile("").Provisional() {
		t.Error("the label provisional is on the wrong profiles")
	}
}

func TestCustomRatiosAreChecked(t *testing.T) {
	ok := CustomRatios{SharedBuffers: 0.2, EffectiveCacheSize: 0.5, MaintenanceWorkMem: 0.05, MaintenanceWorkMemMaxMB: 1024}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(*CustomRatios){
		"shared too large":      func(c *CustomRatios) { c.SharedBuffers = 0.41 },
		"shared too small":      func(c *CustomRatios) { c.SharedBuffers = 0.04 },
		"cache below shared":    func(c *CustomRatios) { c.EffectiveCacheSize = 0.1 },
		"max maintenance small": func(c *CustomRatios) { c.MaintenanceWorkMemMaxMB = 63 },
		"work_mem":              func(c *CustomRatios) { w := 2000; c.WorkMemMB = &w },
		"maintenance too large": func(c *CustomRatios) { c.MaintenanceWorkMem = 0.26 },
	}
	for name, mut := range bad {
		c := ok
		mut(&c)
		if c.Validate() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := MemoryPlan(MemoryInput{ShareMB: 1000, Profile: "x"}); err == nil {
		t.Error("an unknown profile was planned")
	}
	if _, err := MemoryPlan(MemoryInput{ShareMB: 1000, Profile: ProfileCustom}); err == nil {
		t.Error("custom without ratios was planned")
	}
}

// 15.2: the expressions of the formula are not written anywhere else.
func TestTheFormulaIsInOnePlace(t *testing.T) {
	if os.Getenv("KINGRES_TEST_BIN") != "" {
		t.Skip("a prebuilt test binary outside the source tree (KINGRES_TEST_BIN): the unit run in the tree makes this check")
	}
	for _, dir := range []string{"../cluster", "../localsettings"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		if len(files) == 0 {
			t.Fatalf("no files in %s", dir)
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			b, _ := os.ReadFile(f)
			for _, bad := range []string{"mb/4", "mb/2", "mb/16", "mb / 4", "mb / 2", "mb / 16"} {
				if strings.Contains(string(b), bad) {
					t.Errorf("%s contains %q: use instance.MemoryExtra", f, bad)
				}
			}
		}
	}
}

const gib = int64(1) << 30

func im(sb int) InstanceMem { return InstanceMem{SharedBuffersMB: sb, MaintenanceWorkMemMB: 64} }

// The ceiling refuses at the boundary plus one megabyte and accepts at the boundary; the sum over the instances counts.
func TestCalculatorCeiling(t *testing.T) {
	M := 64 * gib // ceiling 32 GiB
	p := DefaultCalcParams()
	now := []InstanceMem{im(8192), im(8192)}
	at := []InstanceMem{im(16384), im(16384)}
	if r := MemoryCalc(M, now, at, p); len(r.Refused) != 0 {
		t.Errorf("at the boundary: %+v", r.Refused)
	}
	over := []InstanceMem{im(16384), im(16385)}
	r := MemoryCalc(M, now, over, p)
	if len(r.Refused) != 1 || r.Refused[0].Reason != ReasonCeiling {
		t.Errorf("one MiB over: %+v", r.Refused)
	}
	// An existing state above the ceiling is shown, not refused; a change that does not raise taken is allowed, one that raises it is refused.
	above := []InstanceMem{im(16384), im(16384), im(16384)}
	r = MemoryCalc(M, above, above, p)
	if !r.AboveCeilingNow || len(r.Refused) != 0 {
		t.Errorf("the existing state: %+v", r)
	}
	lower := []InstanceMem{im(16384), im(16384), im(8192)}
	if r = MemoryCalc(M, above, lower, p); len(r.Refused) != 0 {
		t.Errorf("a lowering was refused: %+v", r.Refused)
	}
	higher := []InstanceMem{im(16384), im(16384), im(16385)}
	if r = MemoryCalc(M, above, higher, p); len(r.Refused) == 0 {
		t.Error("a raise above the ceiling was accepted")
	}
}

func TestCalculatorOvercommit(t *testing.T) {
	M := 8 * gib
	p := DefaultCalcParams()
	p.CeilingPercent = 60
	now := []InstanceMem{im(1024)}
	// a large work_mem: 100 connections x (8 + 2 x 256) MiB
	after := []InstanceMem{{SharedBuffersMB: 1024, WorkMemMB: 256, MaintenanceWorkMemMB: 64}}
	r := MemoryCalc(M, now, after, p)
	found := false
	for _, x := range r.Refused {
		if x.Reason == ReasonOvercommitted {
			found = true
		}
	}
	if !found {
		t.Errorf("a large work_mem was not refused: %+v", r)
	}
	// Already overcommitted and not raised: allowed.
	if r = MemoryCalc(M, after, after, p); len(r.Refused) != 0 {
		t.Errorf("the existing state was refused: %+v", r.Refused)
	}
	// The reserve is at least 1 GiB.
	if r = MemoryCalc(2*gib, nil, nil, DefaultCalcParams()); r.Now.Reserve != gib {
		t.Errorf("reserve %d", r.Now.Reserve)
	}
	if r = MemoryCalc(64*gib, nil, nil, DefaultCalcParams()); r.Now.Reserve != 64*gib/10 {
		t.Errorf("reserve %d", r.Now.Reserve)
	}
}

// The backends figure is the nominal case of the design: connections x (base + factor x work_mem) + workers x maintenance memory.
func TestCalculatorBackendFigure(t *testing.T) {
	in := InstanceMem{SharedBuffersMB: 1000, WorkMemMB: 4, MaintenanceWorkMemMB: 100, MaxConnections: 50, AutovacuumMaxWorkers: 2}
	r := MemoryCalc(64*gib, []InstanceMem{in}, []InstanceMem{in}, DefaultCalcParams())
	want := (int64(50)*(8+2*4) + int64(2)*100) * mib
	if r.Now.Backends != want || r.Now.Taken != 1000*mib {
		t.Errorf("backends %d, want %d", r.Now.Backends, want)
	}
	if r.Now.Left != 64*gib-r.Now.Taken-r.Now.Backends-r.Now.Reserve {
		t.Errorf("left %d", r.Now.Left)
	}
}
