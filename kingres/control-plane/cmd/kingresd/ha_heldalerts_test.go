// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"strings"
	"testing"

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
