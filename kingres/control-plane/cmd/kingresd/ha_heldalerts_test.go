// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
)

func TestHeldAlerts(t *testing.T) {
	got := heldAlerts(context.Background(), "a", []string{"a", "b", "c"}, []lease.HeldPrimary{{Group: 1, Reason: "why"}},
		func(_ context.Context, server string) ([]lease.HeldPrimary, error) {
			if server == "c" {
				return nil, errors.New("no answer")
			}
			return nil, nil
		})
	if len(got["a"]) != 1 || got["a"][0].Kind != "primaryHeldBack" || got["a"][0].Subject != "server:a|group:1" || !strings.Contains(got["a"][0].Message, "why") {
		t.Fatalf("the held server: %+v", got["a"])
	}
	if conds, ok := got["b"]; !ok || len(conds) != 0 {
		t.Fatalf("a server that holds nothing ends its alert: %+v, %v", conds, ok)
	}
	if _, ok := got["c"]; ok {
		t.Fatal("a server that does not answer keeps its alert")
	}
}

// The role file of a promotion carries two terms: Term as before (what the rebuild of a former primary compares) and
// the term the primary has, which decides between two claims. A role file of 0.5.x has only the first.
func TestPromotedRoleTerms(t *testing.T) {
	r := promotedRole(1, 4)
	if r.Term != 4 || r.PrimaryTerm != 5 || r.Order() != 5 {
		t.Fatalf("%+v", r)
	}
	for _, c := range []struct {
		role instance.Role
		want int64
	}{
		{r, 5},
		{instance.Role{Group: 1, Role: instance.RolePrimary, Term: 4}, 4}, // written by 0.5.x
	} {
		claims := claimedGroups("a", []instance.Role{c.role}, nil, nil)
		if len(claims) != 1 || claims[0].Term != c.want {
			t.Fatalf("%+v: %+v", c.role, claims)
		}
	}
}
