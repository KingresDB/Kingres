// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package bench

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// RigConfig is rig.env (design 7.1): plain KEY=VALUE lines, no shell.
type RigConfig struct {
	ID          string
	Tier        Tier
	Hosts       []string
	Root        string // harness root (the mount point of the budget file system on Tier 0)
	BudgetBytes int64
	Raw         map[string]string
}

// ParseRigEnv reads rig.env. Lines starting with # and blank lines are
// skipped; a line without = is an error, so a typo is not silently ignored.
func ParseRigEnv(text string) (*RigConfig, error) {
	raw := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(text))
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("rig.env line %d: no =", n)
		}
		raw[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
	}
	c := &RigConfig{Raw: raw, ID: raw["RIG_ID"], Tier: Tier(raw["RIG_TIER"]), Root: raw["HARNESS_ROOT"]}
	if c.ID == "" {
		return nil, fmt.Errorf("rig.env: RIG_ID is required")
	}
	if c.Tier != Tier0Rig && c.Tier != Tier1Rig {
		return nil, fmt.Errorf("rig.env: RIG_TIER must be tier0 or tier1, not %q", raw["RIG_TIER"])
	}
	if h := raw["RIG_HOSTS"]; h != "" {
		c.Hosts = strings.Fields(strings.ReplaceAll(h, ",", " "))
	}
	if c.Tier == Tier0Rig {
		b := BudgetBytes
		if s := raw["BUDGET_BYTES"]; s != "" {
			v, err := strconv.ParseInt(s, 10, 64)
			if err != nil || v <= 0 {
				return nil, fmt.Errorf("rig.env: BUDGET_BYTES %q is not a positive integer", s)
			}
			b = v
		}
		if b > BudgetBytes {
			return nil, fmt.Errorf("rig.env: BUDGET_BYTES %d exceeds the hard maximum %d (a larger budget needs a new decision of the owner)", b, BudgetBytes)
		}
		c.BudgetBytes = b
		if c.Root == "" {
			return nil, fmt.Errorf("rig.env: HARNESS_ROOT is required for tier0")
		}
	}
	return c, nil
}

// Cell is one cell of a campaign: a workload at a size with one variant
// (a read/write mix, a client count, a rate, a switch).
type Cell struct {
	Workload string
	Size     Size
	Variant  string
}

// Campaign is the fixed plan of a campaign (design 14.1), written before its
// first run.
type Campaign struct {
	ID          string
	Rig         string
	Tier        Tier
	Commit      string
	Systems     []SystemID
	Cells       []Cell
	Repetitions int
	SeedBase    int64
	Limits      string
	// Switches declared on for the campaign (name to value). A run whose
	// switches differ from these is refused (design 19.1).
	Switches map[string]string
	// Publication is the owner's decision and its date, empty until closed.
	Publication string
	// FirstCampaign is true until the first campaign is done: S5 is refused.
	FirstCampaign bool
}

// PlannedRun is one run of the plan.
type PlannedRun struct {
	Cell       Cell
	System     SystemID
	Repetition int // 1-based
	Seed       int64
}

