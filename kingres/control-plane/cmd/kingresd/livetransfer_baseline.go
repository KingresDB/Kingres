// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"context"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

// The baseline of a transfer (design section 27.14, S6): what the structure of every published table and the instances of every group looked like when the transfer
// started. The keeper's two readers compare the cluster of now with it.

// liveBaseline is stored in progress.baseline of the record.
type liveBaseline struct {
	// Structure maps "schema.name" to the sha-256 of the statements that a push gives the target for the table.
	Structure map[string]string `json:"structure"`
	// Endpoints maps a group id to the sorted "host:port" of the instances that the subscriptions were made with.
	Endpoints map[string][]string `json:"endpoints"`
	// Primaries maps a group id to the "host:port" of its primary. The recheck of the prepare compares only these: a standby that is not running for a moment (every
	// server of the cluster was restarted) is no change of what the transfer is made of, a primary that moved is. A baseline of an older record has none, and the
	// recheck then compares every instance, as it did.
	Primaries map[string]string `json:"primaries,omitempty"`
}

// Baseline reads the baseline of a cluster reading for the start. A table whose statements cannot be made is an error: a transfer is never started on a structure
// that the push cannot give the target.
func (w clusterWorld) Baseline(ctx context.Context, db string, c liveCluster) (liveBaseline, error) {
	return w.baselineOf(ctx, db, c, false)
}

// Observe reads the baseline of now, for the readers and the recheck: a pinned table that is no longer in the schema, or whose statements cannot be made any more,
// is recorded as unreadable, which differs from the baseline and so is a change (review N3), not an error that ends the pass.
func (w clusterWorld) Observe(ctx context.Context, db string, c liveCluster) (liveBaseline, error) {
	return w.baselineOf(ctx, db, c, true)
}

// unreadableStructure is the digest of a table whose statements cannot be made.
const unreadableStructure = "unreadable"

func (w clusterWorld) baselineOf(ctx context.Context, db string, c liveCluster, lenient bool) (liveBaseline, error) {
	b := liveBaseline{Structure: map[string]string{}, Endpoints: map[string][]string{}}
	pre, post, err := w.structure(ctx, db)
	if err != nil {
		return b, err
	}
	stmts, err := livetransfer.StructureOf(pre, post, c.Tables)
	if err != nil {
		return b, err
	}
	for _, t := range c.Tables {
		ss, err := stmts(t)
		if err != nil {
			if !lenient {
				return b, err
			}
			b.Structure[t.Schema+"."+t.Name] = unreadableStructure
			continue
		}
		b.Structure[t.Schema+"."+t.Name] = digestStmts(ss)
	}
	// the types, domains and sequences that the tables need (design section 27.16) are one more entry: a changed sequence option or a new enum label is a changed structure
	sup, err := livetransfer.SupportOf(pre, post, c.Tables, nil)
	switch {
	case err == nil:
		var ss []livetransfer.Stmt
		for _, o := range sup.Objects {
			ss = append(ss, livetransfer.Stmt{SQL: o.Kind + " " + o.Name})
			ss = append(ss, o.Stmts...)
		}
		b.Structure[supportStructureKey] = digestStmts(ss)
	case lenient:
		b.Structure[supportStructureKey] = unreadableStructure
	default:
		return b, err
	}
	b.Endpoints = endpointsOf(c.Groups)
	b.Primaries = primariesOf(c.Groups)
	return b, nil
}

// supportStructureKey is the name, in the baseline, of the entry that digests the types, the domains and the sequences of the transfer (it is not a table name: a table
// name is schema.name).
const supportStructureKey = "(types, domains and sequences)"

