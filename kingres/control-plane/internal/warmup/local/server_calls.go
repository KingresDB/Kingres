// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package local

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

func (s *Server) inspectOne(ctx context.Context, ref InstanceRef, req wire.WarmInspectRequest) wire.WarmInstanceInspect {
	res := wire.WarmInstanceInspect{InstanceID: ref.ID, Port: ref.Port, Role: ref.Role, Group: ref.Group, Policies: []wire.WarmPolicyState{}, Settings: map[string]wire.WarmSetting{}}
	release, err := s.sess(ref.ID).Acquire(ctx, Read, s.wait())
	if err != nil {
		res.Error = err.Error()
		return res
	}
	defer release()
	const timeout = 60 * time.Second
	const lock = 500 * time.Millisecond
	var blockSize int64 = 8192
	plans := map[int64]Plan{}
	for i, d := range req.Databases {
		c, err := s.Instances.Open(ctx, ref, d.Name, Read, lock, timeout)
		if err != nil {
			res.Error = "the instance cannot be read"
			return res
		}
		func() {
			defer func() { _ = c.Close(ctx) }()
			if i == 0 {
				blockSize = s.readInstance(ctx, c, &res)
			}
			_, terr := VerifyTrust(ctx, c, false)
			for _, p := range d.Policies {
				if terr != nil {
					res.Policies = append(res.Policies, failedState(p, d.Name, terr))
					continue
				}
				plan, err := Resolve(ctx, c, p.Schema, p.Table, optionsOf(p, req.MaxRelations))
				if errors.Is(err, ErrAbsent) {
					res.Policies = append(res.Policies, wire.WarmPolicyState{PolicyID: p.PolicyID, Database: d.Name, State: "absent"})
					continue
				}
				if err != nil {
					res.Policies = append(res.Policies, failedState(p, d.Name, err))
					continue
				}
				st := wire.WarmPolicyState{PolicyID: p.PolicyID, Database: d.Name, State: "ok", Relations: len(plan.Relations), PlanSignature: plan.Signature,
					RootOID: plan.Root.OID, DatabaseOID: plan.Root.DBOID, RootSignature: plan.Root.Signature, RootKind: plan.Root.Relkind, ExpectedExact: req.Exact}
				for _, r := range plan.Relations {
					if req.Exact {
						n, err := Size(ctx, c, r.OID, blockSize)
						if err != nil || n < 0 {
							st.ExpectedExact = false
							n = r.Relpages
						}
						st.ExpectedBytes += n * blockSize
					} else {
						st.ExpectedBytes += r.Relpages * blockSize
					}
				}
				s.readLoss(ctx, c, ref, req, p, plan, &st, blockSize)
				plans[p.PolicyID] = plan
				res.Policies = append(res.Policies, st)
			}
		}()
	}
	if req.ReadBuffers && req.ReadingDatabase != "" {
		s.readBuffers(ctx, ref, req.ReadingDatabase, &res, plans, blockSize, timeout, lock)
	}
	if req.Probe {
		s.probe(ctx, ref, req, &res, timeout, lock)
	}
	return res
}

// readInstance fills the settings and the state of recovery from the first session; it returns the block size.
func (s *Server) readInstance(ctx context.Context, c Conn, res *wire.WarmInstanceInspect) int64 {
	blockSize := int64(8192)
	rows, err := c.Query(ctx, `SELECT name::pg_catalog.text, setting::pg_catalog.text, COALESCE(unit, ''::pg_catalog.text)::pg_catalog.text FROM pg_catalog.pg_settings WHERE name = ANY ($1::pg_catalog.text[])`, inspectSettings)
	if err == nil {
		for rows.Next() {
			var n, v, u string
			if rows.Scan(&n, &v, &u) == nil {
				res.Settings[n] = wire.WarmSetting{Setting: v, Unit: u}
			}
		}
		rows.Close()
	}
	if b, ok := res.Settings["block_size"]; ok {
		if n, err := strconv.ParseInt(b.Setting, 10, 64); err == nil && n > 0 {
			blockSize = n
		}
	}
	_ = c.QueryRow(ctx, `SELECT pg_catalog.pg_is_in_recovery()`).Scan(&res.InRecovery)
	return blockSize
}

