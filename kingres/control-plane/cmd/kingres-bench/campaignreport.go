// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// campaign-report turns the result directory of the developer-machine campaign (design 22, note of 2026-12-13) into the draft report in Markdown.
//
// Layout of the directory (written by kingres/bench/campaign-run.sh):
//
//	cells/<workload>__<system>__<params>/rep<k>/summary.tsv    one "name<TAB>value<TAB>unit" per figure (the output of a workload script)
//	cells/<...>/rep<k>/meta.json                               {"valid":false,"reason":"..."} when the repetition is invalid (optional)
//	failover/<system>__<profile>__<fault>/rep<k>/cell.json     the output of failover.sh
//	label.txt                                                  the label of the figures ("label: ..."), the machine (rig/describe.sh) and the build under test
//
// Every figure of the report is printed under the label of label.txt, which says what the machine is: nothing here may be read as a result of dedicated hardware.
// An invalid repetition is listed and not used. A digest that differs between two systems for the same workload and parameters is listed first.

// machine is what label.txt says about the machine of a result directory.
type machine struct {
	label string
	wsl   bool
	// project is set only by the project's own campaign (KGB_PROJECT_CAMPAIGN=1 of campaign-run.sh), on whose machine it was checked that no watchdog can be had.
	project bool
}

func readMachine(dir string) machine {
	m := machine{label: "one machine that is not described (no label in label.txt), not a production benchmark"}
	b, err := os.ReadFile(filepath.Join(dir, "label.txt"))
	if err != nil {
		return m
	}
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimRight(l, "\r")
		if v, ok := strings.CutPrefix(l, "label: "); ok {
			m.label = v
		}
		if l == "proc_version_wsl=yes" {
			m.wsl = true
		}
		if l == "project_campaign=yes" {
			m.project = true
		}
	}
	return m
}

func (m machine) sentence() string { return strings.ToUpper(m.label[:1]) + m.label[1:] }

// header is printed once at the top of the report.
func (m machine) header() string {
	return "**" + m.sentence() + ".** Figures compare systems on this machine under the same conditions; they are not capacity claims. " +
		"Each row gives the number of valid repetitions that reported the figure (n, of all valid ones), the median, the minimum and the maximum; a yes/no figure says in how many of them it was yes."
}

// short is printed under the heading of every table, so that no table is read without it.
func (m machine) short() string {
	return "_" + m.sentence() + ": figures compare systems under the same conditions and are not capacity claims. Failed and unknown transfers are different failure modes and are not comparable between systems._"
}

// patroniP4Label is printed with every result of the fault P4 on S2 (and in the findings that name it): the owner decided on 2026-12-22 that the result is published only with it.
// It is generated here so that no table and no finding can be written without it. What was checked about a watchdog is said only of the project's own machine; any
// other run says that this harness configures none.
func patroniP4Label(m machine) string {
	why := " because this harness configures no watchdog."
	if m.wsl && m.project {
		why = " because no /dev/watchdog was available in this WSL2 environment and softdog could not be enabled there."
	}
	return "Patroni ran without a watchdog" + why + " Patroni's documentation says a watchdog is needed to prevent this loss. This result says nothing about Patroni with a watchdog."
}

const (
	clientDirect  = "libpq connection string naming both nodes (target_session_attrs=read-write), no proxy"
	clientHAProxy = "through HAProxy checking Patroni's REST endpoint /primary (the read-back after the run goes to the nodes directly)"
)

func clientSetup(params string) string {
	if strings.Contains(params, "-haproxy") {
		return clientHAProxy
	}
	return clientDirect
}

func isPatroniP4(system, params string) bool {
	return system == "s2" && strings.HasSuffix(params, "-P4")
}

// cellLabel is the text that has to go with every finding of a cell (empty when there is none).
func cellLabel(m machine, system, params string) string {
	if isPatroniP4(system, params) {
		return patroniP4Label(m) + " Client setup: " + clientSetup(params) + "."
	}
	return ""
}

