// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package bench

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// The settings gate (H4) and the client check (H5) of design section 4.

// InstanceSettings is what the harness read from one instance after setup:
// pg_settings, pg_db_role_setting (the durability of a KingresDB database is
// set there, F5) and the facts the gate checks beside the values.
type InstanceSettings struct {
	System   SystemID `json:"system"`
	Instance string   `json:"instance"`
	// Settings is pg_settings (name to the effective value).
	Settings map[string]string `json:"settings"`
	// RoleSettings is pg_db_role_setting, one "database/role: name=value" per
	// entry. A durability setting in it overrides pg_settings.
	RoleSettings []string `json:"role_settings,omitempty"`
	// Preload is shared_preload_libraries in order.
	Preload        []string `json:"preload"`
	ComputeQueryID string   `json:"compute_query_id"`
	// TLSReplication is true when replication and the coordination traffic of
	// this instance use TLS (F21).
	TLSReplication bool `json:"tls_replication"`
	MaxConnections int  `json:"max_connections"`
}

// GateAllow is one difference that a system may have, with its reason.
type GateAllow struct {
	Setting string `json:"setting"`
	Reason  string `json:"reason"`
}

// GateResult is the outcome of the gate: the diff to store in the run
// descriptor, and the reasons the run is refused.
type GateResult struct {
	Diff     []SettingDiff
	Refusals []string
}

// Err is non-nil when the run must not start.
func (g *GateResult) Err() error {
	if len(g.Refusals) == 0 {
		return nil
	}
	return fmt.Errorf("settings gate (H4): %s", strings.Join(g.Refusals, "; "))
}

// durability names the settings that a role or database setting may override
// and that the gate therefore reads from there as well.
var durability = map[string]bool{"synchronous_commit": true, "fsync": true, "full_page_writes": true}

// effective returns the value that governs a session: a role or database
// setting of a durability name wins over pg_settings.
func (i InstanceSettings) effective(name string) (string, bool) {
	if durability[name] {
		for _, rs := range i.RoleSettings {
			if k, v, ok := strings.Cut(rs[strings.Index(rs, ": ")+2:], "="); ok && k == name {
				return v, true
			}
		}
	}
	v, ok := i.Settings[name]
	return v, ok
}

// Gate compares every instance of every system with the common settings and
// with each other. A difference passes only when its setting is in allow with
// a reason; the preloaded libraries and compute_query_id must be equal
// everywhere; replication must be TLS; max_connections must hold the clients
// of the run (clientsPerInstance is what one instance sees: for S4 the gate's
// caller passes clients times two, design 8.0).
func Gate(common map[string]string, insts []InstanceSettings, allow []GateAllow, clientsPerInstance int) *GateResult {
	g := &GateResult{}
	allowed := map[string]string{}
	for _, a := range allow {
		if strings.TrimSpace(a.Reason) == "" {
			g.Refusals = append(g.Refusals, fmt.Sprintf("the allowed difference %q has no reason", a.Setting))
			continue
		}
		allowed[a.Setting] = a.Reason
	}
	names := make([]string, 0, len(common))
	for n := range common {
		names = append(names, n)
	}
	sort.Strings(names)
	seen := map[string]bool{}
	for _, in := range insts {
		for _, n := range names {
			got, ok := in.effective(n)
			want := common[n]
			if ok && got == want {
				continue
			}
			if !ok {
				got = "(not reported)"
			}
			if reason, ok := allowed[n]; ok {
				k := n + "=" + got
				if !seen[k] {
					seen[k] = true
					g.Diff = append(g.Diff, SettingDiff{Setting: n, Value: got, Reason: reason})
				}
				continue
			}
			g.Refusals = append(g.Refusals, fmt.Sprintf("%s %s: %s is %s, the common file says %s", in.System, in.Instance, n, got, want))
		}
		if in.MaxConnections > 0 && clientsPerInstance > in.MaxConnections {
			g.Refusals = append(g.Refusals, fmt.Sprintf("%s %s: max_connections %d is below the %d clients it must hold", in.System, in.Instance, in.MaxConnections, clientsPerInstance))
		}
		if !in.TLSReplication {
			g.Refusals = append(g.Refusals, fmt.Sprintf("%s %s: replication or coordination traffic is not TLS (F21)", in.System, in.Instance))
		}
	}
	if len(insts) > 0 {
		ref := insts[0]
		for _, in := range insts[1:] {
			if strings.Join(in.Preload, ",") != strings.Join(ref.Preload, ",") {
				g.Refusals = append(g.Refusals, fmt.Sprintf("%s %s preloads %v, %s %s preloads %v", in.System, in.Instance, in.Preload, ref.System, ref.Instance, ref.Preload))
			}
			if in.ComputeQueryID != ref.ComputeQueryID {
				g.Refusals = append(g.Refusals, fmt.Sprintf("%s %s: compute_query_id %q differs from %q", in.System, in.Instance, in.ComputeQueryID, ref.ComputeQueryID))
			}
		}
	}
	sort.Slice(g.Diff, func(i, j int) bool { return g.Diff[i].Setting+g.Diff[i].Value < g.Diff[j].Setting+g.Diff[j].Value })
	return g
}