// readBuffers is R5 and R6 in the reading database, joined to the filenodes of the plans; a reading that is cut leaves ResidentBytes null.
func (s *Server) readBuffers(ctx context.Context, ref InstanceRef, db string, res *wire.WarmInstanceInspect, plans map[int64]Plan, blockSize int64, timeout, lock time.Duration) {
	c, err := s.Instances.Open(ctx, ref, db, Read, lock, timeout)
	if err != nil {
		return
	}
	defer func() { _ = c.Close(ctx) }()
	tr, err := VerifyTrust(ctx, c, true)
	if err != nil {
		for i := range res.Policies {
			if res.Policies[i].State == "ok" {
				st := failedState(wire.WarmPolicyRef{PolicyID: res.Policies[i].PolicyID}, res.Policies[i].Database, err)
				res.Policies[i].Code, res.Policies[i].Reason = st.Code, st.Reason
			}
		}
		return
	}
	var dbs []uint32
	seen := map[uint32]bool{}
	for _, p := range plans {
		if !seen[p.Root.DBOID] {
			seen[p.Root.DBOID] = true
			dbs = append(dbs, p.Root.DBOID)
		}
	}
	buf, err := Residency(ctx, c, tr.BuffercacheSchema, dbs)
	if err != nil {
		return // not made: the figures stay null, never a partial one
	}
	for i := range res.Policies {
		if p, ok := plans[res.Policies[i].PolicyID]; ok {
			n := ResidentBlocks(buf, p.Root.DBOID, p) * blockSize
			res.Policies[i].ResidentBytes = &n
		}
	}
	if t, err := ReadTotals(ctx, c, tr.BuffercacheSchema); err == nil {
		res.Totals = &wire.WarmBufferTotals{Used: t.Used, Unused: t.Unused, Dirty: t.Dirty, Pinned: t.Pinned, AverageUsage: t.AverageUsage}
	}
}

// Slice works the policies of the request on one instance, in the order given, from the cursor, until the deadline, the stop flag, a chunk that is
// not ok or the end. It returns the new cursor and the counters; the plan stays on this server for the length of the call.
func (s *Server) Slice(ctx context.Context, req wire.WarmSliceRequest) wire.WarmSliceResponse {
	out := wire.WarmSliceResponse{Outcome: string(OutFailed)}
	var ref *InstanceRef
	for _, r := range s.Instances.List() {
		if r.ID == req.InstanceID && r.Port == req.Port {
			r := r
			ref = &r
		}
	}
	if ref == nil {
		out.Code = "instance_unknown"
		return out
	}
	dl := min(max(req.DeadlineMillis, 50), 5000)
	deadline := time.Now().Add(time.Duration(dl) * time.Millisecond)
	release, err := s.sess(ref.ID).Acquire(ctx, Chunk, s.wait())
	if err != nil {
		out.Code = "warmup_busy"
		return out
	}
	defer release()
	flag, unregister := s.register(req.Token)
	defer unregister()
	stop := flag.Load
	lim := req.Limits
	var cursor wire.WarmCursor
	if req.Cursor != nil {
		cursor = *req.Cursor
	}
	started := cursor.PolicyID == 0
	for _, d := range req.Databases {
		var c Conn
		for _, p := range d.Policies {
			if !started {
				if p.PolicyID != cursor.PolicyID {
					continue
				}
				started = true
			}
			if c == nil {
				c, err = s.Instances.Open(ctx, *ref, d.Name, Chunk, time.Duration(lim.LockTimeoutMs)*time.Millisecond, time.Duration(lim.StatementTimeoutMs)*time.Millisecond)
				if err != nil {
					out.Code = "instance_unreachable"
					out.PolicyID = p.PolicyID
					out.Cursor = cursor
					return out
				}
				defer func() { _ = c.Close(ctx) }()
				// What only the server can see (rule 6): an unfinished bucket move or online table operation of the catalog of kingres_shard, and the
				// replay of a standby. The slice gives way before its first chunk, with the cursor it was given.
				if why := ServerReasons(ctx, c, lim.MaxReplayDelayMillis); why != "" {
					out.Outcome, out.Stop, out.Cursor, out.PolicyID = string(OutGaveWay), why, cursor, p.PolicyID
					return out
				}
			}
			var bs int64 = 8192
			if err := c.QueryRow(ctx, `SELECT setting::pg_catalog.int8 FROM pg_catalog.pg_settings WHERE name = 'block_size'`).Scan(&bs); err != nil {
				bs = 8192
			}
			plan, err := Resolve(ctx, c, p.Schema, p.Table, optionsOf(p, s.MaxRelations))
			out.PolicyID = p.PolicyID
			if err != nil {
				if errors.Is(err, ErrAbsent) {
					cursor = wire.WarmCursor{}
					continue
				}
				st := failedState(p, d.Name, err)
				out.Outcome, out.Code, out.Cursor = string(OutFailed), st.Code, cursor
				return out
			}
			cur := Cursor{}
			if cursor.PolicyID == p.PolicyID {
				cur = Cursor{PlanSignature: cursor.PlanSignature, Ordinal: cursor.Ordinal, Block: cursor.Block}
			}
			sp := SliceParams{Root: plan.Root.OID, BlockSize: bs, Deadline: deadline, ChunkBlocks: max(lim.ChunkBlocks, 1), TargetMillis: max(lim.ChunkTargetMillis, 1),
				ReadLimitBytesPerSecond: lim.ReadLimitBytesPerSecond, Stop: stop}
			r := Slice(ctx, c, plan, cur, sp)
			out.Chunks += r.Counters.Chunks
			out.BlocksPassed += r.Counters.BlocksPassed
			out.ChunksLocked += r.Counters.Locked
			out.ChunksTimeout += r.Counters.Timeouts
			out.GaveWayMillis += r.Counters.GaveWayMillis
			out.Relations += r.Counters.Relations
			for _, x := range r.Relations {
				if len(out.Outcomes) < MaxRelOutcomes {
					out.Outcomes = append(out.Outcomes, wire.WarmRelationOutcome{Relation: x.Name, Kind: x.Kind, BlocksTotal: x.BlocksTotal, BlocksRead: x.BlocksRead, Millis: x.Millis, Outcome: string(x.Outcome)})
				}
			}
			cursor = wire.WarmCursor{PolicyID: p.PolicyID, PlanSignature: r.Cursor.PlanSignature, Ordinal: r.Cursor.Ordinal, Block: r.Cursor.Block}
			if r.Outcome != OutDone {
				out.Outcome, out.Cursor = string(r.Outcome), cursor
				if r.Err != nil {
					out.Code = failedState(p, d.Name, r.Err).Code
				}
				return out
			}
			cursor = wire.WarmCursor{} // the policy is finished: the next one starts from its first relation
		}
	}
	out.Outcome, out.Cursor = string(OutDone), wire.WarmCursor{}
	return out
}

