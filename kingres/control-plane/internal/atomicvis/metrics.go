// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// sample is what the keeper read for a database in its last pass: the nodes' answers, the metrics summed over the cluster, and the change of the counters since the
// pass before (a counter is per node and restarts at zero when the instance starts, so a smaller value counts as a restart and the new value as the change).
type sample struct {
	At       time.Duration
	Readings []reading
	Rows     []MetricRow
	prev     map[string]float64
	// Deltas since the previous pass (zero for the first).
	Overruns, Validations, Errors, ShadowViolations, WaitSum, WaitCount float64
	// Dt is the time between the two passes.
	Dt time.Duration
}

func rowKey(node int32, r MetricRow) string {
	keys := make([]string, 0, len(r.Labels))
	for k := range r.Labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	fmt.Fprintf(&b, "%d|%s", node, r.Name)
	for _, k := range keys {
		fmt.Fprintf(&b, "|%s=%s", k, r.Labels[k])
	}
	return b.String()
}

// isGauge says that a metric is a level, not a counter: its sum over the nodes is the cluster's, except the ages, whose maximum is.
func isGauge(name string) bool { return name == MetricDecidedPending || name == MetricMemberRows }

// aggregate sums the rows of the nodes by name and labels; an age is the maximum. Unknown names are left out.
func aggregate(perNode map[int32][]MetricRow) []MetricRow {
	type acc struct {
		row MetricRow
	}
	m := map[string]*acc{}
	var order []string
	ids := make([]int32, 0, len(perNode))
	for id := range perNode {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		for _, r := range perNode[id] {
			if !knownMetrics[r.Name] {
				continue
			}
			k := rowKey(0, r)
			a, ok := m[k]
			if !ok {
				labels := map[string]string{}
				for lk, lv := range r.Labels {
					labels[lk] = lv
				}
				a = &acc{row: MetricRow{Name: r.Name, Labels: labels}}
				m[k] = a
				order = append(order, k)
			}
			if r.Name == MetricDecidedPending {
				if r.Value > a.row.Value {
					a.row.Value = r.Value
				}
			} else {
				a.row.Value += r.Value
			}
		}
	}
	sort.Strings(order)
	out := make([]MetricRow, 0, len(order))
	for _, k := range order {
		out = append(out, m[k].row)
	}
	return out
}

// readMetrics asks every reachable node for its rows, in parallel; a node that fails is left out (the answer says so in the status, not here).
func (s *Service) readMetrics(ctx context.Context, db string, rs []reading) map[int32][]MetricRow {
	out := map[int32][]MetricRow{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, r := range rs {
		if !r.ok() {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, cancel := context.WithTimeout(ctx, s.cfg.NodeTimeout)
			defer cancel()
			rows, err := s.cfg.Ext.Metrics(c, r.Node, db)
			if err != nil {
				s.log.Warn("atomic visibility: the metrics of a node could not be read", "database", db, "node", r.Node.ID, "error", err)
				return
			}
			mu.Lock()
			out[r.Node.ID] = rows
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

// observe reads the metrics of the database and keeps the sample for the alerts and the status.
func (s *Service) observe(ctx context.Context, st DBState, set Settings, rs []reading) *sample {
	per := s.readMetrics(ctx, st.Database, rs)
	smp := &sample{At: s.now(), Readings: rs, Rows: aggregate(per), prev: map[string]float64{}}
	s.mu.Lock()
	prev := s.last[st.Database]
	s.mu.Unlock()
	if prev != nil {
		smp.Dt = smp.At - prev.At
	}
	for id, rows := range per {
		for _, r := range rows {
			if !knownMetrics[r.Name] || isGauge(r.Name) {
				continue
			}
			k := rowKey(id, r)
			smp.prev[k] = r.Value
			if prev == nil {
				continue
			}
			d := r.Value
			if p, ok := prev.prev[k]; ok && r.Value >= p {
				d = r.Value - p
			}
			switch r.Name {
			case MetricWindowOverrun:
				smp.Overruns += d
			case MetricValidations:
				smp.Validations += d
			case MetricErrors:
				smp.Errors += d
			case MetricShadowViolations:
				smp.ShadowViolations += d
			case MetricWaitSecondsSum:
				smp.WaitSum += d
			case MetricWaitSecondsCount:
				smp.WaitCount += d
			}
		}
	}
	s.mu.Lock()
	s.last[st.Database] = smp
	s.mu.Unlock()
	return smp
}

func (s *Service) dropSample(db string) {
	s.mu.Lock()
	delete(s.last, db)
	s.mu.Unlock()
}
