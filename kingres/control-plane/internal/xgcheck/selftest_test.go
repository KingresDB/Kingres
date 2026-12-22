// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgcheck

import "testing"

func TestSelfTest(t *testing.T) {
	for _, c := range SelfTest() {
		if c.Err != nil {
			t.Errorf("%s: %v", c.Name, c.Err)
		} else {
			t.Logf("ok: %s", c.Name)
		}
	}
}
