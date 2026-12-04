// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package local

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// Outcome of one chunk (design section 10, point 5).
type Outcome string

// The outcomes.
const (
	OutOK       Outcome = "ok"
	OutLocked   Outcome = "locked"   // 55P03: the whole table is parked on this instance for the back-off
	OutTimeout  Outcome = "timeout"  // 57014 by statement_timeout: the storage is slow, the pass of the instance stops, the chunk is halved
	OutConflict Outcome = "conflict" // a recovery conflict on a standby
	OutChanged  Outcome = "changed"  // the relation is gone or shrank: the plan is made again
	OutFailed   Outcome = "failed"
	OutGaveWay  Outcome = "gaveWay" // the stop flag or the deadline
	OutDone     Outcome = "done"    // the plan is finished
)

// Classify maps the error of a chunk to its outcome.
func Classify(err error) Outcome {
	if err == nil {
		return OutOK
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch pe.Code {
		case "55P03":
			return OutLocked
		case "57014":
			return OutTimeout
		case "40001", "40P01":
			return OutConflict
		case "22023", "42P01", "42704":
			return OutChanged
		}
	}
	return OutFailed
}

// pg_prewarm in the buffer mode, for the blocks first..last of the main fork, named with the verified schema of the extension (a quoted identifier).
func prewarmSQL(extSchemaQuoted string) string {
	return `SELECT ` + extSchemaQuoted + `.pg_prewarm($1::pg_catalog.oid::pg_catalog.regclass, 'buffer'::pg_catalog.text, 'main'::pg_catalog.text, $2::pg_catalog.int8, $3::pg_catalog.int8)`
}

const sqlR4 = `SELECT pg_catalog.pg_relation_size($1::pg_catalog.oid::pg_catalog.regclass, 'main'::pg_catalog.text) / $2::pg_catalog.int8`

// Size is R4: the size of the main fork in blocks. -1 (and no error) when the relation is gone.
func Size(ctx context.Context, q Querier, oid uint32, blockSize int64) (int64, error) {
	var n *int64
	err := q.QueryRow(ctx, sqlR4, oid, blockSize).Scan(&n)
	if err != nil {
		if Classify(err) == OutChanged {
			return -1, nil
		}
		return 0, err
	}
	if n == nil {
		return -1, nil
	}
	return *n, nil
}

// Cursor is where a slice goes on: the signature of the plan it was made for, the ordinal of the relation and the next block in it.
type Cursor struct {
	PlanSignature string `json:"planSignature"`
	Ordinal       int    `json:"ordinal"`
	Block         int64  `json:"block"`
}

// SliceParams are the limits of a slice (section 6).
type SliceParams struct {
	// ExtSchema is the verified schema of pg_prewarm, quoted as an identifier. Empty: the slice verifies the extension itself at its start (the trust
	// check of design point 2a, never cached) and uses the schema it finds; an absent or untrusted extension ends the slice with Err and no chunk.
	ExtSchema string
	// Root is the oid of the root, for R3.
	Root      uint32
	BlockSize int64
	Deadline  time.Time
	// ChunkBlocks is the upper bound of a chunk; TargetMillis the time a chunk aims for.
	ChunkBlocks  int64
	TargetMillis int64
	// ReadLimitBytesPerSecond is the token bucket: after a chunk the slice sleeps until the bytes asked fit the limit (0: no limit).
	ReadLimitBytesPerSecond int64
	// Stop is read before every chunk (the stop flag of the leader).
	Stop func() bool
	// Now and Sleep are the clock of the tests.
	Now   func() time.Time
	Sleep func(context.Context, time.Duration)
}

// Counters of a slice.
type Counters struct {
	Chunks        int64
	BlocksPassed  int64
	Locked        int64
	Timeouts      int64
	GaveWayMillis int64
	Relations     int64 // relations finished in this slice
}

// RelOutcome is what a slice did with one relation: the blocks it asked in this slice and the time it took, and how it ended there (done when the
// relation was finished, otherwise the outcome that stopped the slice in it). The leader adds the figures of the slices of one relation up.
type RelOutcome struct {
	Name        string
	Kind        string
	BlocksTotal int64
	BlocksRead  int64
	Millis      int64
	Outcome     Outcome
}

// MaxRelOutcomes is the number of relations a slice reports (the display of a run needs the first ones only).
const MaxRelOutcomes = 64

// SliceResult is the answer of a slice.
type SliceResult struct {
	Cursor   Cursor
	Counters Counters
	Outcome  Outcome
	// Relations are the relations the slice worked on, in the order of the plan, at most MaxRelOutcomes.
	Relations []RelOutcome
	// Err is the error of a slice that did not start (ErrExtensionMissing, ErrExtensionUntrusted) or a failure that is not a chunk outcome.
	Err error
	// Detail names the statement that failed when it is not a chunk.
	Detail string
}

