// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clonesnap_test

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
)

func codes(n []clonesnap.Note) []string {
	var out []string
	for _, x := range n {
		out = append(out, x.Code)
	}
	return out
}

func has(n []clonesnap.Note, code string) bool {
	for _, x := range n {
		if x.Code == code {
			return true
		}
	}
	return false
}

func basePlan(reports ...clonesnap.InstanceStorage) clonesnap.PlanInput {
	return clonesnap.PlanInput{Mode: clonesnap.ModeData, Source: "shop", Settings: clonesnap.Default().Clone, Reports: reports}
}

// 16.3: the plan has the strategy, the space and the estimate of every instance, grouped by server, and a clean plan has no refusal.
func TestBuildPlanClean(t *testing.T) {
	in := basePlan(
		inst("b", 2, "primary", 10*gib, clonesnap.ShareYes),
		inst("a", 1, "primary", 10*gib, clonesnap.ShareNo),
		inst("a", 3, "standby", 10*gib, clonesnap.ShareNo),
	)
	in.Settings.MaxStandbyReplaySeconds = 3600
	p := clonesnap.BuildPlan(in)
	if len(p.Refusals) != 0 {
		t.Fatalf("refusals: %v", codes(p.Refusals))
	}
	if len(p.Servers) != 2 || p.Servers[0].ServerID != "a" || len(p.Servers[0].Instances) != 2 || p.Servers[1].ServerID != "b" {
		t.Fatalf("servers are sorted and grouped: %+v", p.Servers)
	}
	if got := p.Servers[1].Instances[0]; got.Method != "clone" || got.EstimateBasis != clonesnap.BasisShared {
		t.Fatalf("the shared instance clones: %+v", got)
	}
	if !p.Closure.WillClose || p.Closure.EstimatedSeconds != 2*(10*gib/(100*clonesnap.MiB)+1) {
		t.Fatalf("closure: %+v", p.Closure)
	}
	if p.From != nil || len(p.Carries) == 0 || len(p.LeavesOut) == 0 {
		t.Fatalf("from nil, carries and leavesOut set: %+v", p)
	}
	if !has(p.Warnings, clonesnap.WarnStandbyReplays) {
		t.Fatalf("a standby that copies is said to replay: %v", codes(p.Warnings))
	}
}

// A clone from a snapshot closes nothing (12.5).
func TestBuildPlanFromASnapshotClosesNothing(t *testing.T) {
	in := basePlan(inst("a", 1, "primary", 10*gib, clonesnap.ShareNo))
	in.From = "snap-1"
	p := clonesnap.BuildPlan(in)
	if p.Closure.WillClose || p.Closure.EstimatedSeconds != 0 || p.From == nil || *p.From != "snap-1" {
		t.Fatalf("from a snapshot: %+v", p)
	}
}

// A structure-only clone from a snapshot is not held by clone.templateMaxBytes: it is the way to make a structure of a database above the limit (11.2, 12.5), while the same
// clone of the live database is refused.
func TestBuildPlanStructureFromASnapshotIsNotHeldByTheTemplateLimit(t *testing.T) {
	in := basePlan(inst("a", 1, "primary", 300*gib, clonesnap.ShareNo))
	in.Mode = clonesnap.ModeStructure
	in.Settings.TemplateMaxBytes = 1 * gib
	if p := clonesnap.BuildPlan(in); !has(p.Refusals, clonesnap.CodeUnprocessable) {
		t.Fatalf("the live database above the limit is not refused: %v", codes(p.Refusals))
	}
	in.From = "snap-1"
	if p := clonesnap.BuildPlan(in); has(p.Refusals, clonesnap.CodeUnprocessable) {
		t.Fatalf("a snapshot above the limit is refused: %v", p.Refusals)
	}
}

// Every refusal of the plan, each by itself, and all of them at once in a stable order.
func TestBuildPlanRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		mod  func(*clonesnap.PlanInput)
		want string
	}{
		{"no room", func(p *clonesnap.PlanInput) { p.Reports[0].DataDirFreeBytes = 10 * gib }, "insufficient_disk"},
		{"shared blocks required and the instance copies", func(p *clonesnap.PlanInput) { p.Settings.RequireSharedBlocks = true }, clonesnap.CodeSharedBlocksNeeded},
		{"a server that could not be asked", func(p *clonesnap.PlanInput) { p.Unreachable = []string{"c"} }, clonesnap.CodeServerUnreachable},
		{"a tablespace in use", func(p *clonesnap.PlanInput) { p.Reports[0].TablespaceInUse = true }, clonesnap.CodeTablespaceInUse},
		{"over the closed time", func(p *clonesnap.PlanInput) { p.Settings.MaxClosedSeconds = 30 }, "closure_deadline"},
		{"a standby that was not measured", func(p *clonesnap.PlanInput) { p.Reports[1].CopyBytesPerSecond = 0 }, "standby_replay_too_long"},
		{"a structure clone of a source over the template limit", func(p *clonesnap.PlanInput) {
			p.Mode = clonesnap.ModeStructure
			p.Settings.TemplateMaxBytes = 1 * gib
		}, clonesnap.CodeUnprocessable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := basePlan(inst("a", 1, "primary", 300*gib, clonesnap.ShareNo), inst("b", 2, "standby", 5*gib, clonesnap.ShareNo))
			in.Settings.MaxStandbyReplaySeconds = 3600
			tc.mod(&in)
			p := clonesnap.BuildPlan(in)
			if !has(p.Refusals, tc.want) {
				t.Fatalf("want %s, got %v", tc.want, codes(p.Refusals))
			}
		})
	}
	t.Run("a structure clone under the limit is not refused for size", func(t *testing.T) {
		in := basePlan(inst("a", 1, "primary", 1*gib, clonesnap.ShareNo))
		in.Mode = clonesnap.ModeStructure
		if p := clonesnap.BuildPlan(in); has(p.Refusals, clonesnap.CodeUnprocessable) {
			t.Fatalf("refused: %v", p.Refusals)
		}
	})
	t.Run("every refusal at once, in a stable order", func(t *testing.T) {
		in := basePlan(inst("a", 1, "primary", 300*gib, clonesnap.ShareNo))
		in.Reports[0].DataDirFreeBytes = 10 * gib
		in.Reports[0].TablespaceInUse = true
		in.Unreachable = []string{"z"}
		one := codes(clonesnap.BuildPlan(in).Refusals)
		two := codes(clonesnap.BuildPlan(in).Refusals)
		if strings.Join(one, ",") != strings.Join(two, ",") || len(one) < 3 {
			t.Fatalf("%v / %v", one, two)
		}
	})
}

// The warnings: an estimate that rests on an assumed speed, and a forced clone that copies.
func TestBuildPlanWarnings(t *testing.T) {
	i := inst("a", 1, "primary", 50*gib, clonesnap.ShareNo)
	i.CopyBytesPerSecond = 0
	in := basePlan(i)
	in.Settings.FileCopyMethod = "clone"
	p := clonesnap.BuildPlan(in)
	if !has(p.Warnings, clonesnap.WarnEstimateAssumed) || !has(p.Warnings, clonesnap.WarnForcedClone) {
		t.Fatalf("warnings: %v", codes(p.Warnings))
	}
	if len(p.Closure.EstimateBasis) != 1 || p.Closure.EstimateBasis[0] != clonesnap.BasisAssumed {
		t.Fatalf("basis: %v", p.Closure.EstimateBasis)
	}
}
