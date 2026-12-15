// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// The contract requires both members of features when features is given; a request that names one only is refused and never read as "the other is off".
func TestInitFeaturesNameBothMembersOrNone(t *testing.T) {
	yes, no := true, false
	for name, c := range map[string]struct {
		f    *api.InitFeatureFlags
		want []string
	}{
		"omitted":         {nil, nil},
		"both":            {&api.InitFeatureFlags{Sharding: &yes, Ledger: &no}, nil},
		"sharding only":   {&api.InitFeatureFlags{Sharding: &yes}, []string{"/features/ledger"}},
		"ledger only":     {&api.InitFeatureFlags{Ledger: &yes}, []string{"/features/sharding"}},
		"an empty object": {&api.InitFeatureFlags{}, []string{"/features/sharding", "/features/ledger"}},
	} {
		req := api.InitClusterRequest{ClusterName: "c", Admin: api.AdminAccount{Username: "admin", Password: "a-long-password-1"}, MemoryQuota: api.MemoryQuota{TotalMegabytes: 1024}, Features: c.f}
		req.DataPaths.DataDirectory = t.TempDir()
		var got []string
		for _, e := range ValidateInit(req, req.DataPaths.DataDirectory) {
			if len(e.Field) > 9 && e.Field[:9] == "/features" {
				got = append(got, e.Field)
			}
		}
		if len(got) != len(c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: %v, want %v", name, got, c.want)
			}
		}
	}
}
