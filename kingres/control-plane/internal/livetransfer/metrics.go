// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"fmt"
	"io"
	"sort"
	"sync"
	"sync/atomic"
)

// KeeperMetrics are the series of the keeper (design section 18). They are written into the page of metrics of kingresd by the leader only, and by it only
// once a pass has run, so they are absent while the feature is off (rule R1). The label transfer is the numeric id, never the name of a database or a host.
// The counters count what this process did as the leader and start again at zero with it.
type KeeperMetrics struct {
	passes, dropped, broken, janitor, errors atomic.Int64

	mu   sync.Mutex
	last *metricsPicture
}

type metricsPicture struct {
	byState  map[string]int
	lag      map[int64]float64
	retained map[[2]int64]int64
}

func (m *KeeperMetrics) record(s AlertSnapshot) {
	p := &metricsPicture{byState: map[string]int{}, lag: map[int64]float64{}, retained: map[[2]int64]int64{}}
	for _, t := range s.Transfers {
		p.byState[t.State]++
		var worst float64 = -1
		for _, l := range t.LagSeconds {
			if l > worst {
				worst = l
			}
		}
		if worst >= 0 {
			p.lag[t.ID] = worst
		}
		for g, n := range t.RetainedBytes {
			p.retained[[2]int64{t.ID, int64(g)}] = n
		}
	}
	m.mu.Lock()
	m.last = p
	m.mu.Unlock()
}

// WriteText writes the series in the Prometheus text format; before the first pass it writes nothing. The lag is in seconds (the design names bytes for the
// stream of an incoming transfer; for a push the measure of the group primary is the replay lag, which is time).
func (m *KeeperMetrics) WriteText(w io.Writer) {
	m.mu.Lock()
	p := m.last
	m.mu.Unlock()
	if p == nil {
		return
	}
	fmt.Fprintln(w, "# TYPE kingres_live_transfers gauge")
	states := make([]string, 0, len(p.byState))
	for s := range p.byState {
		states = append(states, s)
	}
	sort.Strings(states)
	for _, s := range states {
		fmt.Fprintf(w, "kingres_live_transfers{direction=\"out\",state=%q} %d\n", s, p.byState[s])
	}
	fmt.Fprintln(w, "# TYPE kingres_live_transfer_lag_seconds gauge")
	ids := make([]int64, 0, len(p.lag))
	for id := range p.lag {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		fmt.Fprintf(w, "kingres_live_transfer_lag_seconds{transfer=\"%d\"} %g\n", id, p.lag[id])
	}
	fmt.Fprintln(w, "# TYPE kingres_live_transfer_retained_wal_bytes gauge")
	keys := make([][2]int64, 0, len(p.retained))
	for k := range p.retained {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i][0] != keys[j][0] {
			return keys[i][0] < keys[j][0]
		}
		return keys[i][1] < keys[j][1]
	})
	for _, k := range keys {
		fmt.Fprintf(w, "kingres_live_transfer_retained_wal_bytes{transfer=\"%d\",group=\"%d\"} %d\n", k[0], k[1], p.retained[k])
	}
	fmt.Fprintln(w, "# TYPE kingres_live_transfer_keeper_passes_total counter")
	fmt.Fprintf(w, "kingres_live_transfer_keeper_passes_total %d\n", m.passes.Load())
	fmt.Fprintln(w, "# TYPE kingres_live_transfer_slots_dropped_total counter")
	fmt.Fprintf(w, "kingres_live_transfer_slots_dropped_total %d\n", m.dropped.Load())
	fmt.Fprintln(w, "# TYPE kingres_live_transfer_broken_total counter")
	fmt.Fprintf(w, "kingres_live_transfer_broken_total %d\n", m.broken.Load())
	fmt.Fprintln(w, "# TYPE kingres_live_transfer_janitor_passes_total counter")
	fmt.Fprintf(w, "kingres_live_transfer_janitor_passes_total %d\n", m.janitor.Load())
	fmt.Fprintln(w, "# TYPE kingres_live_transfer_errors_total counter")
	fmt.Fprintf(w, "kingres_live_transfer_errors_total %d\n", m.errors.Load())
}
