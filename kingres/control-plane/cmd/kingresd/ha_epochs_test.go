// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"testing"
)

// The epoch rule is switched on only when every member is known to keep epochs.
func TestEpochPeers(t *testing.T) {
	answers := map[string]bool{"b": true, "c": false}
	asked := 0
	p := newEpochPeers("a", func(_ context.Context, s string) (bool, error) {
		asked++
		v, ok := answers[s]
		if !ok {
			return false, errors.New("down")
		}
		return v, nil
	})
	if p.all(nil) {
		t.Fatal("no members known: the rule must stay off")
	}
	if !p.all([]string{"a"}) {
		t.Fatal("a cluster of one keeps epochs")
	}
	all := []string{"a", "b", "c"}
	p.look(context.Background(), all)
	if p.all(all) || !p.all([]string{"a", "b"}) {
		t.Fatal("c answered without epochs: the rule must stay off for a set with c")
	}
	answers["c"] = true
	asked = 0
	p.look(context.Background(), all)
	if asked != 2 || !p.all(all) {
		t.Fatalf("after the upgrade of c: asked %d, all %v", asked, p.all(all))
	}
	// A server that does not answer keeps what is known of it; one that answers without epochs was rolled back and is forgotten.
	delete(answers, "b")
	p.look(context.Background(), all)
	if !p.all(all) {
		t.Fatal("a server that is down was forgotten")
	}
	answers["b"] = false
	p.look(context.Background(), all)
	if p.all([]string{"a", "b"}) {
		t.Fatal("a server that was rolled back still counts")
	}
	if p.all([]string{"a", "b", "c", "d"}) {
		t.Fatal("a member that never answered must keep the rule off")
	}
}
