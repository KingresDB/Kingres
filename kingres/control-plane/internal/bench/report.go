// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package bench

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// ReportInput is what the report generator reads: the campaign, its runs, and
// the owner's decision on publication.
type ReportInput struct {
	Campaign *Campaign
	Runs     []*Descriptor
	// Publish is true when the report is for publication. Then every row must
	// be publishable, otherwise the report refuses.
	Publish bool
	// Noise is the A/A bound per workload class: "read", "write", "analytic",
	// "load". A missing class is not qualified (H6).
	Noise map[string]float64
}

// Row is one line of the summary: one cell on one system.
type Row struct {
	Workload   string   `json:"workload"`
	Size       Size     `json:"size"`
	System     SystemID `json:"system"`
	N          int      `json:"n"`
	Throughput Summary  `json:"throughput"`
	RunIDs     []string `json:"run_ids"`
	Setup      string   `json:"setup"`
}

// Summary is summary.json (design 14.1): the figures in machine-readable form.
type ReportSummary struct {
	Campaign    string            `json:"campaign"`
	Publication string            `json:"publication"`
	ValidRuns   int               `json:"valid_runs"`
	InvalidRuns int               `json:"invalid_runs"`
	Invalid     map[string]string `json:"invalid,omitempty"`
	Limits      string            `json:"limits"`
	Rows        []Row             `json:"rows"`
}

// FormatFigure writes one figure in the format of design 14.4 item 2:
// "12,340 tps (median of 5, range 12,100 to 12,520; S4, 3 servers, rig R1,
// PostgreSQL 18.7, KingresDB 0.4.0 at <commit>, 2026-12-10, run <id>)".
func FormatFigure(d *Descriptor) (string, error) {
	if err := d.Valid(); err != nil {
		return "", err
	}
	s, err := throughputSummary(d)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s tps (median of %d, range %s to %s; %s, %d servers, rig %s, PostgreSQL %d.%d, KingresDB %s at %s, %s, run %s)",
		commas(s.Median), s.N, commas(s.Min), commas(s.Max), d.System.ID, len(d.System.Topology), d.Rig.ID,
		d.Product.PGMajor, d.Product.PGMinor, d.Product.Version, d.Product.Commit,
		d.StartedUTC.UTC().Format("2006-01-02"), d.RunID), nil
}

func commas(f float64) string {
	n := int64(f + 0.5)
	if f < 0 {
		n = int64(f - 0.5)
	}
	neg := n < 0
	if neg {
		n = -n
	}
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		s = "-" + s
	}
	return s
}

var tpcWord = regexp.MustCompile(`TPC-[A-Z]`)

// CheckNoTPCClaim implements H10: the words TPC-C, TPC-H and the like appear
// only after "in the shape of".
func CheckNoTPCClaim(text string) error {
	for _, loc := range tpcWord.FindAllStringIndex(text, -1) {
		start := loc[0] - len("in the shape of ")
		if start < 0 || !strings.EqualFold(text[start:loc[0]], "in the shape of ") {
			return fmt.Errorf("the word %q stands alone at offset %d: it may appear only as \"in the shape of\" (H10)", text[loc[0]:loc[1]], loc[0])
		}
	}
	return nil
}

