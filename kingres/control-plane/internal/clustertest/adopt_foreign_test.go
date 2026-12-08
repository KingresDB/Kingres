// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// Adoption of a database that SQL made (issue 59), against real kingresd processes: the connection that cluster.Service.ForeignConn opens (application name
// kingresd-adopt, event_triggers = off in its startup parameters) does not run an event trigger of the adopted database, neither the login trigger of its own start
// nor the DDL trigger of the CREATE EXTENSION of the install. The test is OWED: it needs a cluster of kingresd processes and was written without a heavy slot.
func TestAdoptionOpensConnectionsWithEventTriggersOff(t *testing.T) {
	c := clustertest.Form(t, 1)
	leader := c.Leader()
	ctx := context.Background()
	admin := leader.ServicePG("postgres")
	for _, s := range []string{`CREATE ROLE adopt_owner LOGIN`, `CREATE DATABASE adopted OWNER adopt_owner`} {
		if _, err := admin.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	db := leader.ServicePG("adopted")
	for _, s := range []string{
		`CREATE TABLE public.calls (app text)`,
		// a function in the schema of an extension, owned by a superuser: the only kind of event trigger that the preflight lets stay
		`CREATE SCHEMA evsafe`,
		`CREATE EXTENSION pg_trgm SCHEMA evsafe`,
		`CREATE FUNCTION evsafe.log_event() RETURNS event_trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO public.calls VALUES (current_setting('application_name')); END $$`,
		`CREATE EVENT TRIGGER ddl_log ON ddl_command_start EXECUTE FUNCTION evsafe.log_event()`,
		`CREATE EVENT TRIGGER login_log ON login EXECUTE FUNCTION evsafe.log_event()`,
	} {
		if _, err := db.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	// the preflight and the adoption with the ledger (its CREATE EXTENSION is the DDL that would fire the trigger)
	pre := leader.Expect(200, "GET", "/databases/adopted/adoption", nil)
	if pre["adoptable"] != true {
		t.Fatalf("not adoptable: %v", pre)
	}
	task := leader.Expect(202, "POST", "/databases/adopted/adopt", map[string]any{
		"confirm": "adopted", "ledger": map[string]any{"mode": "optIn"}, "acknowledge": []string{"event_trigger_present", "extension_unlisted"},
	})
	leader.WaitTaskDone(clustertest.TaskID(task), 4*time.Minute)

	var n int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM public.calls WHERE app = 'kingresd-adopt'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("an event trigger of the adopted database ran %d times for a connection of the adoption", n)
	}
	var ext int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM pg_extension WHERE extname = 'kingres_ledger'`).Scan(&ext); err != nil || ext != 1 {
		t.Fatalf("the ledger was not installed: %d %v", ext, err)
	}
	// the control: a new ordinary service connection does fire the login trigger (so the trigger was live all along); the connection of db was opened before the trigger existed
	leader.ServicePG("adopted")
	if err := db.QueryRow(ctx, `SELECT count(*) FROM public.calls`).Scan(&n); err != nil || n == 0 {
		t.Errorf("no ordinary connection fired the login trigger: %d %v", n, err)
	}
}
