// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package applier

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// Conn is the session of the applier: the service role's connection to the coordinator of the cluster (a pgx.Conn).
type Conn interface {
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// ErrRowMissing is the anomaly that a statement affected another number of rows than the keys it carried (the target has diverged from what the stream assumes). It is
// deterministic: the caller stops the transfer and names the table.
type ErrRowMissing struct {
	Table      string
	Kind       byte
	Got, Wants int64
}

func (e *ErrRowMissing) Error() string {
	return fmt.Sprintf("applier: row_missing: a statement of kind %q on %s affected %d rows, wanted %d", string(e.Kind), e.Table, e.Got, e.Wants)
}

// ErrStale: the progress row is not what the applier remembered (a restore, another applier of the same term, a manual change). The applier reads it again.
var ErrStale = errors.New("applier: the progress row is not what was expected")

// Retryable says whether the error leaves the cluster transaction uncommitted and the same group may be tried again: a changed bucket map or primary (KS001), a
// serialization failure or deadlock, a lost connection, a shutdown.
func Retryable(err error) bool {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch {
		case pe.Code == "KS001", pe.Code == "40001", pe.Code == "40P01", pe.Code == "57P01", pe.Code == "55P03":
			return true
		case strings.HasPrefix(pe.Code, "08"):
			return true
		}
		return false
	}
	var ce *pgconn.ConnectError
	return errors.As(err, &ce)
}

// Applier applies groups of source transactions as cluster transactions.
type Applier struct {
	Planner *Planner
	Store   ProgressStore
	// Role is the requesting role: the statements of the changes run after SET LOCAL ROLE (trial V4); the fence runs as the service role before it.
	Role string
	// OwnSession says that the connection is a login of Role (incoming transfer): no SET ROLE is made, the whole transaction, the fence included, is the role's, so
	// whatever the tables run has the rights of the role; the role needs SELECT and UPDATE on the progress row. A group fails on any other session.
	OwnSession bool
	// Term is the term of the leader that runs this applier.
	Term int64
	// LockTimeout is the lock_timeout of a cluster transaction (default 5 s).
	LockTimeout string
	// Known is the progress this applier committed last. With it a group is one round trip; a mismatch with the row aborts with ErrStale.
	Known *Progress
}

// Result is what a group did.
type Result struct {
	Applied, Skipped int
	Statements       int
	Progress         Progress
	// LastCommit is the source commit time of the last transaction of the group (zero when the source gives none): the mirror's lag is the clock minus it.
	LastCommit time.Time
	// SkippedData counts the transactions with events that the progress covered and that were not applied again (a replay after a restart; anything else is a bug): the mirror logs them.
	SkippedData int
	// SkippedIDs name them (id and order), for the log.
	SkippedIDs []string
}

