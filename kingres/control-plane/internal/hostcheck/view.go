// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package hostcheck

import "os"

// HugePagesInfo is the schema HugePagesInfo of the contract (0.40.0).
type HugePagesInfo struct {
	HugePagesSetting string               `json:"hugePagesSetting"`
	Status           string               `json:"status"`
	Instances        []InstancePages      `json:"instances"`
	Host             *HostPages           `json:"host"`
	THP              *THPInfo             `json:"thp"`
	Swappiness       *int                 `json:"swappiness"`
	OvercommitMemory *int                 `json:"overcommitMemory"`
	OvercommitRatio  *int                 `json:"overcommitRatio"`
	Recommendations  []RecommendationView `json:"recommendations"`
	Script           ScriptInfo           `json:"script"`
}

// InstancePages is the need of one instance.
type InstancePages struct {
	InstanceID    int    `json:"instanceId"`
	NeededPages   *int64 `json:"neededPages"`
	PlannedPages  *int64 `json:"plannedPages"`
	PlannedSource string `json:"plannedSource"`
}

// HostPages are the pages of the host.
type HostPages struct {
	PageSizeKiB int   `json:"pageSizeKiB"`
	Total       int64 `json:"total"`
	Free        int64 `json:"free"`
	Reserved    int64 `json:"reserved"`
	Surplus     int64 `json:"surplus"`
}

// THPInfo is the transparent huge page setting.
type THPInfo struct {
	Enabled string `json:"enabled"`
	Defrag  string `json:"defrag"`
}

// RecommendationView is one line of the report.
type RecommendationView struct {
	Key         string  `json:"key"`
	Current     *string `json:"current"`
	Recommended string  `json:"recommended"`
	Text        string  `json:"text"`
}

// ScriptInfo says whether the root script of the package is installed.
type ScriptInfo struct {
	Present bool `json:"present"`
}

// ScriptPath is where the package installs the root script (the page shows the absolute path).
const ScriptPath = "/usr/libexec/kingres/kingres-memory-host.sh"

// Info makes the report of the contract from what the host says. Pass the pages the instances need when they were read (nil: unknown).
func (h Host) Info(needPages []int64) HugePagesInfo {
	out := HugePagesInfo{HugePagesSetting: "try", Status: "unknown", Instances: []InstancePages{}, Swappiness: h.Swappiness,
		OvercommitMemory: h.OvercommitMemory, OvercommitRatio: h.OvercommitRatio, Recommendations: []RecommendationView{}}
	for i, p := range needPages {
		p := p
		out.Instances = append(out.Instances, InstancePages{InstanceID: i + 1, NeededPages: &p, PlannedSource: "none"})
	}
	if h.PageSizeKiB != nil && h.HugePagesTotal != nil && h.HugePagesFree != nil {
		hp := &HostPages{PageSizeKiB: *h.PageSizeKiB, Total: *h.HugePagesTotal, Free: *h.HugePagesFree}
		if h.HugePagesRsvd != nil {
			hp.Reserved = *h.HugePagesRsvd
		}
		if h.HugePagesSurp != nil {
			hp.Surplus = *h.HugePagesSurp
		}
		out.Host = hp
	}
	if h.THPEnabled != nil && h.THPDefrag != nil {
		out.THP = &THPInfo{Enabled: *h.THPEnabled, Defrag: *h.THPDefrag}
	}
	for _, r := range h.Recommendations(needPages) {
		out.Recommendations = append(out.Recommendations, RecommendationView{Key: r.Key, Current: r.Current, Recommended: r.Recommended, Text: r.Text})
	}
	if _, err := os.Stat(ScriptPath); err == nil {
		out.Script.Present = true
	}
	return out
}
