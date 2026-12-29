// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import "testing"

// A table with a deferrable primary key is not put into a publication of the transfer: the source's own updates would fail.
func TestPreflightInRefusesADeferrableKey(t *testing.T) {
	has := func(in InInput) bool {
		for _, it := range PreflightIn(in, []string{"insert_only:public.d"}).Items {
			if it.ID == ItemDeferrableKey && it.Subject == "public.d" && it.Severity == Blocker {
				return true
			}
		}
		return false
	}
	in := InInput{Major: 18, Tables: []SourceTable{{Schema: "public", Name: "d", Persistence: 'p', DeferrableKey: true}}, Selected: []string{"public.d"}}
	if !has(in) {
		t.Error("not refused")
	}
	in.Publication = &SourcePublication{Name: "theirs", Insert: true, Update: true, Delete: true}
	if has(in) {
		t.Error("the product makes no publication then")
	}
}
