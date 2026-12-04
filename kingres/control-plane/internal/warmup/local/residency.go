// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package local

import (
	"context"
	"sync"
)

// BufferKey identifies the main fork of a relation in the shared buffers.
type BufferKey struct {
	DB, Tablespace, Filenode uint32
}

// Buffers is what R5 found for one relation.
type Buffers struct {
	Buffers int64
	Dirty   int64
}

// Residency is R5: the buffers of the main forks of the relations of the given databases, one row per relation that has any, read in the reading
// session of the reading database (bc is the verified, quoted schema of pg_buffercache). It is exact and costs one pass over the buffer headers; the
// reading session has its own statement timeout, and a reading that is cut is an error, never a partial figure.
func Residency(ctx context.Context, q Querier, bc string, dbs []uint32) (map[BufferKey]Buffers, error) {
	rows, err := q.Query(ctx, `SELECT reldatabase, reltablespace, relfilenode, pg_catalog.count(*) AS buffers, pg_catalog.count(*) FILTER (WHERE isdirty) AS dirty
FROM `+bc+`.pg_buffercache
WHERE reldatabase = ANY ($1::pg_catalog.oid[]) AND relforknumber = 0::pg_catalog.int2
GROUP BY reldatabase, reltablespace, relfilenode`, dbs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[BufferKey]Buffers{}
	for rows.Next() {
		var k BufferKey
		var b Buffers
		if err := rows.Scan(&k.DB, &k.Tablespace, &k.Filenode, &b.Buffers, &b.Dirty); err != nil {
			return nil, err
		}
		out[k] = b
	}
	return out, rows.Err()
}

// ResidentBlocks sums the buffers of the relations of a plan (the plan has the filenodes of its relations; the tablespace is matched by the
// filenode of the database only, which is unique inside one database and tablespace: a relation moved to another tablespace has a new filenode).
func ResidentBlocks(res map[BufferKey]Buffers, db uint32, plan Plan) int64 {
	var n int64
	byNode := map[uint32]bool{}
	for _, r := range plan.Relations {
		byNode[r.Filenode] = true
	}
	for k, b := range res {
		if k.DB == db && byNode[k.Filenode] {
			n += b.Buffers
		}
	}
	return n
}

// Totals is R6: how full and how hot the pool is. It takes no header lock and says nothing about what is in the pool.
type Totals struct {
	Used, Unused, Dirty, Pinned int64
	AverageUsage                float64
}

// ReadTotals is R6 (pg_buffercache_summary).
func ReadTotals(ctx context.Context, q Querier, bc string) (Totals, error) {
	var t Totals
	var avg *float64
	err := q.QueryRow(ctx, `SELECT buffers_used::pg_catalog.int8, buffers_unused::pg_catalog.int8, buffers_dirty::pg_catalog.int8, buffers_pinned::pg_catalog.int8, usagecount_avg::pg_catalog.float8 FROM `+bc+`.pg_buffercache_summary()`).
		Scan(&t.Used, &t.Unused, &t.Dirty, &t.Pinned, &avg)
	if avg != nil {
		t.AverageUsage = *avg
	}
	return t, err
}

// BlocksRead is R7: the blocks read from outside the shared buffers by any session, for the relations of a plan (the _all_ view, because the _user_
// one leaves out TOAST). It is only ever a trigger: it is never shown, stored or used as a share.
func BlocksRead(ctx context.Context, q Querier, plan Plan) (int64, error) {
	var leaves []uint32
	for _, r := range plan.Relations {
		if r.Kind == KindHeap || r.Kind == KindColumnar || r.Kind == KindToast {
			leaves = append(leaves, r.OID)
		}
	}
	if len(leaves) == 0 {
		return 0, nil
	}
	var n int64
	err := q.QueryRow(ctx, `SELECT coalesce(pg_catalog.sum(heap_blks_read + coalesce(idx_blks_read, 0) + coalesce(toast_blks_read, 0) + coalesce(tidx_blks_read, 0)), 0)::pg_catalog.int8
FROM pg_catalog.pg_statio_all_tables WHERE relid = ANY ($1::pg_catalog.oid[])`, leaves).Scan(&n)
	return n, err
}

// Baselines keep, per policy and instance, the sum of BlocksRead taken right after an exact reading and at the end of a pass of the keeper (so the
// keeper's own reads never count). They live in the memory of the server only.
type Baselines struct {
	mu sync.Mutex
	m  map[int64]int64
}

// Set takes the baseline of a policy.
func (b *Baselines) Set(policy, sum int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m == nil {
		b.m = map[int64]int64{}
	}
	b.m[policy] = sum
}

// Due says whether the blocks read since the baseline exceed percent of the expected blocks of the policy: then the next exact reading of the
// instance is due now (still under its floor and single flight). A sum below the baseline (a crash or pg_stat_reset reset the counters), or no
// baseline yet, takes the baseline again and is not due.
func (b *Baselines) Due(policy, sum, expectedBlocks int64, percent int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m == nil {
		b.m = map[int64]int64{}
	}
	base, ok := b.m[policy]
	if !ok || sum < base {
		b.m[policy] = sum
		return false
	}
	if expectedBlocks <= 0 || percent <= 0 {
		return false
	}
	return (sum-base)*100 > int64(percent)*expectedBlocks
}