// cellNotes are the differences that belong beside the figures of a cell, whatever they are.
func cellNotes(workload, system, params string) []string {
	var n []string
	failover := workload == "w9fo"
	switch system {
	case "s2":
		if failover {
			n = append(n, "Client setup: "+clientSetup(params)+".",
				"The fault hits the server of S2's one primary: all writes depend on it.")
		}
		if isPatroniP4(system, params) {
			n = append(n, redundancyNote)
		}
	case "s3":
		n = append(n, "S3 clients connect without TLS (a one-server KingresDB cluster has ssl off); S1, S2 and S4 use TLS 1.3.")
	case "s4":
		n = append(n, "S4 has three server containers and S2 two, each with the same limits: S4 is given more total CPU and memory, by design.")
		if failover {
			n = append(n, "The fault hits kgb-k2, the server of the primary of one of the three shard groups and of a standby of another; the other two primaries stay. "+
				server1Note, redundancyNote)
		}
	}
	return n
}

// server1Note says why it matters which server is never faulted (internal/leader: the manager leader is the server that holds the primary of shard group 0).
const server1Note = "Server 1 is never faulted. The cluster is set up on it, so at the start it holds the primary of the map group: the control plane's leader, which runs the failovers, " +
	"and the system database are there. The loss of that server, the leader included, is not measured."

// redundancyNote: the two probes read different things.
const redundancyNote = "\"Redundancy lost\" of S2 P4 and of S4 are not comparable: on S2 it is the moment Patroni stops answering (replication may still be whole), on S4 the moment a server container " +
	"is no longer healthy or a standby not ready."

const differences = `## How the systems differ (read with every comparison)

- S4 has three data servers, S2 two and S1 and S3 one, with the same limits per server container: S4 is given more total CPU and memory than S2 and S1, by design.
- S3 serves its clients without TLS; S1, S2 and S4 use TLS 1.3 with SCRAM.
- In a failover cell S2 loses the server of its one primary. S4 loses one of three servers (the primary of one shard group and a standby of another) and never server 1, which at the start carries the control plane's leader and the system database: the loss of that server is not measured.
- S2's failover timers can be set lower than S4's 30 s floor (a limit written in the product, not a measured safe minimum).
- S4 pays two-phase commit for a transfer between two shard groups.
- S2 has one etcd container, on the same machine as everything else. etcd, and HAProxy in the proxy cell, run on CPUs outside the two server limits of S2.
- "Redundancy lost" of S2 P4 (Patroni stops answering) and of S4 (a server container not healthy, a standby not ready) are not comparable.
- The Patroni configuration has not been reviewed by an outside expert.
- The cells run in the order of the plan (S1, S2, S3, S4) and the repetitions of a cell one after another: a drift of the machine over the hours is not averaged out.
- An acknowledged transfer is "direct" when the COMMIT reply reached the client and "inferred" when a retry met the duplicate key of its own reference; the two are counted apart.
`

type figure struct {
	vals []float64
	unit string
}

// violatedRep is a repetition with a violated invariant: its figures enter no median and are listed on their own.
type violatedRep struct {
	name string
	vals map[string]float64
}

type cellAgg struct {
	workload, system, params string
	reps, invalid            int
	invalidWhy               []string
	findings                 []string // violations, failed runs and transient first-read violations, listed first in the report
	violated                 []violatedRep
	checked                  []map[string]float64 // the summaries of the repetitions whose invariants were checked: the valid and the violated ones
	fig                      map[string]*figure
	digests                  map[string]string // digest figure name -> value (first repetition; a change inside a cell is refused by the workload)
}

func cmdCampaignReport(args []string, out, errw io.Writer) int {
	fs := newFlags("campaign-report", errw)
	dir := fs.String("dir", "", "result directory of the campaign")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *dir == "" {
		fmt.Fprintln(errw, "campaign-report: -dir is required")
		return exitUsage
	}
	if err := writeCampaignReport(*dir, out); err != nil {
		fmt.Fprintln(errw, "campaign-report:", err)
		return exitUsage
	}
	return exitOK
}

