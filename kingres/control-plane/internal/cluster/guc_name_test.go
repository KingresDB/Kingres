// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import "testing"

// ServiceConnAtApp passes only plain names of settings as startup parameters (never a value that is shaped like an option or a command line).
func TestValidGUCName(t *testing.T) {
	for _, k := range []string{"lock_timeout", "default_transaction_read_only", "kingres_shard.node_conninfo", "statement_timeout"} {
		if !validGUCName(k) {
			t.Errorf("%q refused", k)
		}
	}
	for _, k := range []string{"", "Lock_Timeout", "-c", "a b", "a;b", "a=b", "search_path'"} {
		if validGUCName(k) {
			t.Errorf("%q accepted", k)
		}
	}
}