// ApplyGroup applies the transactions in one cluster transaction: BEGIN, the session settings, the fence's read as the service role, SET ROLE, the statements of
// the plan, RESET ROLE, the fence's update, all queued in one pipeline; the results are checked (rows affected, fence) and only then COMMIT is sent (a second round trip, because the pipeline cannot be told to commit only when the counts are right). The transactions must be in commit order. A transaction that the progress covers is
// skipped. The group commits or nothing of it does.
func (a *Applier) ApplyGroup(ctx context.Context, c Conn, txns []*cce.Txn) (Result, error) {
	role, err := sqlx.NewIdent(a.Role)
	if err != nil {
		return Result{}, err
	}
	lt := a.LockTimeout
	if lt == "" {
		lt = "5s"
	}
	if len(txns) == 0 {
		return Result{}, nil
	}
	known := a.Known
	if known == nil {
		p, err := a.ReadProgress(ctx, c)
		if err != nil {
			return Result{}, err
		}
		known = &p
	}
	if err := CheckFence(*known, a.Term); err != nil {
		return Result{}, err
	}
	rest, skipped, err := Filter(*known, txns)
	if err != nil {
		return Result{}, err
	}
	skippedData := 0
	var skippedIDs []string
	if skipped > 0 {
		kept := make(map[*cce.Txn]bool, len(rest))
		for _, t := range rest {
			kept[t] = true
		}
		for _, t := range txns {
			if !kept[t] && t.EventCount() > 0 {
				skippedData++
				skippedIDs = append(skippedIDs, fmt.Sprintf("%s@%x", t.ID, t.Position.Order))
			}
		}
	}
	if len(rest) == 0 {
		return Result{Skipped: skipped, SkippedData: skippedData, SkippedIDs: skippedIDs, Progress: *known}, nil
	}
	stmts, err := a.Planner.Plan(rest)
	if err != nil {
		return Result{}, err
	}
	last := rest[len(rest)-1].Position
	next := a.Store.Advance(*known, last)
	next.Position.Ties = cce.NextTies(known.Position, rest)
	next.Term = a.Term
	b := &pgx.Batch{}
	b.Queue("BEGIN")
	setRole, resetRole := "SET LOCAL ROLE "+role.String(), "RESET ROLE"
	if a.OwnSession {
		// fails (division by zero) on a session that is not a login of the role; session_replication_role is origin in such a session
		b.Queue("SELECT 1 / (session_user = $1::pg_catalog.name)::pg_catalog.int4", a.Role)
		setRole, resetRole = "SELECT 1", "SELECT 1"
	} else {
		b.Queue("SET LOCAL session_replication_role = origin")
	}
	b.Queue("SET LOCAL synchronous_commit = on")
	b.Queue("SET LOCAL statement_timeout = 0")
	b.Queue("SET LOCAL lock_timeout = '" + sanitizeInterval(lt) + "'")
	b.Queue("SET LOCAL search_path = pg_catalog")
	fsql, fargs := a.Store.FenceFirst()
	b.Queue(fsql, fargs...)
	b.Queue(setRole)
	for _, s := range stmts {
		b.Queue(s.SQL, s.Args...)
	}
	b.Queue(resetRole)
	lsql, largs := a.Store.FenceLast(*known, next)
	b.Queue(lsql, largs...)

	res := c.SendBatch(ctx, b)
	var berr error
	total := 10 + len(stmts)
	for i := 0; i < total && berr == nil; i++ {
		switch {
		case i == 6: // the fence's read
			var cur Progress
			cur, berr = a.Store.Read(res.QueryRow())
			// a newer leader is said first: it is the answer that ends the transfer, a stale row only makes the applier read again
			if berr == nil {
				berr = CheckFence(cur, a.Term)
			}
			if berr == nil && !sameProgress(cur, *known) {
				berr = fmt.Errorf("%w: the row holds %v term %d seq %d, remembered %v seq %d", ErrStale, cur.Position.Order, cur.Term, cur.Seq, known.Position.Order, known.Seq)
			}
		case i >= 8 && i < 8+len(stmts):
			var tag pgconn.CommandTag
			tag, berr = res.Exec()
			if s := stmts[i-8]; berr == nil && s.Rows >= 0 && tag.RowsAffected() != s.Rows {
				berr = &ErrRowMissing{Table: s.Table, Kind: s.Kind, Got: tag.RowsAffected(), Wants: s.Rows}
			}
		case i == 8+len(stmts)+1: // the fence's update
			var tag pgconn.CommandTag
			tag, berr = res.Exec()
			if berr == nil && tag.RowsAffected() != 1 {
				berr = fmt.Errorf("%w: the fenced update of the progress row changed %d rows", ErrFenced, tag.RowsAffected())
			}
		default:
			_, berr = res.Exec()
		}
	}
	cerr := res.Close()
	if berr == nil {
		berr = cerr
	}
	if berr == nil {
		// the COMMIT is its own round trip: the checks above (rows affected, the fence) are made on the results before anything is committed
		_, berr = c.Exec(ctx, "COMMIT")
	}
	if berr != nil {
		_, _ = c.Exec(context.WithoutCancel(ctx), "ROLLBACK")
		a.Known = nil
		// a failed guard of the fence is a not-null violation: read the row to say whether a newer leader holds it or it moved behind this applier's back
		var pe *pgconn.PgError
		if errors.As(berr, &pe) && pe.Code == "23502" {
			if cur, rerr := a.ReadProgress(ctx, c); rerr == nil {
				if ferr := CheckFence(cur, a.Term); ferr != nil {
					return Result{}, ferr
				}
				if !sameProgress(cur, *known) {
					return Result{}, fmt.Errorf("%w: the row holds %v seq %d, remembered %v seq %d", ErrStale, cur.Position.Order, cur.Seq, known.Position.Order, known.Seq)
				}
			}
		}
		return Result{}, berr
	}
	a.Known = &next
	return Result{Applied: len(rest), Skipped: skipped, Statements: len(stmts), Progress: next, LastCommit: rest[len(rest)-1].CommitTime, SkippedData: skippedData, SkippedIDs: skippedIDs}, nil
}

// ReadProgress reads the progress row (outside a transaction block of the applier: a read for the first group and after ErrStale).
func (a *Applier) ReadProgress(ctx context.Context, c Conn) (Progress, error) {
	q, args := a.Store.FenceFirst()
	// the same text without the lock: the row is read again, with the lock, in the cluster transaction
	q = strings.TrimSuffix(q, " FOR UPDATE")
	b := &pgx.Batch{}
	b.Queue(q, args...)
	res := c.SendBatch(ctx, b)
	p, err := a.Store.Read(res.QueryRow())
	if cerr := res.Close(); err == nil {
		err = cerr
	}
	return p, err
}

func sameProgress(a, b Progress) bool {
	return a.Seq == b.Seq && a.Term == b.Term && string(a.Position.Order) == string(b.Position.Order)
}

func sanitizeInterval(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' || r >= 'a' && r <= 'z' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "5s"
	}
	return b.String()
}