func writeCampaignReport(dir string, w io.Writer) error {
	m := readMachine(dir)
	fmt.Fprintln(w, "# Comparison campaign, draft report")
	fmt.Fprintln(w)
	fmt.Fprintln(w, m.header())
	fmt.Fprintln(w)
	fmt.Fprintf(w, "%s\n", differences)
	if b, err := os.ReadFile(filepath.Join(dir, "label.txt")); err == nil {
		fmt.Fprintln(w, "```")
		fmt.Fprintln(w, strings.TrimRight(string(b), "\n"))
		fmt.Fprintln(w, "```")
		fmt.Fprintln(w)
	}
	cells, err := readCells(filepath.Join(dir, "cells"))
	if err != nil {
		return err
	}
	// digests that differ between systems
	byKey := map[string]map[string][]string{} // workload|params|figure -> value -> systems
	for _, c := range cells {
		for name, v := range c.digests {
			k := c.workload + "|" + c.params + "|" + strings.TrimPrefix(name, "")
			if byKey[k] == nil {
				byKey[k] = map[string][]string{}
			}
			byKey[k][v] = append(byKey[k][v], c.system)
		}
	}
	var bad []string
	for k, m := range byKey {
		if len(m) > 1 {
			bad = append(bad, fmt.Sprintf("- digest mismatch in %s: %v", k, m))
		}
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		fmt.Fprintln(w, "## Answers that differ between systems (findings, not results)")
		fmt.Fprintln(w)
		for _, b := range bad {
			fmt.Fprintln(w, b)
		}
		fmt.Fprintln(w)
	}
	var findings []string
	for _, c := range cells {
		for _, why := range c.findings {
			if l := cellLabel(m, c.system, c.params); l != "" {
				why += " [" + l + "]"
			}
			findings = append(findings, fmt.Sprintf("- %s | %s | %s: %s", c.workload, c.system, c.params, why))
		}
	}
	if len(findings) > 0 {
		fmt.Fprintln(w, "## Invalid repetitions: failed runs and violations of the invariants (findings, listed first, never part of a median)")
		fmt.Fprintln(w)
		fmt.Fprintln(w, m.short())
		fmt.Fprintln(w)
		for _, f := range findings {
			fmt.Fprintln(w, f)
		}
		fmt.Fprintln(w)
	}
	writePatroniP4(m, cells, w)
	cur := ""
	for _, c := range cells {
		if c.workload != cur {
			cur = c.workload
			fmt.Fprintf(w, "## %s\n\n", cur)
		}
		writeCell(m, c, w)
	}
	return writeFailover(m, filepath.Join(dir, "failover"), w)
}

// writePatroniP4 puts the client setups of S2 P4 side by side.
func writePatroniP4(m machine, cells []*cellAgg, w io.Writer) {
	var p4 []*cellAgg
	for _, c := range cells {
		if isPatroniP4(c.system, c.params) {
			p4 = append(p4, c)
		}
	}
	if len(p4) == 0 {
		return
	}
	fmt.Fprintln(w, "## S2, fault P4 (Patroni of the primary stopped): the client setups side by side")
	fmt.Fprintln(w)
	fmt.Fprintln(w, m.short())
	fmt.Fprintln(w)
	fmt.Fprintf(w, "**%s**\n\n", patroniP4Label(m))
	fmt.Fprintln(w, "Sums over the repetitions whose invariants were checked. An inferred acknowledgement had no COMMIT reply: a retry met the duplicate key of its own reference.")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "| cell | client setup | checked | with violations | acknowledged, direct | acknowledged, inferred | missing, direct | missing, inferred |")
	fmt.Fprintln(w, "|---|---|---|---|---|---|---|---|")
	for _, c := range p4 {
		sum := func(n string) string {
			t, seen := 0.0, false
			for _, s := range c.checked {
				if v, ok := s[n]; ok {
					t, seen = t+v, true
				}
			}
			if !seen {
				return "not recorded"
			}
			return num(t)
		}
		fmt.Fprintf(w, "| %s | %s | %d | %d | %s | %s | %s | %s |\n", c.params, clientSetup(c.params), len(c.checked), len(c.violated),
			sum("check_acknowledged_direct"), sum("check_acknowledged_inferred"), sum("check_missing_acknowledged_direct"), sum("check_missing_acknowledged_inferred"))
	}
	fmt.Fprintln(w)
}

// violatedColumns are the figures shown for a repetition with a violation.
var violatedColumns = []string{"check_violations", "check_missing_acknowledged_direct", "check_missing_acknowledged_inferred", "check_duplicate_refs", "check_wrong_balances",
	"check_acknowledged_direct", "check_acknowledged_inferred", "promoted_after_fault", "redundancy_restored_after_fault", "longest_gap_without_ok"}