// readLoss is R7 for one policy (design section 12, M32). An exact reading takes the baseline of the policy right after it (the keeper's own reads
// never count); a request with LossPercent asks whether the blocks read since the baseline exceed that share of the expected blocks. It is only a
// trigger: the figure never leaves this function. A statement that fails leaves LossDue false (a missed trigger costs a reading that was due anyway).
func (s *Server) readLoss(ctx context.Context, q Querier, ref InstanceRef, req wire.WarmInspectRequest, p wire.WarmPolicyRef, plan Plan, st *wire.WarmPolicyState, blockSize int64) {
	if !req.ReadBuffers && req.LossPercent <= 0 {
		return
	}
	sum, err := BlocksRead(ctx, q, plan)
	if err != nil {
		return
	}
	bl := s.baselinesOf(ref.ID)
	if req.ReadBuffers {
		bl.Set(p.PolicyID, sum)
		return
	}
	st.LossDue = bl.Due(p.PolicyID, sum, st.ExpectedBytes/blockSize, req.LossPercent)
}

// probe is the light probe of the keeper's tick: the start time of the postmaster, the state of recovery and whether an autoprewarm backend runs.
func (s *Server) probe(ctx context.Context, ref InstanceRef, req wire.WarmInspectRequest, res *wire.WarmInstanceInspect, timeout, lock time.Duration) {
	db := req.ReadingDatabase
	if db == "" {
		db = "postgres"
	}
	c, err := s.Instances.Open(ctx, ref, db, Read, lock, timeout)
	if err != nil {
		if res.Error == "" {
			res.Error = "the instance cannot be read"
		}
		return
	}
	defer func() { _ = c.Close(ctx) }()
	var start time.Time
	if err := c.QueryRow(ctx, `SELECT pg_catalog.pg_postmaster_start_time()`).Scan(&start); err != nil {
		res.Error = "the instance cannot be read"
		return
	}
	res.PostmasterStart = start.UTC().Format(time.RFC3339)
	if len(req.Databases) == 0 {
		s.readInstance(ctx, c, res) // the settings (shared_buffers for the floor of the readings) and the state of recovery
	} else {
		_ = c.QueryRow(ctx, `SELECT pg_catalog.pg_is_in_recovery()`).Scan(&res.InRecovery)
	}
	_ = c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_stat_activity WHERE backend_type OPERATOR(pg_catalog.~~) 'autoprewarm%')`).Scan(&res.AutoprewarmRunning)
}