func (p *SliceParams) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *SliceParams) sleep(ctx context.Context, d time.Duration) {
	if p.Sleep != nil {
		p.Sleep(ctx, d)
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// Slice works on the plan from the cursor until the deadline, the stop flag, the end of the plan or a chunk that is not ok. A cursor made for
// another plan signature starts the plan again (a partition came or went: the cost is a read of what is resident). Relations of size 0 are done.
// It never retries a locked chunk inside the slice and never cancels another session.
func Slice(ctx context.Context, q Querier, plan Plan, cur Cursor, p SliceParams) SliceResult {
	res := SliceResult{Cursor: cur}
	if cur.PlanSignature != plan.Signature {
		res.Cursor = Cursor{PlanSignature: plan.Signature}
	}
	if p.ExtSchema == "" {
		tr, err := VerifyTrust(ctx, q, false)
		if err != nil {
			res.Outcome, res.Err = OutFailed, err
			return res
		}
		p.ExtSchema = tr.PrewarmSchema
	}
	start := p.now()
	var asked int64
	chunk := p.ChunkBlocks
	if chunk < 1 {
		chunk = 1
	}
	sql := prewarmSQL(p.ExtSchema)
	for res.Cursor.Ordinal < len(plan.Relations) {
		rel := plan.Relations[res.Cursor.Ordinal]
		if rel.Kind != KindIndex && rel.Kind != KindToast {
			ok, err := Attached(ctx, q, rel.OID, p.Root)
			if err != nil {
				res.Outcome, res.Detail = Classify(err), "R3"
				return res
			}
			if !ok {
				res.Outcome = OutChanged
				return res
			}
		}
		size, err := Size(ctx, q, rel.OID, p.BlockSize)
		if err != nil {
			res.Outcome = Classify(err)
			return res
		}
		if size < 0 {
			res.Outcome = OutChanged
			return res
		}
		relStart, relBlocks := p.now(), int64(0)
		// note records what the slice did with this relation; it is called on every way out of the relation after its size was read.
		note := func(o Outcome) {
			if len(res.Relations) < MaxRelOutcomes {
				res.Relations = append(res.Relations, RelOutcome{Name: rel.Name, Kind: rel.Kind, BlocksTotal: size, BlocksRead: relBlocks,
					Millis: p.now().Sub(relStart).Milliseconds(), Outcome: o})
			}
		}
		for res.Cursor.Block < size {
			if (p.Stop != nil && p.Stop()) || ctx.Err() != nil {
				res.Outcome = OutGaveWay
				note(OutGaveWay)
				return res
			}
			if !p.now().Before(p.Deadline) {
				res.Outcome = OutGaveWay
				note(OutGaveWay)
				return res
			}
			last := min(res.Cursor.Block+chunk-1, size-1)
			t0 := p.now()
			var passed int64
			err := q.QueryRow(ctx, sql, rel.OID, res.Cursor.Block, last).Scan(&passed)
			took := p.now().Sub(t0)
			res.Counters.Chunks++
			if out := Classify(err); out != OutOK {
				res.Outcome = out
				switch out {
				case OutLocked:
					res.Counters.Locked++
				case OutTimeout:
					res.Counters.Timeouts++
					chunk = max(chunk/2, 1)
				}
				note(out)
				return res
			}
			res.Counters.BlocksPassed += passed
			relBlocks += last + 1 - res.Cursor.Block
			res.Cursor.Block = last + 1
			asked += passed * p.BlockSize
			// The chunk follows the target: a fast chunk grows, a slow one shrinks.
			switch {
			case took < time.Duration(p.TargetMillis)*time.Millisecond/2 && chunk < p.ChunkBlocks:
				chunk = min(chunk*2, p.ChunkBlocks)
			case took > time.Duration(p.TargetMillis)*time.Millisecond && chunk > 1:
				chunk = max(chunk/2, 1)
			}
			if p.ReadLimitBytesPerSecond > 0 {
				due := time.Duration(float64(asked) / float64(p.ReadLimitBytesPerSecond) * float64(time.Second))
				if elapsed := p.now().Sub(start); due > elapsed {
					wait := due - elapsed
					res.Counters.GaveWayMillis += wait.Milliseconds()
					p.sleep(ctx, wait)
				}
			}
		}
		note(OutDone)
		res.Cursor.Ordinal++
		res.Cursor.Block = 0
		res.Counters.Relations++
	}
	res.Outcome = OutDone
	return res
}