func writeCell(m machine, c *cellAgg, w io.Writer) {
	valid := c.reps - c.invalid
	hv := ""
	if len(c.violated) > 0 {
		hv = fmt.Sprintf(", **%d with violations of the invariants**", len(c.violated))
	}
	fmt.Fprintf(w, "### %s, %s (%d valid repetition(s), %d invalid%s)\n\n", c.system, c.params, valid, c.invalid, hv)
	fmt.Fprintf(w, "%s\n\n", m.short())
	if isPatroniP4(c.system, c.params) {
		fmt.Fprintf(w, "**%s**\n\n", patroniP4Label(m))
	}
	for _, n := range cellNotes(c.workload, c.system, c.params) {
		fmt.Fprintf(w, "%s\n\n", n)
	}
	for _, why := range c.invalidWhy {
		fmt.Fprintf(w, "- invalid repetition: %s\n", why)
	}
	if len(c.invalidWhy) > 0 {
		fmt.Fprintln(w)
	}
	if len(c.violated) > 0 {
		fmt.Fprintln(w, "Repetitions with violations (their figures are in no median):")
		fmt.Fprintln(w)
		fmt.Fprintf(w, "| repetition | %s |\n", strings.Join(violatedColumns, " | "))
		fmt.Fprintf(w, "|%s\n", strings.Repeat("---|", len(violatedColumns)+1))
		for _, r := range c.violated {
			fmt.Fprintf(w, "| %s |", r.name)
			for _, n := range violatedColumns {
				if v, ok := r.vals[n]; ok {
					fmt.Fprintf(w, " %s |", num(v))
				} else {
					fmt.Fprint(w, " - |")
				}
			}
			fmt.Fprintln(w)
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, "| figure | n | median | min | max | unit |")
	fmt.Fprintln(w, "|---|---|---|---|---|---|")
	names := make([]string, 0, len(c.fig))
	for n := range c.fig {
		names = append(names, n)
	}
	sort.Strings(names)
	// every cell says in the table itself how many of its checked repetitions violated an invariant: the figures below are of the others only
	checked := 0
	for _, s := range c.checked {
		if _, ok := s["check_violations"]; ok {
			checked++
		}
	}
	if checked > 0 {
		fmt.Fprintf(w, "| repetitions with violations: %d of %d | - | - | - | - | - |\n", len(c.violated), checked)
	} else {
		fmt.Fprintln(w, "| repetitions with violations: no invariant was checked | - | - | - | - | - |")
	}
	for _, n := range names {
		f := c.fig[n]
		s := append([]float64(nil), f.vals...)
		sort.Float64s(s)
		mid := num(s[len(s)/2])
		switch {
		case violationFigure(n) || n == "check_first_read_violations":
			mid = num(s[len(s)-1]) // a finding is never averaged: the column shows the maximum
		case f.unit == "bool":
			// a median would hide the one repetition of three in which it was so
			yes := 0
			for _, v := range s {
				if v != 0 {
					yes++
				}
			}
			of := len(s)
			if n == "redundancy_never_degraded" { // written only when it is so
				of = valid
			}
			mid = fmt.Sprintf("yes in %d of %d", yes, of)
		}
		fmt.Fprintf(w, "| %s | %d/%d | %s | %s | %s | %s |\n", n, len(s), valid, mid, num(s[0]), num(s[len(s)-1]), f.unit)
	}
	fmt.Fprintln(w)
}

func num(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// readSummary returns the numeric figures of a summary.tsv (nil when there is none).
func readSummary(r string) map[string]float64 {
	b, err := os.ReadFile(filepath.Join(r, "summary.tsv"))
	if err != nil {
		return nil
	}
	m := map[string]float64{}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Split(l, "\t")
		if len(f) < 2 {
			continue
		}
		if v, err := strconv.ParseFloat(f[1], 64); err == nil {
			m[f[0]] = v
		}
	}
	return m
}

func readCells(root string) ([]*cellAgg, error) {
	ents, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []*cellAgg
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		parts := strings.SplitN(e.Name(), "__", 3)
		if len(parts) != 3 {
			continue
		}
		c := &cellAgg{workload: parts[0], system: parts[1], params: parts[2], fig: map[string]*figure{}, digests: map[string]string{}}
		reps, _ := filepath.Glob(filepath.Join(root, e.Name(), "rep*"))
		sort.Strings(reps)
		for _, r := range reps {
			if fi, err := os.Stat(r); err != nil || !fi.IsDir() {
				continue // rep1.log and the like sit next to the repetition directories
			}
			c.reps++
			if why, kind := repInvalid(r); why != "" {
				c.invalid++
				c.invalidWhy = append(c.invalidWhy, filepath.Base(r)+": "+why)
				if kind != "" {
					c.findings = append(c.findings, filepath.Base(r)+": "+why)
				}
				if kind == "violation" {
					s := readSummary(r)
					c.violated = append(c.violated, violatedRep{filepath.Base(r), s})
					c.checked = append(c.checked, s)
				}
				continue
			}
			if tf := transientFinding(r); tf != "" {
				c.findings = append(c.findings, filepath.Base(r)+": "+tf)
			}
			b, err := os.ReadFile(filepath.Join(r, "summary.tsv"))
			if err != nil {
				c.invalid++
				c.invalidWhy = append(c.invalidWhy, filepath.Base(r)+": no summary.tsv")
				continue
			}
			c.checked = append(c.checked, readSummary(r))
			for _, l := range strings.Split(string(b), "\n") {
				f := strings.Split(l, "\t")
				if len(f) < 2 {
					continue
				}
				if strings.HasSuffix(f[0], "_digest") {
					if _, ok := c.digests[f[0]]; !ok {
						c.digests[f[0]] = f[1]
					}
					continue
				}
				v, err := strconv.ParseFloat(f[1], 64)
				if err != nil {
					continue
				}
				if c.fig[f[0]] == nil {
					c.fig[f[0]] = &figure{}
					if len(f) > 2 {
						c.fig[f[0]].unit = f[2]
					}
				}
				c.fig[f[0]].vals = append(c.fig[f[0]].vals, v)
			}
		}
		if len(c.fig) > 0 || c.invalid > 0 {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].workload != out[j].workload {
			return out[i].workload < out[j].workload
		}
		if out[i].params != out[j].params {
			return out[i].params < out[j].params
		}
		return out[i].system < out[j].system
	})
	return out, nil
}

