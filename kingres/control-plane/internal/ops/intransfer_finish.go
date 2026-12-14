// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transfer"
)

// The end of an incoming live transfer (design section 11, "The finish"): the sequences on every node and the rename of the private database to its final name. They use the
// private-database calls of the import, without the commit mark of an import task: the finish task of the transfer is the one place that calls them, every call is idempotent
// per server, and a step that is run again finds its work done.

// IncomingSeq is a sequence to set after the copy. Table and Column name the column that owns it (schema.table and column); both are empty for a sequence that no column
// owns, which is set from the source's value alone.
type IncomingSeq struct {
	Schema, Name  string
	Table, Column string
	// Source is the last value of the sequence on the source (0 when it was never used there).
	Source int64
	// NeverCalled: nextval was never called on the source (its last_value is NULL there): a descending or cycling sequence then has no position to carry; an ascending one is still
	// raised to the largest value of its column (the source's own rows may have been given explicit values). Descending: the sequence counts down (increment below zero); Cycle: it
	// wraps round at its end, so its position is not the largest or smallest value of its column (review, the sequences of the finish).
	NeverCalled, Descending, Cycle bool
}

// incomingSeqItem is the value to set for a sequence, from the source's position and the extreme value of the owning column (max for an ascending sequence, min for a
// descending one; nil when the column is empty or none owns the sequence). ok is false when nothing is to be set.
func incomingSeqItem(s IncomingSeq, extreme *int64) (it importSeqItem, ok bool) {
	if s.NeverCalled && (s.Cycle || s.Descending) {
		return it, false
	}
	it = importSeqItem{Schema: s.Schema, Name: s.Name, Value: s.Source, Table: s.Table, Column: s.Column}
	switch {
	case s.Cycle:
		// the position on the source is the truth: after a wrap the largest value of the column is far from it
		it.Mode = seqModeExact
	case s.Descending:
		it.Mode = seqModeDescending
		if extreme != nil && *extreme < it.Value {
			it.Value = *extreme
		}
	default:
		if extreme != nil && *extreme > it.Value {
			it.Value = *extreme
		}
		if it.Value <= 0 {
			return it, false
		}
	}
	return it, true
}

// incomingRetries is how many times a call to another server is tried (with a pause) before the step fails and is run again by the task engine.
const incomingRetries = 3

func incomingPause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// IncomingSequences sets, on every node, setval(seq, greatest(source last_value, max(column))). The largest value of the owning column is read as the requesting role,
// through the router (the service role reads no table of the role); the set is made as the service role in the private database, on this server and on every other.
func (o *Ops) IncomingSequences(ctx context.Context, priv, role string, items []IncomingSeq) error {
	if !importdb.HasPrefix(priv) {
		return errors.New("this database cannot be changed")
	}
	conn, err := o.IncomingRoleConn(ctx, priv, role)
	if err != nil {
		return err
	}
	var owned, free []importSeqItem
	for _, s := range items {
		if s.Table == "" || s.Column == "" {
			if it, ok := incomingSeqItem(s, nil); ok {
				it.Table, it.Column = "", ""
				free = append(free, it)
			}
			continue
		}
		ts, tn, tok := splitQualified(s.Table)
		tbl := qualifiedText(ts, tn)
		colID, cerr := sqlx.NewIdent(s.Column)
		col := colID.String()
		if !tok || tbl == "" || cerr != nil {
			_ = conn.Close(context.WithoutCancel(ctx))
			return errors.New("a sequence has an owning column that is not valid")
		}
		var extreme *int64
		if !s.NeverCalled && !s.Cycle {
			fn := "max"
			if s.Descending {
				fn = "min"
			}
			if err := conn.QueryRow(ctx, "SELECT pg_catalog."+fn+"("+col+")::pg_catalog.int8 FROM "+tbl).Scan(&extreme); err != nil {
				_ = conn.Close(context.WithoutCancel(ctx))
				return transfer.SafeError(err)
			}
		}
		if it, ok := incomingSeqItem(s, extreme); ok {
			owned = append(owned, it)
		}
	}
	_ = conn.Close(context.WithoutCancel(ctx))
	if err := o.importSequencesLocal(ctx, importSeqOp{Name: priv, Items: owned, Owner: role, Full: true}); err != nil {
		return transfer.SafeError(err)
	}
	if err := o.importSequencesLocal(ctx, importSeqOp{Name: priv, Items: free, Owner: role}); err != nil {
		return transfer.SafeError(err)
	}
	all := importSeqOp{Name: priv, Items: append(append([]importSeqItem(nil), owned...), free...), Owner: role}
	for _, s := range ids(o.others(ctx)) {
		if o.Fanout == nil {
			break
		}
		if err := o.onOther(ctx, s, func() error { return o.Fanout.Apply(ctx, s, ApplyImportSequences, all) }); err != nil {
			return fmt.Errorf("the sequences could not be set on a server: %w", err)
		}
	}
	return nil
}

