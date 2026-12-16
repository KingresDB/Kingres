// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

func TestGoBackPlanCanGoBack(t *testing.T) {
	avail := []api.GoBackMethodPlan{{Method: "swap", Available: true}, {Method: "copy"}}
	none := []api.GoBackMethodPlan{{Method: "swap"}, {Method: "copy"}}
	for name, tc := range map[string]struct {
		because []string
		methods []api.GoBackMethodPlan
		want    bool
	}{
		"every check passed and a method is available": {nil, avail, true},
		"an empty reason list is no reason":            {[]string{}, avail, true},
		"a check failed":                               {[]string{"ledger_in_use"}, avail, false},
		"no method is available":                       {nil, none, false},
		"no method at all":                             {nil, nil, false},
	} {
		if got := goBackPlanCan(tc.because, tc.methods); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}