type foCell struct {
	Image    string `json:"image"`
	System   string `json:"system"`
	Fault    string `json:"fault"`
	Profile  string `json:"profile"`
	Topology string `json:"topology"`
	Timeout  int    `json:"failover_timeout_s"`
	Changes  int    `json:"leader_changes"`
	Run      struct {
		Lost     int  `json:"lost_acked_writes"`
		Complete bool `json:"final_read_complete"`
	} `json:"run"`
	M1 struct {
		First       float64 `json:"m1_first_ms"`
		All         float64 `json:"m1_all_ms"`
		Median      float64 `json:"m1_median_ms"`
		Max         float64 `json:"m1_max_ms"`
		Affected    int     `json:"affected"`
		Unrecovered int     `json:"unrecovered"`
	} `json:"m1"`
}

func writeFailover(m machine, root string, w io.Writer) error {
	ents, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	fmt.Fprintln(w, "## Failover (W8): time to recover per injected fault")
	fmt.Fprintln(w)
	fmt.Fprintln(w, m.short())
	fmt.Fprintln(w)
	fmt.Fprintln(w, "M1 is read from the history of the register load: from the last acknowledged write before the first failure of a key to its first acknowledged write after it. "+
		"A cell with unrecovered keys has no valid M1 for the whole database; the count is shown. A lost acknowledged write is a finding whatever the timing.")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "| cell | image | n | M1 first ms (median) | M1 median ms (median) | M1 max ms (median, max) | unrecovered keys (sum) | lost acked writes (sum) | leader changes (median) | incomplete final reads |")
	fmt.Fprintln(w, "|---|---|---|---|---|---|---|---|---|---|")
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() })
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		reps, _ := filepath.Glob(filepath.Join(root, e.Name(), "rep*", "cell.json"))
		var first, med, mx, ch []float64
		unrec, lost, incomplete := 0, 0, 0
		img := ""
		for _, r := range reps {
			b, err := os.ReadFile(r)
			if err != nil {
				continue
			}
			var c foCell
			if json.Unmarshal(b, &c) != nil {
				continue
			}
			img = c.Image
			first = append(first, c.M1.First)
			med = append(med, c.M1.Median)
			mx = append(mx, c.M1.Max)
			ch = append(ch, float64(c.Changes))
			unrec += c.M1.Unrecovered
			lost += c.Run.Lost
			if !c.Run.Complete {
				incomplete++
			}
		}
		if len(first) == 0 {
			continue
		}
		fmt.Fprintf(w, "| %s | %s | %d | %s | %s | %s, %s | %d | %d | %s | %d |\n", e.Name(), img, len(first), num(medianOf(first)), num(medianOf(med)), num(medianOf(mx)), num(maxOf(mx)), unrec, lost, num(medianOf(ch)), incomplete)
	}
	fmt.Fprintln(w)
	return nil
}