func setupLine(d *Descriptor) string {
	return fmt.Sprintf("setup: %s, %d servers, rig %s (%s), PostgreSQL %d.%d, KingresDB %s at %s, workload %s (scripts %s), size %s, %d s measured, mode %s, %d clients, %s",
		d.System.ID, len(d.System.Topology), d.Rig.ID, d.Rig.Tier, d.Product.PGMajor, d.Product.PGMinor, d.Product.Version, d.Product.Commit,
		d.Workload.ID, short(d.Workload.ScriptsHash), d.Workload.Size, d.Workload.MeasureSec, d.Workload.Mode, d.Workload.Clients,
		d.StartedUTC.UTC().Format("2006-01-02"))
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// Generate builds summary.json and summary.md. For a publication it refuses a
// row whose descriptor lacks a field, is from Tier 0 or is client bound, and
// it refuses a campaign without a limits paragraph (H1, H11, 14.4). A
// campaign that is not published is still summarised, with its invalid runs.
func Generate(in ReportInput) (*ReportSummary, string, error) {
	c := in.Campaign
	if c == nil || strings.TrimSpace(c.Limits) == "" {
		return nil, "", fmt.Errorf("report refused: the campaign has no limits paragraph (H11)")
	}
	sum := &ReportSummary{Campaign: c.ID, Publication: c.Publication, Limits: c.Limits, Invalid: map[string]string{}}
	type key struct {
		w  string
		sz Size
		s  SystemID
	}
	groups := map[key][]*Descriptor{}
	for _, d := range in.Runs {
		if in.Publish {
			if err := d.Publishable(); err != nil {
				if d.Invalid != "" {
					// An invalid run stays in the list with its reason.
					sum.InvalidRuns++
					sum.Invalid[d.RunID] = d.Invalid
					continue
				}
				return nil, "", fmt.Errorf("report refused: %w", err)
			}
		} else if err := d.Valid(); err != nil {
			sum.InvalidRuns++
			reason := d.Invalid
			if reason == "" {
				reason = err.Error()
			}
			sum.Invalid[d.RunID] = reason
			continue
		}
		sum.ValidRuns++
		k := key{d.Workload.ID, d.Workload.Size, d.System.ID}
		groups[k] = append(groups[k], d)
	}
	keys := make([]key, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.w != b.w {
			return a.w < b.w
		}
		if a.sz != b.sz {
			return a.sz < b.sz
		}
		return a.s < b.s
	})
	for _, k := range keys {
		var vals []float64
		var ids []string
		for _, d := range groups[k] {
			// Every repetition of a run is a repetition of the cell.
			for _, r := range d.Repetitions {
				vals = append(vals, r.Throughput)
			}
			ids = append(ids, d.RunID)
		}
		s, err := Summarize(vals)
		if err != nil {
			return nil, "", err
		}
		sort.Strings(ids)
		sum.Rows = append(sum.Rows, Row{Workload: k.w, Size: k.sz, System: k.s, N: s.N, Throughput: s, RunIDs: ids, Setup: setupLine(groups[k][0])})
	}
	md := renderMarkdown(sum, in)
	if err := CheckNoTPCClaim(md); err != nil {
		return nil, "", fmt.Errorf("report refused: %w", err)
	}
	return sum, md, nil
}

func renderMarkdown(s *ReportSummary, in ReportInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Campaign %s\n\n", s.Campaign)
	pub := s.Publication
	if pub == "" {
		pub = "not decided"
	}
	fmt.Fprintf(&b, "Publication: %s. Valid runs: %d. Invalid runs: %d.\n\n", pub, s.ValidRuns, s.InvalidRuns)
	fmt.Fprintf(&b, "Limits: %s\n\n", strings.TrimSpace(s.Limits))
	if len(in.Campaign.Switches) > 0 {
		names := make([]string, 0, len(in.Campaign.Switches))
		for k := range in.Campaign.Switches {
			names = append(names, k)
		}
		sort.Strings(names)
		var parts []string
		for _, k := range names {
			parts = append(parts, k+"="+in.Campaign.Switches[k])
		}
		fmt.Fprintf(&b, "Switches: %s.\n\n", strings.Join(parts, ", "))
	}
	cur := ""
	for i, r := range s.Rows {
		head := r.Workload + " at " + string(r.Size)
		if head != cur {
			if cur != "" {
				fmt.Fprintf(&b, "\n%s\n\n", s.Rows[i-1].Setup)
			}
			cur = head
			fmt.Fprintf(&b, "## %s\n\n| System | n | Median | Min | Max | Spread |\n|---|---|---|---|---|---|\n", head)
		}
		fmt.Fprintf(&b, "| %s | %d | %s | %s | %s | %.1f%% |\n", r.System, r.N, commas(r.Throughput.Median), commas(r.Throughput.Min), commas(r.Throughput.Max), r.Throughput.Spread*100)
	}
	if len(s.Rows) > 0 {
		fmt.Fprintf(&b, "\n%s\n", s.Rows[len(s.Rows)-1].Setup)
	}
	if len(s.Invalid) > 0 {
		ids := make([]string, 0, len(s.Invalid))
		for id := range s.Invalid {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		b.WriteString("\n## Invalid runs\n\n")
		for _, id := range ids {
			fmt.Fprintf(&b, "- %s: %s\n", id, s.Invalid[id])
		}
	}
	return b.String()
}

// JSON returns summary.json.
func (s *ReportSummary) JSON() ([]byte, error) { return json.MarshalIndent(s, "", "  ") }

// VerdictText renders a comparison for the report. It never prints a bare
// ratio: the medians, the ranges and the verdict are always together (H2).
func VerdictText(nameA string, a Summary, nameB string, b Summary, v Verdict) string {
	return fmt.Sprintf("%s: median %s (range %s to %s, n=%d) against %s: median %s (range %s to %s, n=%d): %s",
		nameA, commas(a.Median), commas(a.Min), commas(a.Max), a.N,
		nameB, commas(b.Median), commas(b.Min), commas(b.Max), b.N, v)
}
