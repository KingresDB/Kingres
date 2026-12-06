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
	// RoleSettings is pg_db_role_setting. The ones that apply to the session
	// of the benchmark (BenchDatabase and BenchRole) override pg_settings.
	RoleSettings []RoleSetting `json:"role_settings,omitempty"`
	// BenchDatabase and BenchRole are what the clients of the run connect as;
	// the gate refuses to guess them.
	BenchDatabase string `json:"bench_database"`
	BenchRole     string `json:"bench_role"`
	// Units is pg_settings.unit per name ("8kB", "kB", "ms", "s", "min"): a
	// bare number is read in it, so 8GB and 1048576 (kB) compare equal.
	Units map[string]string `json:"units,omitempty"`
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

// RoleSetting is one row of pg_db_role_setting. An empty Database or Role is
// the row for all databases or all roles (oid 0).
type RoleSetting struct {
	Database string `json:"database"`
	Role     string `json:"role"`
	Name     string `json:"name"`
	Value    string `json:"value"`
}

// effective returns the value that governs a session of the benchmark. PostgreSQL
// applies, from the weakest: pg_settings, the row for all, the database, the
// role, the role in the database. Every setting can be set so, not only the
// durability ones, so every setting is read through the rows.
func (i InstanceSettings) effective(name string) (string, bool) {
	v, ok := i.Settings[name]
	best := -1
	for _, rs := range i.RoleSettings {
		if rs.Name != name {
			continue
		}
		if (rs.Database != "" && rs.Database != i.BenchDatabase) || (rs.Role != "" && rs.Role != i.BenchRole) {
			continue
		}
		rank := 0
		if rs.Database != "" {
			rank += 1
		}
		if rs.Role != "" {
			rank += 2
		}
		if rank > best {
			best, v, ok = rank, rs.Value, true
		}
	}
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
		if in.BenchDatabase == "" || in.BenchRole == "" {
			g.Refusals = append(g.Refusals, fmt.Sprintf("%s %s: the database and role of the benchmark are not given, so the role settings cannot be read", in.System, in.Instance))
		}
		for _, n := range names {
			got, ok := in.effective(n)
			want := common[n]
			if ok && sameValue(got, want, in.Units[n]) {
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

// sameValue compares two setting values after the normalisation of PostgreSQL:
// booleans (on, true, yes, 1 and the others), sizes (kB, MB, GB, TB, 1024
// based) and times (us, ms, s, min, h, d). A bare number is read in unit, the
// pg_settings unit of the setting ("8kB" is blocks of 8 kB, "kB", "ms", ...).
// Values that are not numbers compare as text, case-insensitively.
func sameValue(a, b, unit string) bool {
	if a == b {
		return true
	}
	if x, ok := normBool(a); ok {
		y, ok2 := normBool(b)
		return ok2 && x == y
	}
	if x, ok := normNumber(a, unit); ok {
		y, ok2 := normNumber(b, unit)
		return ok2 && x == y
	}
	return strings.EqualFold(a, b)
}

func normBool(s string) (bool, bool) {
	switch strings.ToLower(s) {
	case "on", "true", "yes", "1", "t", "y":
		return true, true
	case "off", "false", "no", "0", "f", "n":
		return false, true
	}
	return false, false
}

var unitMult = map[string]float64{
	"b": 1, "kb": 1 << 10, "mb": 1 << 20, "gb": 1 << 30, "tb": 1 << 40,
	"us": 1e-3, "ms": 1, "s": 1000, "min": 60000, "h": 3600000, "d": 86400000,
}

// normNumber returns the value in bytes or milliseconds (or the bare number
// when no unit applies).
func normNumber(s, unit string) (float64, bool) {
	s = strings.TrimSpace(s)
	i := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.' || s[i] == '-') {
		i++
	}
	if i == 0 {
		return 0, false
	}
	n, err := strconv.ParseFloat(s[:i], 64)
	if err != nil {
		return 0, false
	}
	suf := strings.ToLower(strings.TrimSpace(s[i:]))
	if suf == "" {
		suf = strings.ToLower(unit)
	}
	if suf == "" {
		return n, true
	}
	// a unit such as "8kB" is a block size: 8 times kB
	j := 0
	for j < len(suf) && suf[j] >= '0' && suf[j] <= '9' {
		j++
	}
	k := 1.0
	if j > 0 {
		k, _ = strconv.ParseFloat(suf[:j], 64)
		suf = suf[j:]
	}
	m, ok := unitMult[suf]
	if !ok {
		return 0, false
	}
	return n * k * m, true
}
