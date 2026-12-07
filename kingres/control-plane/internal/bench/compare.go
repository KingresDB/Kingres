// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package bench

import (
	"fmt"
	"sort"
)

// NotComparable is returned when two runs may not be compared. No figure is
// printed for such a pair (design 14.3).
type NotComparable struct {
	Component string
}

func (e *NotComparable) Error() string {
	return "not comparable: " + e.Component
}

// Declared names the one component that the comparison is allowed to vary.
type Declared string

const (
	VaryNothing Declared = ""
	VaryBuild   Declared = "build"    // product version and commit
	VaryMajor   Declared = "pg_major" // the PostgreSQL major
	VarySetting Declared = "setting"  // the settings diff
	VarySystem  Declared = "system"   // the system id (a system comparison)
)

// ComparabilityKey returns the components that must agree, as name to value.
// The declared variable is left out of the key.
func ComparabilityKey(d *Descriptor, vary Declared) map[string]string {
	k := map[string]string{
		"rig.id":               d.Rig.ID,
		"rig.describe_hash":    d.Rig.DescribeHash,
		"rig.tier":             string(d.Rig.Tier),
		"workload.id":          d.Workload.ID,
		"workload.scripts":     d.Workload.ScriptsHash,
		"workload.commands":    Hash(d.Workload.Commands...),
		"workload.size":        string(d.Workload.Size),
		"workload.measure_sec": fmt.Sprint(d.Workload.MeasureSec),
		"settings.common":      d.Settings.CommonFileHash,
	}
	if vary != VaryBuild {
		k["product.version"] = d.Product.Version
		k["product.commit"] = d.Product.Commit
	}
	if vary != VaryMajor {
		k["product.pg_major"] = fmt.Sprint(d.Product.PGMajor)
	}
	if vary != VarySetting {
		k["settings.diff"] = d.Settings.SettingsDiffKey()
	}
	if vary != VarySystem {
		k["system.id"] = string(d.System.ID)
	}
	return k
}

// CompareRuns checks that two runs are comparable and, if so, returns the
// verdict for the throughput medians. It returns a *NotComparable and no
// verdict when any component differs, or when either run holds no valid
// figure. A comparison between rigs is never made.
func CompareRuns(a, b *Descriptor, vary Declared, noise float64, qualified bool) (Verdict, error) {
	if err := a.Valid(); err != nil {
		return "", err
	}
	if err := b.Valid(); err != nil {
		return "", err
	}
	ka, kb := ComparabilityKey(a, vary), ComparabilityKey(b, vary)
	names := make([]string, 0, len(ka))
	for n := range ka {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if ka[n] != kb[n] {
			return "", &NotComparable{Component: n}
		}
	}
	// Digests must agree (H8): a pair with different answers is not a pair.
	if err := digestsAgree(a, b); err != nil {
		return "", err
	}
	sa, err := throughputSummary(a)
	if err != nil {
		return "", err
	}
	sb, err := throughputSummary(b)
	if err != nil {
		return "", err
	}
	return Compare(sa, sb, noise, qualified, true), nil
}

func throughputSummary(d *Descriptor) (Summary, error) {
	v := make([]float64, 0, len(d.Repetitions))
	for _, r := range d.Repetitions {
		v = append(v, r.Throughput)
	}
	return Summarize(v)
}

func digestsAgree(a, b *Descriptor) error {
	first := func(d *Descriptor) map[string]string {
		if len(d.Repetitions) == 0 {
			return nil
		}
		return d.Repetitions[0].Digests
	}
	da, db := first(a), first(b)
	for q, x := range da {
		if y, ok := db[q]; ok && x != y {
			return fmt.Errorf("result digests differ for %s: the answers are not the same (H8)", q)
		}
	}
	return nil
}