func (o *Ops) onOther(ctx context.Context, server string, f func() error) error {
	var err error
	for i := 0; i < incomingRetries; i++ {
		if err = f(); err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		incomingPause(ctx, 2*time.Second)
	}
	return err
}

// IncomingRename gives the private database its final name on this server and on every other, opens it to the requesting role (the owner, PUBLIC may connect) and
// removes the marker. Every part is idempotent: a database that has the final name and no private one is taken as done, so the step can run again after a failover
// or a restart. The settings of the database are recorded as database.create writes them.
func (o *Ops) IncomingRename(ctx context.Context, priv, final, role string, buckets int) error {
	if !importdb.HasPrefix(priv) || importdb.HasPrefix(final) || !dbNameRE.MatchString(final) || protectedDB[final] {
		return errors.New("this rename is not allowed")
	}
	if o.Service == nil {
		return errors.New("the service role is not available")
	}
	if buckets <= 0 {
		buckets = 128
	}
	marker := importMarker(priv)
	servers := ids(o.others(ctx))
	// where the name stands on this server
	c, err := o.Service.ServiceConn(ctx, "postgres")
	if err != nil {
		return err
	}
	pst, perr := databaseStateOf(ctx, c, priv)
	fst, ferr := databaseStateOf(ctx, c, final)
	_ = c.Close(context.WithoutCancel(ctx))
	if perr != nil || ferr != nil {
		return errors.New("the service role cannot connect to this cluster now")
	}
	finished := fst.Exists && !pst.Exists && fst.Comment != marker
	if !finished {
		if err := o.IncomingAccess(ctx, priv, role, false); err != nil && pst.Exists {
			return err
		}
		op := importRenameOp{From: priv, To: final, Owner: role}
		if pst.Exists || (fst.Exists && fst.Comment == marker) {
			if err := o.importRenameLocal(ctx, op); err != nil {
				if errors.Is(err, errDatabaseExists) {
					return transfer.Errorf(transfer.CodeForbidden, false, "the database %s exists; the transfer cannot take the name", final)
				}
				return errors.New("the private database could not be renamed to its final name")
			}
		}
		for _, s := range servers {
			s := s
			if o.Fanout == nil {
				break
			}
			if err := o.onOther(ctx, s, func() error { return o.Fanout.Apply(ctx, s, ApplyImportRename, op) }); err != nil {
				return fmt.Errorf("a server could not take the final name: %w", err)
			}
		}
		p := dbImportParams{Database: final}
		p.Owner.Name = role
		if err := o.recordImportedSettings(ctx, p, true, buckets, "off"); err != nil {
			return errors.New("the settings of the database could not be recorded")
		}
		if err := o.openRenamed(ctx, final, role, marker); err != nil {
			return err
		}
		open := importRenameOp{From: final, To: priv, Owner: role, Open: true}
		for _, s := range servers {
			s := s
			if o.Fanout == nil {
				break
			}
			if err := o.onOther(ctx, s, func() error { return o.Fanout.Apply(ctx, s, ApplyImportRename, open) }); err != nil {
				return fmt.Errorf("a server could not open the database: %w", err)
			}
		}
		if err := o.finishRename(ctx, final, marker); err != nil {
			return err
		}
	}
	// Replayed also when this server is finished (review of 0.5.0, L4): a crash or a change of leader after the local finish and before this call leaves the marker on the other
	// servers, and the state of this server alone cannot tell. The call is idempotent (it removes the marker when it is there).
	return o.incomingFinishOthers(ctx, servers, final, priv, marker)
}

