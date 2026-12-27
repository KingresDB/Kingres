// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transfer"
)

// The private database of an incoming transfer is shut once its structure is made: pg_hba.conf refuses every login to it that is not a node session or kingresd
// (instance.TransferRule.Closed). Before a step writes there, IncomingCheckDoor proves that on the server it writes on.

// IncomingCheckDoor checks, on the server of the service sessions, that the private database is shut and fit to be written: the service role owns it, pg_hba.conf
// refuses logins to it, sessions of other roles that are still open are ended, the progress schema is absent or the control plane's own, and no table reaches a
// trigger, a rule or code of a role that is not a superuser. It writes nothing to the database.
func (o *Ops) IncomingCheckDoor(ctx context.Context, priv string) error {
	if !importdb.HasPrefix(priv) {
		return errors.New("this database cannot be changed")
	}
	c, err := o.serviceConnFor(ctx, priv)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	return checkDoor(ctx, c, priv)
}

func doorRefusal(format string, args ...any) error {
	return transfer.Errorf(transfer.CodeForbidden, false, "the private database of the transfer cannot be written: "+format, args...)
}

func checkDoor(ctx context.Context, c *pgx.Conn, priv string) error {
	var owned bool
	if err := c.QueryRow(ctx, `SELECT pg_catalog.pg_get_userbyid(datdba) = current_user FROM pg_catalog.pg_database WHERE datname = pg_catalog.current_database()`).Scan(&owned); err != nil {
		return err
	}
	if !owned {
		return doorRefusal("it does not belong to the service role")
	}
	// The file as it would be loaded now: without a line that cannot be read (one that has an error and a type, as hostssl without TLS, is loaded) it is loaded as a whole by the reload below.
	var broken, local, host int
	if err := c.QueryRow(ctx, `WITH r AS (SELECT * FROM pg_catalog.pg_hba_file_rules),
			peer AS (SELECT pg_catalog.min(rule_number) AS n FROM r WHERE type = 'local' AND auth_method = 'peer' AND database = '{all}' AND user_name = '{all}')
		SELECT pg_catalog.count(*) FILTER (WHERE r.error IS NOT NULL AND r.type IS NULL),
			pg_catalog.count(*) FILTER (WHERE r.type = 'local' AND r.database = ARRAY[$1::pg_catalog.text] AND r.user_name = '{all}' AND r.auth_method = 'reject' AND r.rule_number < peer.n),
			pg_catalog.count(*) FILTER (WHERE r.type = 'host' AND r.database = ARRAY[$1::pg_catalog.text] AND r.user_name = '{all}' AND r.address = 'all' AND r.auth_method = 'reject' AND r.rule_number < peer.n)
		FROM r, peer`, priv).Scan(&broken, &local, &host); err != nil {
		return err
	}
	if broken > 0 || local == 0 || host == 0 {
		return transfer.Errorf(transfer.CodeSessionLost, true, "the private database of the transfer is not shut to logins on this server yet; the step is tried again")
	}
	if _, err := c.Exec(ctx, `SELECT pg_catalog.pg_reload_conf()`); err != nil {
		return err
	}
	if err := endOtherSessions(ctx, c); err != nil {
		return err
	}
	return checkPrivateObjects(ctx, c)
}

// endOtherSessions ends every session of the database that is not a superuser's.
func endOtherSessions(ctx context.Context, c *pgx.Conn) error {
	const others = ` FROM pg_catalog.pg_stat_activity a LEFT JOIN pg_catalog.pg_roles r ON r.rolname = a.usename
		WHERE a.datname = pg_catalog.current_database() AND a.pid <> pg_catalog.pg_backend_pid() AND a.backend_type = 'client backend' AND NOT coalesce(r.rolsuper, false)`
	for i := 0; i < withdrawAttempts; i++ {
		var n int
		if err := c.QueryRow(ctx, `SELECT pg_catalog.count(pg_catalog.pg_terminate_backend(a.pid))::pg_catalog.int4`+others).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return errors.New("sessions of other roles in the private database could not be ended")
}

// checkPrivateObjects refuses a progress schema that the control plane did not make and a table that reaches a trigger, a rule or code that is not trusted.
func checkPrivateObjects(ctx context.Context, c *pgx.Conn) error {
	var foreign string
	err := c.QueryRow(ctx, `WITH s AS (SELECT oid, nspowner FROM pg_catalog.pg_namespace WHERE nspname = 'kingres_transfer'),
			me AS (SELECT oid FROM pg_catalog.pg_roles WHERE rolname = current_user),
			t AS (SELECT c.oid, c.relname, c.relkind, c.relowner, c.relrowsecurity FROM pg_catalog.pg_class c, s WHERE c.relnamespace = s.oid)
		SELECT x FROM (
			SELECT 'the schema kingres_transfer belongs to another role' AS x FROM s, me WHERE s.nspowner <> me.oid
			UNION ALL SELECT 'kingres_transfer.' || t.relname || ' is not a table of the control plane' FROM t, me
				WHERE t.relowner <> me.oid OR t.relrowsecurity OR NOT (t.relname = 'progress' AND t.relkind = 'r' OR t.relname = 'progress_pkey' AND t.relkind = 'i')
			UNION ALL SELECT 'kingres_transfer.' || t.relname || ' has a trigger' FROM t JOIN pg_catalog.pg_trigger g ON g.tgrelid = t.oid
			UNION ALL SELECT 'kingres_transfer.' || t.relname || ' has a rule' FROM t JOIN pg_catalog.pg_rewrite w ON w.ev_class = t.oid
			UNION ALL SELECT 'kingres_transfer.' || t.relname || ' has a policy' FROM t JOIN pg_catalog.pg_policy p ON p.polrelid = t.oid
			UNION ALL SELECT 'the schema kingres_transfer has a function' FROM s JOIN pg_catalog.pg_proc p ON p.pronamespace = s.oid) v LIMIT 1`).Scan(&foreign)
	switch {
	case err == nil:
		return doorRefusal("%s; abandon the transfer and start it again", foreign)
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	rows, err := c.Query(ctx, `SELECT pg_catalog.format('%I.%I', n.nspname, c.relname) FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition AND n.nspname !~ '^pg_' AND n.nspname NOT IN ('information_schema', 'kingres')
			AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.pg_class'::pg_catalog.regclass AND d.objid = c.oid AND d.deptype = 'e') ORDER BY 1`)
	if err != nil {
		return err
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, rel := range tables {
		var what string
		if err := inTx(ctx, c, func(tx pgx.Tx) error {
			var ferr error
			what, ferr = reachFinding(ctx, tx, rel)
			return ferr
		}); err != nil {
			return fmt.Errorf("the code of %s could not be checked: %w", rel, err)
		}
		if what != "" {
			return doorRefusal("%s reaches %s, which is not trusted; abandon the transfer and start it again", rel, what)
		}
	}
	return nil
}
