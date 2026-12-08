// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

func countAnswered(buf *bytes.Buffer) int {
	return strings.Count(buf.String(), "could not be answered")
}

// The reason that the handler of the internal call keeps from the caller is logged once per class of text (a changed port or node id is the same class) and again only
// after avSwallowedEvery.
func TestTheReasonOfARefusedAtomicVisibilityCallIsLoggedOncePerClass(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	var a avSwallowed
	for i := 0; i < 50; i++ {
		a.log(log, fmt.Errorf("failed to connect to the socket of node %d on port %d", i, 28000+i))
	}
	a.log(log, errors.New("the extension is absent"))
	a.log(log, errors.New("failed to connect to the socket of node 9 on port 9"))
	if n := countAnswered(&buf); n != 2 {
		t.Fatalf("%d lines for two classes:\n%s", n, buf.String())
	}
	// after the interval the same class is said again
	a.mu.Lock()
	for k := range a.last {
		a.last[k] = time.Now().Add(-2 * avSwallowedEvery)
	}
	a.mu.Unlock()
	a.log(log, errors.New("the extension is absent"))
	if n := countAnswered(&buf); n != 3 {
		t.Fatalf("%d lines after the interval:\n%s", n, buf.String())
	}
}

// Many different classes cannot flood the log (the cap per minute) or the memory (the bound of the classes); only a class that is past its interval is evicted.
func TestTheLogOfSwallowedReasonsIsCappedAndBounded(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	var a avSwallowed
	for i := 0; i < 500; i++ {
		a.log(log, errors.New(strings.Repeat("x", i%40)+string(rune('a'+i%26))+string(rune('A'+i/26%26))+strings.Repeat("y", i/2)))
	}
	if n := countAnswered(&buf); n > avSwallowedPerMinute {
		t.Fatalf("%d lines in a minute, the cap is %d", n, avSwallowedPerMinute)
	}
	if len(a.last) > avSwallowedClasses {
		t.Fatalf("%d classes kept", len(a.last))
	}
	// a text is cut at a rune boundary
	buf.Reset()
	a = avSwallowed{}
	a.log(log, errors.New(strings.Repeat("\u00e9", 400)))
	if !strings.Contains(buf.String(), strings.Repeat("\u00e9", avSwallowedMaxRunes)) || strings.Contains(buf.String(), "\ufffd") {
		t.Fatalf("the cut is not at a rune: %s", buf.String())
	}
}

// A class whose line the cap per minute held back is said as soon as the next minute allows, not avSwallowedEvery later.
func TestAReasonHeldBackByTheCapIsLoggedInTheNextMinute(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	var a avSwallowed
	for i := 0; i < avSwallowedPerMinute; i++ {
		a.log(log, errors.New("reason "+string(rune('a'+i))))
	}
	a.log(log, errors.New("the held back reason"))
	if n := countAnswered(&buf); n != avSwallowedPerMinute || strings.Contains(buf.String(), "held back") {
		t.Fatalf("%d lines before the next minute:\n%s", n, buf.String())
	}
	a.mu.Lock()
	a.windowStart = time.Now().Add(-2 * time.Minute)
	a.mu.Unlock()
	a.log(log, errors.New("the held back reason"))
	if !strings.Contains(buf.String(), "held back") {
		t.Fatalf("the held back reason was not logged in the next minute:\n%s", buf.String())
	}
}

// What the dial error of the local connection says never has the service password: the connection string carries it, the error of the driver does not.
func TestADialErrorLoggedByTheHandlerHasNoServicePassword(t *testing.T) {
	const pw = "Svc-Password-Do-Not-Log-91"
	cfg, err := pgx.ParseConfig("host=/nonexistent-socket-dir port=5999 dbname=kingres_system user=kingresd password=" + pw + " sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, derr := pgx.ConnectConfig(ctx, cfg)
	if derr == nil {
		t.Fatal("the dial of a socket that is not there worked")
	}
	var buf bytes.Buffer
	var a avSwallowed
	a.log(slog.New(slog.NewTextHandler(&buf, nil)), derr)
	if countAnswered(&buf) != 1 || strings.Contains(buf.String(), pw) || strings.Contains(strings.ToLower(buf.String()), "password=") {
		t.Fatalf("the log line: %s", buf.String())
	}
}

// A node of the catalog is found by its port, not by its id: on the second server the node with id 2 runs in directory 1, and the standby with id 4 in directory 100. The
// role must be the one of the catalog.
func TestANodeOfTheCatalogIsFoundByItsPortNotByItsID(t *testing.T) {
	primary, standby := instance.Role{Role: instance.RolePrimary, Group: 1}, instance.Role{Role: instance.RoleStandby, Group: 1}
	if !primary.Writable() || standby.Writable() {
		t.Skipf("the test roles are not what Writable expects: %+v %+v", primary, standby)
	}
	lis := []cluster.LocalInstance{{ID: 1, Port: 20005, Role: primary}, {ID: 100, Port: 28033, Role: standby}, {ID: 101, Port: 0, Unfinished: true, Role: standby}, {ID: 102, Port: 28040, Unfinished: true, Role: standby}}
	for _, c := range []struct {
		port    int
		primary bool
		id      int
		ok      bool
	}{{20005, true, 1, true}, {28033, false, 100, true}, {28040, false, 0, false}, {0, true, 0, false}, {9, true, 0, false}, {20005, false, 0, false}, {28033, true, 0, false}} {
		if id, ok := instanceOfPort(lis, c.port, c.primary); id != c.id || ok != c.ok {
			t.Errorf("port %d primary %v: %d %v, want %d %v", c.port, c.primary, id, ok, c.id, c.ok)
		}
	}
}
