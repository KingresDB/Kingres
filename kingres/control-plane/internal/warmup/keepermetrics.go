// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"fmt"
	"io"
	"sort"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// KeeperMetrics are the series of the keeper in the Prometheus text of kingresd (design section 20). The counters count what this server did as the leader
// since it started; the gauges are of the last rows the keeper read or wrote. The cardinality is the policies times the instances that an administrator
// chose. Nothing here is a value of a table or a message of PostgreSQL.
type KeeperMetrics struct {
	mu          sync.Mutex
	passes      map[string]int64
	bytesRead   map[Key]int64
	chunks      map[string]int64
	gaveWay     map[string]float64
	passSeconds float64
	passCount   int64
	states      map[string]int
	ratio       map[ratioKey]float64
	warmSet     map[Key]int64
}

type ratioKey struct {
	Database, Table, Server string
	Instance                int
}

func (m *KeeperMetrics) setObserved(byID map[int64]target, obs map[ObsKey]Observed) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.states = map[string]int{}
	m.ratio = map[ratioKey]float64{}
	m.warmSet = map[Key]int64{}
	for key, o := range obs {
		t, ok := byID[key.Policy]
		if !ok {
			continue
		}
		m.states[o.State]++
		if o.State != "absent" && o.State != "off" {
			m.warmSet[Key{key.Server, key.Instance}] += o.ExpectedBytes
		}
		if o.ResidentBytes != nil && o.ExpectedBytes > 0 {
			m.ratio[ratioKey{t.db, t.schema + "." + t.table, key.Server, key.Instance}] = float64(*o.ResidentBytes) / float64(o.ExpectedBytes)
		}
	}
}

func (m *KeeperMetrics) addSlice(server string, instance int, r wire.WarmSliceResponse, blockSize int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.bytesRead == nil {
		m.bytesRead = map[Key]int64{}
		m.chunks = map[string]int64{}
	}
	m.bytesRead[Key{server, instance}] += r.BlocksPassed * blockSize
	ok := r.Chunks - r.ChunksLocked - r.ChunksTimeout
	if ok > 0 {
		m.chunks["ok"] += ok
	}
	m.chunks["locked"] += r.ChunksLocked
	m.chunks["timeout"] += r.ChunksTimeout
}

func (m *KeeperMetrics) gaveWayAdd(reason string, d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gaveWay == nil {
		m.gaveWay = map[string]float64{}
	}
	m.gaveWay[reason] += d.Seconds()
}

func (m *KeeperMetrics) addPass(reason string, d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.passes == nil {
		m.passes = map[string]int64{}
	}
	m.passes[reason]++
	m.passSeconds += d.Seconds()
	m.passCount++
}

// WriteText writes the series in the Prometheus text format. Nothing is written while no pass or tick has produced a figure (the series are absent while
// Warm-up is off, as the design says).
func (m *KeeperMetrics) WriteText(w io.Writer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.states) == 0 && len(m.passes) == 0 && len(m.bytesRead) == 0 {
		return
	}
	fmt.Fprint(w, "# HELP kingres_warmup_policies Policies by the state the keeper last saw (one count per instance).\n# TYPE kingres_warmup_policies gauge\n")
	for _, s := range sortedKeys(m.states) {
		fmt.Fprintf(w, "kingres_warmup_policies{state=%q} %d\n", s, m.states[s])
	}
	fmt.Fprint(w, "# HELP kingres_warmup_resident_ratio Share of a policy's expected bytes read from the buffers at the last exact reading.\n# TYPE kingres_warmup_resident_ratio gauge\n")
	rks := make([]ratioKey, 0, len(m.ratio))
	for k := range m.ratio {
		rks = append(rks, k)
	}
	sort.Slice(rks, func(i, j int) bool {
		a, b := rks[i], rks[j]
		if a.Database != b.Database {
			return a.Database < b.Database
		}
		if a.Table != b.Table {
			return a.Table < b.Table
		}
		if a.Server != b.Server {
			return a.Server < b.Server
		}
		return a.Instance < b.Instance
	})
	for _, k := range rks {
		fmt.Fprintf(w, "kingres_warmup_resident_ratio{database=%q,table=%q,server=%q,instance=\"%d\"} %g\n", k.Database, k.Table, k.Server, k.Instance, m.ratio[k])
	}
	fmt.Fprint(w, "# HELP kingres_warmup_warm_set_bytes Expected bytes of the policies on an instance.\n# TYPE kingres_warmup_warm_set_bytes gauge\n")
	for _, k := range sortedKeyKeys(m.warmSet) {
		fmt.Fprintf(w, "kingres_warmup_warm_set_bytes{server=%q,instance=\"%d\"} %d\n", k.ServerID, k.InstanceID, m.warmSet[k])
	}
	fmt.Fprint(w, "# HELP kingres_warmup_bytes_read_total Bytes the keeper read into the buffers.\n# TYPE kingres_warmup_bytes_read_total counter\n")
	for _, k := range sortedKeyKeys(m.bytesRead) {
		fmt.Fprintf(w, "kingres_warmup_bytes_read_total{server=%q,instance=\"%d\"} %d\n", k.ServerID, k.InstanceID, m.bytesRead[k])
	}
	fmt.Fprint(w, "# HELP kingres_warmup_chunks_total Chunks of the keeper by outcome.\n# TYPE kingres_warmup_chunks_total counter\n")
	for _, o := range sortedKeys(m.chunks) {
		fmt.Fprintf(w, "kingres_warmup_chunks_total{outcome=%q} %d\n", o, m.chunks[o])
	}
	fmt.Fprint(w, "# HELP kingres_warmup_gave_way_seconds_total Seconds a pass waited, by the reason it gave way.\n# TYPE kingres_warmup_gave_way_seconds_total counter\n")
	for _, r := range sortedKeys(m.gaveWay) {
		fmt.Fprintf(w, "kingres_warmup_gave_way_seconds_total{reason=%q} %g\n", r, m.gaveWay[r])
	}
	fmt.Fprint(w, "# HELP kingres_warmup_pass_seconds Time of the passes of the keeper.\n# TYPE kingres_warmup_pass_seconds summary\n")
	fmt.Fprintf(w, "kingres_warmup_pass_seconds_sum %g\nkingres_warmup_pass_seconds_count %d\n", m.passSeconds, m.passCount)
	fmt.Fprint(w, "# HELP kingres_warmup_keeper_passes_total Passes of the keeper by the reason they started.\n# TYPE kingres_warmup_keeper_passes_total counter\n")
	for _, r := range sortedKeys(m.passes) {
		fmt.Fprintf(w, "kingres_warmup_keeper_passes_total{reason=%q} %d\n", r, m.passes[r])
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedKeyKeys[V any](m map[Key]V) []Key {
	out := make([]Key, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ServerID != out[j].ServerID {
			return out[i].ServerID < out[j].ServerID
		}
		return out[i].InstanceID < out[j].InstanceID
	})
	return out
}
