// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The check of triggers, rules and untrusted code is made again in the transaction that reloads or copies a table, after its lock: what is added after
// the earlier checks is refused with table_has_code and the table is left as it is.

const codeRoleSetup = `CREATE ROLE code_u NOLOGIN NOSUPERUSER;
GRANT CREATE, USAGE ON SCHEMA public TO code_u;
SET ROLE code_u;
CREATE FUNCTION public.code_fn(text) RETURNS text IMMUTABLE LANGUAGE plpgsql AS 'BEGIN RETURN $1; END';
CREATE FUNCTION public.code_trg() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END';
RESET ROLE`

func TestIntegrationTableGoBackChecksCodeAfterLock(t *testing.T) {
	for name, add := range map[string]string{
		"trigger":    `CREATE TRIGGER late BEFORE INSERT ON orders FOR EACH ROW EXECUTE FUNCTION public.code_trg()`,
		"rule":       `CREATE RULE late AS ON INSERT TO orders WHERE new.id < 0 DO INSTEAD NOTHING`,
		"expression": `ALTER TABLE orders ADD CONSTRAINT late CHECK (public.code_fn(note) IS NOT NULL)`,
	} {
		t.Run(name, func(t *testing.T) {
			c := newSnapCluster(t)
			c.enableTableSnapshots(nil)
			c.makeOrders(50)
			d := c.in[11].Connect(t, "shop")
			exec1(t, d, codeRoleSetup)
			id := c.snapshotOf("orders", "monday")
			exec1(t, d, `DELETE FROM orders WHERE id <= 20`)
			wantN, wantSum := c.sumOf(d, "orders")
			c.o.reloadHook = func(stage string) {
				if stage == "beforeLock" {
					a := c.in[11].Connect(t, "shop")
					defer func() { _ = a.Close(context.Background()) }()
					exec1(t, a, add)
				}
			}
			tk, err := c.goBackTable("orders", id, "public.orders", nil)
			c.o.reloadHook = nil
			if err != nil || tk.State != task.Failed || failedCode(tk) != string(problem.TableHasCode) {
				t.Fatalf("the going back: %v %s %+v", err, tk.State, tk.Error)
			}
			if n, sum := c.sumOf(d, "orders"); n != wantN || sum != wantSum {
				t.Fatalf("the table was changed: %d rows, sum %d; it had %d, %d", n, sum, wantN, wantSum)
			}
		})
	}
}

func TestIntegrationTableSnapshotCopyChecksCodeUnderLock(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	c.enableTableSnapshots(nil)
	c.makeOrders(50)
	d := c.in[11].Connect(t, "shop")
	exec1(t, d, codeRoleSetup)

	// While the copy runs, rows are written and the definition of the table cannot change.
	var ddl, dml error
	c.o.copyHook = func(stage string) {
		if stage != "locked" {
			return
		}
		a := c.in[11].Connect(t, "shop")
		defer func() { _ = a.Close(ctx) }()
		exec1(t, a, `SET lock_timeout = '300ms'`)
		_, ddl = a.Exec(ctx, `CREATE TRIGGER late BEFORE INSERT ON orders FOR EACH ROW EXECUTE FUNCTION public.code_trg()`)
		_, dml = a.Exec(ctx, `UPDATE orders SET note = 'w' WHERE id = 1`)
	}
	c.snapshotOf("orders", "locked")
	var pe *pgconn.PgError
	if !errors.As(ddl, &pe) || pe.Code != "55P03" || dml != nil {
		t.Fatalf("under the lock of the copy: the definition %v, a write %v", ddl, dml)
	}

	// Code that is added after the earlier checks stops the copy.
	c.o.copyHook = func(stage string) {
		if stage == "beforeLock" {
			a := c.in[11].Connect(t, "shop")
			defer func() { _ = a.Close(ctx) }()
			exec1(t, a, `ALTER TABLE orders ADD CONSTRAINT late CHECK (public.code_fn(note) IS NOT NULL)`)
		}
	}
	tk, err := c.o.CreateTableSnapshot(ctx, clonesnap.TableSnapshotRequest{Database: "shop", Schema: "public", Table: "orders", Label: "late"}, "su2")
	if err != nil {
		t.Fatal(err)
	}
	got := c.wait(tk.ID)
	c.o.wg.Wait()
	c.o.copyHook = nil
	if got.State != task.Failed || failedCode(got) != string(problem.TableHasCode) {
		t.Fatalf("the copy: %s %+v", got.State, got.Error)
	}
}
