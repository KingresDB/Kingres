// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"fmt"
	"io"
	"sort"
	"sync"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
)

// Metrics are the counters of the running mirrors, in the Prometheus text of kingresd. Labels are numeric ids only.
type Metrics struct {
	mu      sync.Mutex
	applied map[int64]int64
	groups  map[int64]int64
	lag     map[int64]int64
}

// Applied counts a committed group.
func (m *Metrics) Applied(id int64, res applier.Result) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.applied == nil {
		m.applied, m.groups = map[int64]int64{}, map[int64]int64{}
	}
	m.applied[id] += int64(res.Applied)
	m.groups[id]++
}

// SetLagBytes records how far the slot's confirmed position is behind the source's current position (the observer reads both).
func (m *Metrics) SetLagBytes(id int64, v int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lag == nil {
		m.lag = map[int64]int64{}
	}
	m.lag[id] = v
}

// Forget removes a mirror's series (it stopped).
func (m *Metrics) Forget(id int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.applied, id)
	delete(m.groups, id)
	delete(m.lag, id)
}

// WriteText writes the metrics.
func (m *Metrics) WriteText(out io.Writer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	series := func(name, typ string, v map[int64]int64) {
		if len(v) == 0 {
			return
		}
		ids := make([]int64, 0, len(v))
		for id := range v {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		fmt.Fprintf(out, "# TYPE %s %s\n", name, typ)
		for _, id := range ids {
			fmt.Fprintf(out, "%s{mirror=\"%d\"} %d\n", name, id, v[id])
		}
	}
	series("kingres_cdc_transactions_applied_total", "counter", m.applied)
	series("kingres_cdc_groups_applied_total", "counter", m.groups)
	series("kingres_cdc_lag_bytes", "gauge", m.lag)
}