// incomingFinishOthers removes the marker of the task from the final name on every other server.
func (o *Ops) incomingFinishOthers(ctx context.Context, servers []string, final, priv, marker string) error {
	fin := importRenameOp{From: final, To: priv, Finish: true, Marker: marker}
	for _, s := range servers {
		s := s
		if o.Fanout == nil {
			break
		}
		if err := o.onOther(ctx, s, func() error { return o.Fanout.Apply(ctx, s, ApplyImportRename, fin) }); err != nil {
			return fmt.Errorf("a server could not finish the rename: %w", err)
		}
	}
	return nil
}

// IncomingDatabaseExists says whether a database of this name exists on this server.
func (o *Ops) IncomingDatabaseExists(ctx context.Context, name string) (bool, error) {
	c, err := o.Service.ServiceConn(ctx, "postgres")
	if err != nil {
		return false, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	return dbExists(ctx, c, name)
}

// IncomingLedger is a table to make a ledger table at the finish; Mode is append_only or updatable.
type IncomingLedger struct{ Schema, Name, Mode string }

// IncomingEnableLedger makes the tables ledger tables in the private database (the rows were loaded first: ledger_enable enters them as the first entries of a new
// chain, as the import does), then verifies the new chains; any finding fails the step. The requesting role is out of the database while it runs and is let in again
// at the end (the next steps read through the router as that role). The step is run again after a failover: a table that is a ledger table already is skipped.
func (o *Ops) IncomingEnableLedger(ctx context.Context, priv, role string, items []IncomingLedger) error {
	if !importdb.HasPrefix(priv) {
		return errors.New("this database cannot be changed")
	}
	if len(items) == 0 {
		return nil
	}
	if err := o.IncomingAccess(ctx, priv, role, false); err != nil {
		return err
	}
	c, err := o.serviceConnFor(ctx, priv)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	if err := requireExtensions(ctx, c, true, extguard.Ledger); err != nil {
		return err
	}
	extSchema := map[string]string{}
	for _, it := range items {
		if it.Mode != "append_only" && it.Mode != "updatable" {
			return errors.New("a ledger table has a mode that is not known")
		}
		rel := qualifiedText(it.Schema, it.Name)
		if rel == "" {
			return errors.New("a table has a name that is not valid")
		}
		var done bool
		if err := c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres.ledger_table WHERE relid = $1::pg_catalog.text::pg_catalog.regclass)`, rel).Scan(&done); err != nil {
			return transfer.SafeError(err)
		}
		if done {
			continue
		}
		if err := wrapTrust(withTrustedTable(ctx, c, it.Schema, it.Name, role, extSchema, func(tx pgx.Tx) error {
			_, e := tx.Exec(ctx, `SELECT kingres.ledger_enable($1::pg_catalog.text::pg_catalog.regclass, $2::pg_catalog.text)`, rel, it.Mode)
			return e
		}), it.Schema, it.Name); err != nil {
			return err
		}
	}
	findings, verr := ledgerVerifyLocked(ctx, c, role, extSchema)
	if verr != nil {
		return wrapTrust(verr, "", "")
	}
	if findings > 0 {
		return transfer.Errorf(transfer.CodeVerification, false, "ledger_verify reports %d findings on the new chain", findings)
	}
	return o.IncomingAccess(ctx, priv, role, true)
}