// ---- H5: the client must not be the bottleneck ----

// Limits of H5 (design 4): the client machine's CPU averaged over all cores
// stays below 70 percent, no pgbench thread is above 90 percent, the network
// is below half of its capacity.
const (
	ClientCPULimit    = 0.70
	ClientThreadLimit = 0.90
	ClientNetLimit    = 0.50
)

// ClientSample is one second of the collector on the client machine.
type ClientSample struct {
	CPU       float64 // busy share over all cores, 0..1
	MaxThread float64 // busiest pgbench thread, 0..1
	Net       float64 // share of the NIC capacity in use, 0..1
}

// ClientBound says whether a run is client bound, and why. An empty window is
// bound: a run with no client samples cannot show that the client was enough.
// The decision is on the mean of the window for the CPU and the network and on
// the mean of the busiest thread (a single spike is not a bound).
func ClientBound(samples []ClientSample) (bool, string) {
	if len(samples) == 0 {
		return true, "no client samples: the client was not shown to be enough"
	}
	var cpu, th, net float64
	for _, s := range samples {
		cpu += s.CPU
		th += s.MaxThread
		net += s.Net
	}
	n := float64(len(samples))
	cpu, th, net = cpu/n, th/n, net/n
	switch {
	case cpu >= ClientCPULimit:
		return true, fmt.Sprintf("client CPU %.0f%% is at or above %.0f%%", cpu*100, ClientCPULimit*100)
	case th >= ClientThreadLimit:
		return true, fmt.Sprintf("a pgbench thread is %.0f%% busy, at or above %.0f%%", th*100, ClientThreadLimit*100)
	case net >= ClientNetLimit:
		return true, fmt.Sprintf("client network %.0f%% is at or above %.0f%%", net*100, ClientNetLimit*100)
	}
	return false, ""
}

// CPUBusy is the busy share between two readings of the first line of
// /proc/stat ("cpu user nice system idle iowait irq softirq steal ...").
func CPUBusy(prev, cur string) (float64, error) {
	p, err := procStatTotals(prev)
	if err != nil {
		return 0, err
	}
	c, err := procStatTotals(cur)
	if err != nil {
		return 0, err
	}
	dTotal, dIdle := c[0]-p[0], c[1]-p[1]
	if dTotal <= 0 {
		return 0, fmt.Errorf("/proc/stat did not advance")
	}
	return float64(dTotal-dIdle) / float64(dTotal), nil
}

// procStatTotals returns the total and the idle (idle plus iowait) ticks.
func procStatTotals(line string) ([2]int64, error) {
	f := strings.Fields(line)
	if len(f) < 6 || f[0] != "cpu" {
		return [2]int64{}, fmt.Errorf("not the aggregate cpu line of /proc/stat: %q", line)
	}
	var total, idle int64
	for i, s := range f[1:] {
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return [2]int64{}, fmt.Errorf("/proc/stat field %d: %w", i+1, err)
		}
		if i < 8 { // user..steal; guest is already inside user
			total += v
		}
		if i == 3 || i == 4 {
			idle += v
		}
	}
	return [2]int64{total, idle}, nil
}

// ParseCommonConf reads the common settings file (pg-common.conf): lines of
// "name = value", comments after "#", single quotes around a value removed.
func ParseCommonConf(text string) (map[string]string, error) {
	out := map[string]string{}
	for i, line := range strings.Split(text, "\n") {
		line = stripComment(line)
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("common settings line %d: no '='", i+1)
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		v = strings.Trim(v, "'")
		if k == "" {
			return nil, fmt.Errorf("common settings line %d: no name", i+1)
		}
		if _, dup := out[k]; dup {
			return nil, fmt.Errorf("common settings line %d: %s is set twice", i+1, k)
		}
		out[k] = v
	}
	return out, nil
}

// stripComment removes a "#" comment that is outside single quotes.
func stripComment(line string) string {
	in := false
	for i, c := range line {
		switch {
		case c == '\'':
			in = !in
		case c == '#' && !in:
			return line[:i]
		}
	}
	return line
}