// Validate checks the plan against the registry and the rules.
func (c *Campaign) Validate() error {
	if c.ID == "" || c.Rig == "" || c.Commit == "" {
		return fmt.Errorf("campaign needs an id, a rig and a product commit")
	}
	if strings.TrimSpace(c.Limits) == "" {
		return fmt.Errorf("campaign %s: the limits paragraph is required (H11)", c.ID)
	}
	if c.Repetitions < 1 {
		return fmt.Errorf("campaign %s: repetitions must be at least 1", c.ID)
	}
	if len(c.Systems) == 0 || len(c.Cells) == 0 {
		return fmt.Errorf("campaign %s: no systems or no cells", c.ID)
	}
	for _, s := range c.Systems {
		if s == S5 && c.FirstCampaign {
			return fmt.Errorf("campaign %s: S5 joins after the first campaign (P17-B3)", c.ID)
		}
	}
	for _, cell := range c.Cells {
		w, ok := Lookup(cell.Workload)
		if !ok {
			return fmt.Errorf("campaign %s: unknown workload %q", c.ID, cell.Workload)
		}
		if !w.HasSize(cell.Size) {
			return fmt.Errorf("campaign %s: workload %s is not run at size %s", c.ID, w.ID, cell.Size)
		}
		if cell.Size == Tier0 && c.Tier != Tier0Rig {
			return fmt.Errorf("campaign %s: the tier0 size belongs to a tier0 rig", c.ID)
		}
		if c.Tier == Tier0Rig && cell.Size != Tier0 {
			return fmt.Errorf("campaign %s: a tier0 rig runs only the tier0 size, not %s", c.ID, cell.Size)
		}
		found := false
		for _, s := range c.Systems {
			if w.RunsOn(s) {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("campaign %s: workload %s runs on none of the systems of the campaign", c.ID, w.ID)
		}
	}
	return nil
}

// Plan returns the runs of the campaign in the order they are to be made.
// Repetitions are interleaved: for every cell and repetition r the systems
// are rotated by r, so no system is always first (design 7.3). The seed of a
// run is a function of the campaign seed and the run's identity, so seeds are
// distinct and a plan is reproducible.
func Plan(c *Campaign) ([]PlannedRun, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	var out []PlannedRun
	for _, cell := range c.Cells {
		w, _ := Lookup(cell.Workload)
		var sys []SystemID
		for _, s := range c.Systems {
			if w.RunsOn(s) {
				sys = append(sys, s)
			}
		}
		for r := 1; r <= c.Repetitions; r++ {
			for i := range sys {
				s := sys[(i+r-1)%len(sys)]
				out = append(out, PlannedRun{Cell: cell, System: s, Repetition: r, Seed: runSeed(c.SeedBase, cell, s, r)})
			}
		}
	}
	return out, nil
}

func runSeed(base int64, cell Cell, s SystemID, rep int) int64 {
	h := Hash(strconv.FormatInt(base, 10), cell.Workload, string(cell.Size), cell.Variant, string(s), strconv.Itoa(rep))
	b, _ := hex.DecodeString(h[:16])
	return int64(binary.BigEndian.Uint64(b) >> 1)
}

// RunID is the stable id of a planned run.
func (p PlannedRun) RunID(campaign string) string {
	v := p.Cell.Variant
	if v == "" {
		v = "base"
	}
	return fmt.Sprintf("%s-%s-%s-%s-%s-r%d", campaign, strings.ToLower(p.Cell.Workload), p.Cell.Size, v, strings.ToLower(string(p.System)), p.Repetition)
}

// CheckSwitches refuses a run in which a switch of phases 20 to 24 is on that
// the campaign does not declare, or off where it declares it on.
func CheckSwitches(declared, actual map[string]string) error {
	names := map[string]bool{}
	for k := range declared {
		names[k] = true
	}
	for k := range actual {
		names[k] = true
	}
	var diff []string
	for k := range names {
		if declared[k] != actual[k] {
			diff = append(diff, fmt.Sprintf("%s (declared %q, found %q)", k, declared[k], actual[k]))
		}
	}
	if len(diff) > 0 {
		sort.Strings(diff)
		return fmt.Errorf("switches differ from the campaign: %s", strings.Join(diff, "; "))
	}
	return nil
}

// CheckCoverage compares the plan with the list of runs of the campaign file
// (H9): every planned run must be listed, valid or invalid; no run may be
// dropped, and a run that is not in the plan is refused (a selection).
func CheckCoverage(plan []PlannedRun, campaign string, listed map[string]bool) error {
	want := map[string]bool{}
	for _, p := range plan {
		want[p.RunID(campaign)] = true
	}
	var missing, extra []string
	for id := range want {
		if !listed[id] {
			missing = append(missing, id)
		}
	}
	for id := range listed {
		if !want[id] {
			extra = append(extra, id)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 || len(extra) > 0 {
		return fmt.Errorf("campaign %s: %d planned runs are not listed %v; %d listed runs are not in the plan %v", campaign, len(missing), head(missing), len(extra), head(extra))
	}
	return nil
}

func head(s []string) []string {
	if len(s) > 3 {
		return append(append([]string(nil), s[:3]...), "...")
	}
	return s
}
