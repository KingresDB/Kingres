// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

func tableObjects(names ...string) []cdcstore.Object {
	var out []cdcstore.Object
	for _, n := range names {
		out = append(out, cdcstore.Object{Side: "target", Kind: "table", Name: n, State: "created"}, cdcstore.Object{Side: "target", Kind: "trigger", Name: n, State: "created"})
	}
	return out
}

// A start that failed in the middle left the tables it had made, and the mirror could not be removed ("The mirror still has 1 recorded objects"): what is gone is
// recorded as dropped, what was released as left, and an empty table that the mirror still guards is dropped.
func TestAbandonClosesTheTablesOfAFailedStart(t *testing.T) {
	d, rr, n := nativeDriver("failed")
	d.Cut = &cutObjects{objs: tableObjects("app.empty", "app.gone", "app.released")}
	n.owners = map[string]string{"app.empty": cdcguard.OwnerRole(4), "app.released": "alice"}
	if err := d.clearTargetTables(context.Background(), 4); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"target table app.empty dropped", "target trigger app.empty dropped", "target table app.gone dropped", "target table app.released left", "target trigger app.released left"} {
		if !slices.Contains(rr.objects, want) {
			t.Errorf("missing %q: %v", want, rr.objects)
		}
	}
	routed := strings.Join(n.routed, "\n")
	if !strings.Contains(routed, `DROP TABLE "app"."empty"`) || strings.Contains(routed, "released") || strings.Contains(routed, "gone") {
		t.Errorf("only the empty guarded table is dropped: %s", routed)
	}
}

func TestAbandonKeepsATableWithRowsAndItsRecord(t *testing.T) {
	d, rr, n := nativeDriver("failed")
	d.Cut = &cutObjects{objs: tableObjects("app.full")}
	n.owners = map[string]string{"app.full": cdcguard.OwnerRole(4)}
	n.routeErr = errors.New("ERROR: " + tableNotEmpty + " (SQLSTATE P0001)")
	err := d.clearTargetTables(context.Background(), 4)
	if err == nil || !strings.Contains(err.Error(), "app.full") || len(rr.objects) != 0 {
		t.Fatalf("a table with rows stays: %v %v", err, rr.objects)
	}
	// any other failure keeps the record too
	n.routeErr = errors.New("no router")
	if err := d.clearTargetTables(context.Background(), 4); err == nil || len(rr.objects) != 0 {
		t.Fatalf("%v %v", err, rr.objects)
	}
}

func TestAbandonNeverDropsATableOfAnActiveMirror(t *testing.T) {
	d, rr, n := nativeDriver("streaming")
	d.Cut = &cutObjects{objs: tableObjects("app.t")}
	n.owners = map[string]string{"app.t": cdcguard.OwnerRole(4)}
	if err := d.clearTargetTables(context.Background(), 4); err == nil || len(rr.objects) != 0 || len(n.routed) != 0 {
		t.Fatalf("%v %v %v", err, rr.objects, n.routed)
	}
}

func TestAbandonDropsTheRolesOfAStartThatMadeNoTable(t *testing.T) {
	d, _, n := nativeDriver("failed")
	d.Cut = &cutObjects{}
	if err := d.clearTargetTables(context.Background(), 4); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(n.execs["s1"], "\n"); !strings.Contains(got, "DROP ROLE IF EXISTS") || strings.Contains(got, "REVOKE") {
		t.Errorf("the roles of the mirror: %s", got)
	}
}

func TestAbandonSaysWhatToDoWhenATableCannotBeDropped(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{&pgconn.PgError{Code: "2BP01", Detail: "view app.v depends on table app.t"}, "view app.v"},
		{&pgconn.PgError{Code: "55P03"}, "in use"},
		{errors.New(tableChanged), "owner"},
	} {
		d, rr, n := nativeDriver("failed")
		d.Cut = &cutObjects{objs: tableObjects("app.t")}
		n.owners = map[string]string{"app.t": cdcguard.OwnerRole(4)}
		n.routeErr = c.err
		if err := d.clearTargetTables(context.Background(), 4); err == nil || !strings.Contains(err.Error(), c.want) || len(rr.objects) != 0 {
			t.Errorf("%s: %v %v", c.want, err, rr.objects)
		}
	}
}

// A table that the start made and could not guard (the distribution failed) is named, not left without a word and not dropped.
func TestAbandonNamesATableThatWasMadeAndNotGuarded(t *testing.T) {
	d, rr, n := nativeDriver("failed")
	d.ServiceRole = "svc"
	d.Cut = &cutObjects{objs: []cdcstore.Object{{Side: "target", Kind: "table", Name: "app.t", State: "planned"}}}
	n.owners = map[string]string{"app.t": "svc"}
	err := d.clearTargetTables(context.Background(), 4)
	if err == nil || !strings.Contains(err.Error(), "app.t") || len(rr.objects) != 0 || len(n.routed) != 0 || !slices.Contains(rr.events, codeTableLeft) {
		t.Fatalf("%v %v %v %v", err, rr.objects, n.routed, rr.events)
	}
	// once it is gone the record closes
	n.owners = nil
	if err := d.clearTargetTables(context.Background(), 4); err != nil || !slices.Contains(rr.objects, "target table app.t dropped") {
		t.Fatalf("%v %v", err, rr.objects)
	}
}
