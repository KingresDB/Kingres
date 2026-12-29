// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import "testing"

// A role file that says primary is not enough while standby.signal is there.
func TestActsAsPrimary(t *testing.T) {
	p, s := Role{Role: RolePrimary}, Role{Role: RoleStandby}
	if !ActsAsPrimary(p, false) || ActsAsPrimary(p, true) || ActsAsPrimary(s, false) {
		t.Fatal("primary only without standby.signal")
	}
}
