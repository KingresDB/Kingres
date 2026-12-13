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

type figure struct {
	vals []float64
	unit string
}

type cellAgg struct {
	workload, system, params string
	reps, invalid            int
	invalidWhy               []string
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
	cur := ""
	for _, c := range cells {
		if c.workload != cur {
			cur = c.workload
			fmt.Fprintf(w, "## %s\n\n", cur)
		}
		fmt.Fprintf(w, "### %s, %s (%d valid repetition(s), %d invalid)\n\n", c.system, c.params, c.reps-c.invalid, c.invalid)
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
			fmt.Fprintf(w, "| %s | %s | %s | %s | %s |\n", n, num(s[len(s)/2]), num(s[0]), num(s[len(s)-1]), f.unit)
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
			if b, err := os.ReadFile(filepath.Join(r, "meta.json")); err == nil {
				var m struct {
					Valid  *bool  `json:"valid"`
					Reason string `json:"reason"`
				}
				if json.Unmarshal(b, &m) == nil && m.Valid != nil && !*m.Valid {
					c.invalid++
					c.invalidWhy = append(c.invalidWhy, filepath.Base(r)+": "+m.Reason)
					continue
				}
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