func digestStmts(ss []livetransfer.Stmt) string {
	h := sha256.New()
	for _, s := range ss {
		h.Write([]byte(s.SQL))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func endpointsOf(groups []livetransfer.GroupPlan) map[string][]string {
	out := map[string][]string{}
	for _, g := range groups {
		out[strconv.Itoa(g.Group)] = endpointStrings(g)
	}
	return out
}

// endpointStrings is the sorted "host:port" of the instances of a group.
func endpointStrings(g livetransfer.GroupPlan) []string {
	var eps []string
	for _, e := range g.Endpoints {
		eps = append(eps, e.Host+":"+strconv.Itoa(e.Port))
	}
	sort.Strings(eps)
	return eps
}

// recordEndpoints returns the hook of a run that stores, in the baseline of the transfer, the endpoints that the subscription of a group is made with. The prepare takes the
// instances of its own moment (a standby that is not running then is not in the list), so the endpoints of the start are no longer what the subscription knows: the hint
// that a standby came back, or went, is compared with these (ADR 0079). Only the group is changed; the primaries and the structure stay those of the start.
func recordEndpoints(records livetransfer.Records, id int64) func(ctx context.Context, g livetransfer.GroupPlan) error {
	return func(ctx context.Context, g livetransfer.GroupPlan) error {
		raw, err := json.Marshal(endpointStrings(g))
		if err != nil {
			return err
		}
		return records.Run(ctx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET progress = jsonb_set(progress, ARRAY['baseline', 'endpoints', $2::text], $3::jsonb), updated_at = now()
				WHERE transfer_id = $1 AND progress -> 'baseline' -> 'endpoints' IS NOT NULL`, id, strconv.Itoa(g.Group), string(raw))
			return err
		})
	}
}

// primariesOf maps a group id to the "host:port" of its primary (the first endpoint of a group is the primary: groupsOf lists it before the standbys).
func primariesOf(groups []livetransfer.GroupPlan) map[string]string {
	out := map[string]string{}
	for _, g := range groups {
		if len(g.Endpoints) > 0 {
			out[strconv.Itoa(g.Group)] = g.Endpoints[0].Host + ":" + strconv.Itoa(g.Endpoints[0].Port)
		}
	}
	return out
}

// changedForPrepare lists the groups that the recheck of the prepare counts as changed: a group whose primary is not the one of the baseline, or one that is in only one
// of the two. A baseline without primaries (an older record) falls back to every instance of every group (changedGroups).
func (b liveBaseline) changedForPrepare(now liveBaseline) []string {
	if b.Primaries == nil {
		return b.changedGroups(now)
	}
	var out []string
	for g, p := range b.Primaries {
		if now.Primaries[g] != p {
			out = append(out, g)
		}
	}
	for g := range now.Primaries {
		if _, ok := b.Primaries[g]; !ok {
			out = append(out, g)
		}
	}
	sort.Strings(out)
	return out
}

// changedTables lists the tables whose statements differ from the baseline, or that are in one and not in the other, sorted.
func (b liveBaseline) changedTables(now liveBaseline) []string {
	seen := map[string]bool{}
	var out []string
	for k, v := range b.Structure {
		if now.Structure[k] != v {
			seen[k] = true
			out = append(out, k)
		}
	}
	for k := range now.Structure {
		if _, ok := b.Structure[k]; !ok && !seen[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// endpointsStale says whether the instances of any group differ from the baseline.
func (b liveBaseline) endpointsStale(now liveBaseline) bool { return len(b.changedGroups(now)) > 0 }

// changedGroups lists the ids of the groups whose instances differ from the baseline (a group in one and not in the other included), sorted as text.
func (b liveBaseline) changedGroups(now liveBaseline) []string {
	var out []string
	for g, eps := range b.Endpoints {
		cur, ok := now.Endpoints[g]
		same := ok && len(cur) == len(eps)
		for i := 0; same && i < len(eps); i++ {
			same = eps[i] == cur[i]
		}
		if !same {
			out = append(out, g)
		}
	}
	for g := range now.Endpoints {
		if _, ok := b.Endpoints[g]; !ok {
			out = append(out, g)
		}
	}
	sort.Strings(out)
	return out
}

// splitName splits "schema.name" (neither part has a dot: the world refuses such tables).
func splitName(k string) livetransfer.TableRef {
	for i := 0; i < len(k); i++ {
		if k[i] == '.' {
			return livetransfer.TableRef{Schema: k[:i], Name: k[i+1:]}
		}
	}
	return livetransfer.TableRef{Name: k}
}

// baselineReader serves the two readers of the keeper (S6): the baseline that the transfer started with and the baseline of the cluster now, the second cached for
// ttl per transfer (a reading runs the dump of the schema; a pass every 30 seconds must not).
type baselineReader struct {
	// read returns the database, the pin and the stored baseline of a transfer; a nil baseline is a transfer that has none (it reports nothing).
	read  func(ctx context.Context, id int64) (db string, pin *livePin, base *liveBaseline, err error)
	world interface {
		Pinned(ctx context.Context, db string, p livePin) (liveCluster, error)
		Observe(ctx context.Context, db string, c liveCluster) (liveBaseline, error)
	}
	ttl time.Duration
	now func() time.Time

	mu    sync.Mutex
	cache map[int64]baselineEntry
}

type baselineEntry struct {
	at  time.Time
	now liveBaseline
	err error
}

// Compare returns the stored baseline and the one of now; ok is false when the transfer has no baseline. A reading is kept for ttl, and a reading that failed is
// kept as a failure for failBackoff, so that a dump that waits behind a lock, or a group without a primary, is not tried again at every pass (review N5).
func (r *baselineReader) Compare(ctx context.Context, id int64) (stored, now liveBaseline, ok bool, err error) {
	db, pin, base, err := r.read(ctx, id)
	if err != nil || base == nil || pin == nil {
		return liveBaseline{}, liveBaseline{}, false, err
	}
	clock := r.now
	if clock == nil {
		clock = time.Now
	}
	r.mu.Lock()
	if e, hit := r.cache[id]; hit {
		if e.err != nil && clock().Sub(e.at) < failBackoff {
			r.mu.Unlock()
			return liveBaseline{}, liveBaseline{}, false, e.err
		}
		if e.err == nil && clock().Sub(e.at) < r.ttl {
			r.mu.Unlock()
			return *base, e.now, true, nil
		}
	}
	r.mu.Unlock()
	cur, err := r.readNow(ctx, db, *pin)
	r.mu.Lock()
	if r.cache == nil {
		r.cache = map[int64]baselineEntry{}
	}
	r.cache[id] = baselineEntry{at: clock(), now: cur, err: err}
	r.mu.Unlock()
	if err != nil {
		return liveBaseline{}, liveBaseline{}, false, err
	}
	return *base, cur, true, nil
}

func (r *baselineReader) readNow(ctx context.Context, db string, pin livePin) (liveBaseline, error) {
	c, err := r.world.Pinned(ctx, db, pin)
	if err != nil {
		return liveBaseline{}, err
	}
	return r.world.Observe(ctx, db, c)
}

// failBackoff is how long a failed reading of the baseline is not tried again.
const failBackoff = 10 * time.Minute

// readBaseline reads the database, the pin and the baseline of a transfer from its record.
func readBaseline(records livetransfer.Records) func(ctx context.Context, id int64) (string, *livePin, *liveBaseline, error) {
	return func(ctx context.Context, id int64) (string, *livePin, *liveBaseline, error) {
		var db string
		var plan, base []byte
		err := records.Run(ctx, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT database_name, progress -> 'plan', progress -> 'baseline' FROM kingres_cp.live_transfer WHERE transfer_id = $1`, id).Scan(&db, &plan, &base)
		})
		if err != nil {
			return "", nil, nil, err
		}
		var pin *livePin
		var b *liveBaseline
		if len(plan) > 0 && string(plan) != "null" {
			pin = new(livePin)
			if err := json.Unmarshal(plan, pin); err != nil {
				return "", nil, nil, fmt.Errorf("the pinned plan of the transfer cannot be read")
			}
		}
		if len(base) > 0 && string(base) != "null" {
			b = new(liveBaseline)
			if err := json.Unmarshal(base, b); err != nil {
				return "", nil, nil, fmt.Errorf("the baseline of the transfer cannot be read")
			}
		}
		return db, pin, b, nil
	}
}
