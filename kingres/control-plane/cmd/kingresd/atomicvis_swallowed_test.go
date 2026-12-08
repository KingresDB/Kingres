// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
)

// The reason that the handler of the internal call keeps from the caller is logged once per text and again only after avSwallowedEvery.
func TestTheReasonOfARefusedAtomicVisibilityCallIsLoggedOncePerChange(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	var a avSwallowed
	one, two := errors.New("failed to connect to the socket of node 6"), errors.New("the extension is absent")
	for i := 0; i < 50; i++ {
		a.log(log, one)
	}
	a.log(log, two)
	a.log(log, one)
	if n := strings.Count(buf.String(), "could not be answered"); n != 2 {
		t.Fatalf("%d lines for two reasons:\n%s", n, buf.String())
	}
	// after the interval the same text is said again
	a.mu.Lock()
	a.last[one.Error()] = time.Now().Add(-2 * avSwallowedEvery)
	a.mu.Unlock()
	a.log(log, one)
	if n := strings.Count(buf.String(), "could not be answered"); n != 3 {
		t.Fatalf("%d lines after the interval:\n%s", n, buf.String())
	}
}

// A node of the catalog is found by its port, not by its id: on the second server the node with id 2 runs in directory 1, and the standby with id 4 in directory 100.
func TestANodeOfTheCatalogIsFoundByItsPortNotByItsID(t *testing.T) {
	lis := []cluster.LocalInstance{{ID: 1, Port: 20005}, {ID: 100, Port: 28033}, {ID: 101, Port: 0, Unfinished: true}, {ID: 102, Port: 28040, Unfinished: true}}
	for _, c := range []struct {
		port int
		id   int
		ok   bool
	}{{20005, 1, true}, {28033, 100, true}, {28040, 0, false}, {0, 0, false}, {9, 0, false}} {
		if id, ok := instanceOfPort(lis, c.port); id != c.id || ok != c.ok {
			t.Errorf("port %d: %d %v, want %d %v", c.port, id, ok, c.id, c.ok)
		}
	}
}
