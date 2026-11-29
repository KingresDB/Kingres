// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package rebalance

import "testing"

// The findings of check_cluster about the extensions (phase 15): a library that a managed extension needs and a server has not loaded makes a move unsafe;
// a different preload list or order is a warning that the alert preloadDiffers carries.
func TestForbiddingCoversTheExtensionFindings(t *testing.T) {
	for _, k := range []string{"extension_library_not_loaded", "extension_version_differs"} {
		if !forbidding[k] {
			t.Errorf("%s must stop a move", k)
		}
	}
	for _, k := range []string{"preload_differs", "hook_order_differs", "extension_unmanaged", "extension_partial", "registry_differs"} {
		if forbidding[k] {
			t.Errorf("%s must not stop a move", k)
		}
	}
}
