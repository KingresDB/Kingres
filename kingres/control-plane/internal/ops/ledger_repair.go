// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// A database restored from a dump has the capture triggers of its ledger tables (and the history table of an updatable one) but not the registry, so the tables
// are refused every write, ledger_enable answers that the trigger or the history table exists, and DROP TRIGGER is refused for every role (issue 105, ADR 0028).
// The repair is the act of a superuser who asked for it in the session (kingres_ledger.allow_manual_write): the ledger triggers of a table that is NOT registered may
// be dropped. This operation does it as the service role, in one transaction, and puts the table under the new chain of the restored database. The extension SQL
// is not changed; the guard of the library refuses it for a registered table, whatever this code does.

// repairRestoredHistorySuffix names the kept history table: <table>_history_old (at most 60 bytes for a table that ledger_enable accepts).
const repairRestoredHistorySuffix = "_history_old"

// RepairRestoredLedger puts a restored table, whose ledger triggers are orphaned, under a new ledger chain.
func (o *Ops) RepairRestoredLedger(ctx context.Context, db, schema, table string, req api.RepairRestoredTableLedgerRequest) error {
	mode, history, err := validateRepairRestored(req)
	if err != nil {
		return err
	}
	if _, err := sqlx.NewIdent(db); err != nil {
		return problem.New(problem.NotFound, "No such database.")
	}
	qt, err := sqlx.QualifiedIdent(schema, table)
	if err != nil {
		return problem.New(problem.NotFound, "No such table.")
	}
	return wrap(o.asService(ctx, db, func(tx pgx.Tx) error {
		if ok, err := tableExists(ctx, tx, schema, table); err != nil {
			return err
		} else if !ok {
			return problem.New(problem.NotFound, fmt.Sprintf("Table %s.%s does not exist.", schema, table))
		}
		info, err := verifyExt(ctx, tx, extguard.Ledger)
		if err != nil {
			return err
		}
		if !info.Present {
			return o.ledgerNotEnabled(ctx, db)
		}
		if mode == "updatable" && !ledgerSupportsUpdatable(info.Version) {
			return problem.New(problem.UnsupportedOp, "Updatable ledger tables need kingres_ledger 0.2; version "+info.Version+" is installed.")
		}
		if err := needCurrentLedger(ctx, tx); err != nil {
			return err
		}
		var registered, isHistory bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres.ledger_table WHERE relid = pg_catalog.to_regclass($1)),
			EXISTS (SELECT 1 FROM kingres.ledger_table WHERE history_relid = pg_catalog.to_regclass($1))`, qt.String()).Scan(&registered, &isHistory); err != nil {
			return err
		}
		if registered || isHistory {
			return problem.New(problem.Conflict, "The table is registered in the ledger: it is a ledger table or the history table of one, and is not a restored copy. Nothing was changed.")
		}
		triggers, err := orphanLedgerTriggers(ctx, tx, qt.String())
		if err != nil {
			return err
		}
		hname := table + "_ledger_history"
		hq, herr := sqlx.QualifiedIdent(schema, hname)
		hexists, htriggers := false, []string(nil)
		// Only an updatable table has a history table (append_only makes none), so in append_only mode a table of that name is the user's and is never looked at.
		if herr == nil && mode == "updatable" {
			var oid *uint32
			if err := tx.QueryRow(ctx, `SELECT c.oid FROM pg_catalog.pg_class c WHERE c.oid = pg_catalog.to_regclass($1) AND c.relkind = 'r'`, hq.String()).Scan(&oid); err != nil && err != pgx.ErrNoRows {
				return err
			}
			hexists = oid != nil
			if hexists {
				if htriggers, err = orphanLedgerTriggers(ctx, tx, hq.String()); err != nil {
					return err
				}
			}
		}
		if len(triggers) == 0 && !(mode == "updatable" && hexists) {
			return problem.New(problem.Conflict, "The table has no ledger triggers that belong to no registered ledger table, so there is nothing to repair. Nothing was changed.")
		}
		if hexists && len(htriggers) == 0 {
			// The same evidence rule for rename and drop: a table is touched only when the triggers of the ledger are on it, never because of its name.
			return problem.New(problem.Conflict, "A table named "+hname+" exists but has no triggers of the ledger, so it is not known to be a restored history table and is left alone (not renamed, not dropped). The updatable ledger needs that name: rename or drop the table yourself, then repeat. Nothing was changed.")
		}
		kept := ""
		if hexists && history == "rename" {
			kept = table + repairRestoredHistorySuffix
			if len(kept) > 63 {
				return problem.New(problem.UnsupportedOp, "The new name of the history table would be longer than 63 bytes. Nothing was changed.")
			}
			var taken bool
			if err := tx.QueryRow(ctx, `SELECT pg_catalog.to_regclass($1) IS NOT NULL`, mustQualified(schema, kept)).Scan(&taken); err != nil {
				return err
			}
			if taken {
				return problem.New(problem.Conflict, "A relation named "+kept+" exists already; rename or drop it first. Nothing was changed.")
			}
		}
		// The act of a superuser who asked for it: for this transaction only, and the library checks that the table is not registered.
		if _, err := tx.Exec(ctx, "SET LOCAL kingres_ledger.allow_manual_write = on"); err != nil {
			return err
		}
		for _, name := range triggers {
			if _, err := tx.Exec(ctx, "DROP TRIGGER "+quoteIdent(name)+" ON "+qt.String()); err != nil {
				return err
			}
		}
		if hexists {
			for _, name := range htriggers {
				if _, err := tx.Exec(ctx, "DROP TRIGGER "+quoteIdent(name)+" ON "+hq.String()); err != nil {
					return err
				}
			}
			if history == "drop" {
				if _, err := tx.Exec(ctx, "DROP TABLE "+hq.String()); err != nil {
					return err
				}
			} else if _, err := tx.Exec(ctx, "ALTER TABLE "+hq.String()+" RENAME TO "+quoteIdent(kept)); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, "SET LOCAL kingres_ledger.allow_manual_write = off"); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "SELECT kingres.ledger_enable($1::regclass, $2)", qt.String(), mode)
		return err
	}))
}

// validateRepairRestored checks the body and returns the ledger mode of the extension and the history choice.
func validateRepairRestored(req api.RepairRestoredTableLedgerRequest) (mode, history string, err error) {
	switch req.Mode {
	case "appendOnly":
		mode = "append_only"
	case "updatable":
		mode = "updatable"
	default:
		return "", "", problem.Validation("The request is invalid.", field("/mode", "must be appendOnly or updatable", "enum"))
	}
	history = req.History
	switch history {
	case "":
		history = "rename"
	case "rename", "drop":
	default:
		return "", "", problem.Validation("The request is invalid.", field("/history", "must be rename or drop", "enum"))
	}
	if !req.AcknowledgeLedgerRestart {
		return "", "", problem.Validation("The request is invalid.", field("/acknowledgeLedgerRestart", "must be true: the table starts a new ledger chain and the restored copy is not the original ledger", "required"))
	}
	return mode, history, nil
}

// orphanLedgerTriggers lists the triggers of a table whose function is a trigger function of the kingres_ledger extension (membership, not the name).
func orphanLedgerTriggers(ctx context.Context, x execer, relation string) ([]string, error) {
	rows, err := x.Query(ctx, `SELECT g.tgname::pg_catalog.text
		FROM pg_catalog.pg_trigger g
		JOIN pg_catalog.pg_proc p ON p.oid = g.tgfoid
		JOIN pg_catalog.pg_depend d ON d.classid = 'pg_catalog.pg_proc'::pg_catalog.regclass AND d.objid = p.oid AND d.deptype = 'e'
		JOIN pg_catalog.pg_extension e ON e.oid = d.refobjid AND e.extname = 'kingres_ledger'
		WHERE g.tgrelid = pg_catalog.to_regclass($1) AND NOT g.tgisinternal
		  AND p.prosrc IN ('kingres_ledger_capture', 'kingres_ledger_block_modify')
		ORDER BY g.tgname`, relation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func mustQualified(schema, name string) string {
	q, err := sqlx.QualifiedIdent(schema, name)
	if err != nil {
		return ""
	}
	return q.String()
}