func medianOf(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	return s[len(s)/2]
}

func maxOf(v []float64) float64 {
	m := v[0]
	for _, x := range v {
		if x > m {
			m = x
		}
	}
	return m
}

// repInvalid says why a repetition directory must not enter any median, with its kind, or "" when it may. The kind is machine-readable and decides what the report lists
// first: "violation" (the summary reports a finding of the invariant check: a duplicated, lost or changed transfer, a wrong balance or total, a failed read-back; this wins over
// any meta.json, also over a proof run), "failure" (the directory of a failed run, a `kind` of "failure" in meta.json, or no meta.json at all), and "" for the other invalid
// repetitions (a machine that was not fit, a foreign load, a proof run), which are counted and shown under their cell. A violation is a result of the cell and never a figure to be averaged.
func repInvalid(r string) (why, kind string) {
	base := filepath.Base(r)
	if s, err := os.ReadFile(filepath.Join(r, "summary.tsv")); err == nil {
		for _, l := range strings.Split(string(s), "\n") {
			f := strings.Split(l, "\t")
			if len(f) < 2 {
				continue
			}
			if v, err := strconv.ParseFloat(f[1], 64); err == nil && v > 0 && violationFigure(f[0]) {
				return "invariant violation: " + f[0] + " = " + f[1] + examples(r), "violation"
			}
		}
	}
	if readSummary(r)["check_read_back_error"] > 0 {
		return "the read-back failed: the invariants were not checked", "failure"
	}
	b, err := os.ReadFile(filepath.Join(r, "meta.json"))
	if err != nil {
		return "no meta.json (the run did not finish or was not accepted by the orchestrator)", "failure"
	}
	var m struct {
		Valid  *bool  `json:"valid"`
		Kind   string `json:"kind"`
		Reason string `json:"reason"`
	}
	if json.Unmarshal(b, &m) != nil || m.Valid == nil {
		return "meta.json cannot be read", "failure"
	}
	if !*m.Valid {
		if m.Kind == "failure" || m.Kind == "violation" {
			return "the run of this repetition failed: " + m.Reason, m.Kind
		}
		return m.Reason, ""
	}
	if strings.Contains(base, "-failed") {
		return "the run of this repetition failed", "failure"
	}
	return "", ""
}

// transientFinding is the text for a repetition that is valid but whose first read-back saw a violation that the second read did not (a snapshot per shard group).
func transientFinding(r string) string {
	s, err := os.ReadFile(filepath.Join(r, "summary.tsv"))
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(s), "\n") {
		f := strings.Split(l, "\t")
		if len(f) >= 2 && f[0] == "check_first_read_violations" {
			if v, err := strconv.ParseFloat(f[1], 64); err == nil && v > 0 {
				return fmt.Sprintf("the first read-back found %s violation(s) that the second read, after a pause, did not (kept as a finding; see check-first-read.json)", f[1])
			}
		}
	}
	return ""
}

// violationFigure names the figures that count findings; they are never aggregated by a median.
func violationFigure(n string) bool {
	switch n {
	case "check_violations", "check_duplicate_refs", "check_missing_acknowledged", "check_missing_acknowledged_direct", "check_missing_acknowledged_inferred",
		"check_wrong_balances", "check_total_mismatch":
		return true
	}
	return false
}

func examples(r string) string {
	b, err := os.ReadFile(filepath.Join(r, "check.json"))
	if err != nil {
		return " (no check.json)"
	}
	var c struct {
		Examples []string `json:"examples"`
	}
	if json.Unmarshal(b, &c) != nil || len(c.Examples) == 0 {
		return ""
	}
	if len(c.Examples) > 3 {
		c.Examples = c.Examples[:3]
	}
	return "; examples: " + strings.Join(c.Examples, " | ")
}
