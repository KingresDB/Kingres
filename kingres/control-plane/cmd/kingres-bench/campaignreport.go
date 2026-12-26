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
//	label.txt                                                  the hardware description (rig/describe.sh) and the build under test
//
// Every figure of the report is printed under the label that says what the machine is: nothing here may be read as a result of dedicated hardware.
// An invalid repetition is listed and not used. A digest that differs between two systems for the same workload and parameters is listed first.
const reportLabel = "**One developer machine, a WSL2 virtual machine, not dedicated hardware.** Figures compare systems on this machine under the same conditions; " +
	"they are not capacity claims. Each row gives the median, the minimum and the maximum over the valid repetitions."

// reportShort is printed under the heading of every cell, so that no table is read without it.
const reportShort = "_One developer machine (WSL2), not dedicated hardware: figures compare systems under the same conditions and are not capacity claims. Failed and unknown transfers are different failure modes and are not comparable between systems._"

// patroniP4Label is printed with every result of the fault P4 on S2 (and in the findings that name it): the owner decided on 2026-12-22 that the result is published only with it.
// It is generated here so that no table and no finding can be written without it.
const patroniP4Label = "Patroni ran without a watchdog because WSL2 has none. Patroni's documentation says a watchdog is needed to prevent this loss. This result says nothing about Patroni with a watchdog."

// cellLabel is the fixed text that belongs to a cell whatever its figures are (empty when there is none).
func cellLabel(system, params string) string {
	if system == "s2" && strings.HasSuffix(params, "-P4") {
		return patroniP4Label
	}
	return ""
}

type figure struct {
	vals []float64
	unit string
}

type cellAgg struct {
	workload, system, params string
	reps, invalid            int
	invalidWhy               []string
	findings                 []string // violations, failed runs and transient first-read violations, listed first in the report
	violations               int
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
	fmt.Fprintln(w, "# Comparison campaign, draft report")
	fmt.Fprintln(w)
	fmt.Fprintln(w, reportLabel)
	fmt.Fprintln(w)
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
			if l := cellLabel(c.system, c.params); l != "" {
				why += " [" + l + "]"
			}
			findings = append(findings, fmt.Sprintf("- %s | %s | %s: %s", c.workload, c.system, c.params, why))
		}
	}
	if len(findings) > 0 {
		fmt.Fprintln(w, "## Invalid repetitions: failed runs and violations of the invariants (findings, listed first, never part of a median)")
		fmt.Fprintln(w)
		for _, f := range findings {
			fmt.Fprintln(w, f)
		}
		fmt.Fprintln(w)
	}
	cur := ""
	for _, c := range cells {
		if c.workload != cur {
			cur = c.workload
			fmt.Fprintf(w, "## %s\n\n", cur)
		}
		hv := ""
		if c.violations > 0 {
			hv = fmt.Sprintf(", **%d with violations of the invariants**", c.violations)
		}
		fmt.Fprintf(w, "### %s, %s (%d valid repetition(s), %d invalid%s)\n\n", c.system, c.params, c.reps-c.invalid, c.invalid, hv)
		fmt.Fprintf(w, "%s\n\n", reportShort)
		if l := cellLabel(c.system, c.params); l != "" {
			fmt.Fprintf(w, "**%s**\n\n", l)
		}
		for _, why := range c.invalidWhy {
			fmt.Fprintf(w, "- invalid repetition: %s\n", why)
		}
		if len(c.invalidWhy) > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintln(w, "| figure | median | min | max | unit |")
		fmt.Fprintln(w, "|---|---|---|---|---|")
		names := make([]string, 0, len(c.fig))
		for n := range c.fig {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			f := c.fig[n]
			s := append([]float64(nil), f.vals...)
			sort.Float64s(s)
			mid := s[len(s)/2]
			if violationFigure(n) || n == "check_first_read_violations" {
				mid = s[len(s)-1] // a finding is never averaged: the column shows the maximum
			}
			if n == "failover_observed" {
				mid = s[0] // reported as the minimum: one repetition without a failover (a restart in place) must show
			}
			fmt.Fprintf(w, "| %s | %s | %s | %s | %s |\n", n, num(mid), num(s[0]), num(s[len(s)-1]), f.unit)
		}
		fmt.Fprintln(w)
	}
	return writeFailover(filepath.Join(dir, "failover"), w)
}

func num(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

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
					c.violations++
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

func writeFailover(root string, w io.Writer) error {
	ents, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	fmt.Fprintln(w, "## Failover (W8): time to recover per injected fault")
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
	case "check_violations", "check_duplicate_refs", "check_missing_acknowledged", "check_wrong_balances", "check_total_mismatch", "check_read_back_error":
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
