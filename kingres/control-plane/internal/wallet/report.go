// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package wallet

import (
	"fmt"
	"math"
	"sort"
)

// Phase figures of one window of the run (issue 119: throughput, p50/p95/p99, retries and errors before, during and after an event).
type Phase struct {
	Name        string         `json:"name"`
	FromNs      int64          `json:"from_ns"`
	ToNs        int64          `json:"to_ns"`
	Transfers   int            `json:"transfers"` // transfers that completed in the window
	OK          int            `json:"ok"`
	OKDirect    int            `json:"ok_direct"`   // with a direct COMMIT reply
	OKInferred  int            `json:"ok_inferred"` // inferred from the duplicate-key reply of a retry
	Failed      int            `json:"failed"`
	Unknown     int            `json:"unknown"`
	Retries     int            `json:"retries"` // attempts beyond the first, over the transfers that completed in the window
	TPS         float64        `json:"tps"`     // acknowledged transfers per second
	P50Ms       float64        `json:"p50_ms"`  // latency of acknowledged transfers, first attempt to last, including retries
	P95Ms       float64        `json:"p95_ms"`
	P99Ms       float64        `json:"p99_ms"`
	P99FromDue  float64        `json:"p99_from_due_ms"` // the same from the time the schedule wanted the transfer to start (counts the wait of a late client)
	MaxMs       float64        `json:"max_ms"`
	ErrorsBySQL map[string]int `json:"errors_by_cause,omitempty"`
}

// Window computes the figures of the transfers that completed in [from, to) nanoseconds.
func Window(ops []Op, name string, from, to int64) Phase {
	p := Phase{Name: name, FromNs: from, ToNs: to, ErrorsBySQL: map[string]int{}}
	var lat, latDue []float64
	for _, o := range ops {
		if o.CompleteNs < from || o.CompleteNs >= to {
			continue
		}
		p.Transfers++
		p.Retries += o.Attempts - 1
		switch o.Outcome {
		case OutcomeOK:
			p.OK++
			if o.Inferred() {
				p.OKInferred++
			} else {
				p.OKDirect++
			}
			lat = append(lat, float64(o.CompleteNs-o.InvokeNs)/1e6)
			latDue = append(latDue, float64(o.CompleteNs-o.DueNs)/1e6)
		case OutcomeFail:
			p.Failed++
			p.ErrorsBySQL["fail:"+o.SQLState]++
		default:
			p.Unknown++
			p.ErrorsBySQL["unknown:"+o.Cause]++
		}
	}
	if secs := float64(to-from) / 1e9; secs > 0 {
		p.TPS = float64(p.OK) / secs
	}
	p.P50Ms, p.P95Ms, p.P99Ms = pct(lat, 50), pct(lat, 95), pct(lat, 99)
	p.P99FromDue = pct(latDue, 99)
	p.MaxMs = pct(lat, 100)
	return p
}

// pct is the nearest-rank percentile of a sample, 0 for an empty one.
func pct(v []float64, q float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	k := int(math.Ceil(q / 100 * float64(len(s))))
	if k < 1 {
		k = 1
	}
	if k > len(s) {
		k = len(s)
	}
	return s[k-1]
}

// Event is a named instant of the run in nanoseconds from its start (the scripts write the wall clock; the caller converts).
type Event struct {
	Name string
	Ns   int64
}

// Recovery is what happened after an event that disturbs the service (a failover, a rebalance).
type Recovery struct {
	EventNs         int64   `json:"event_ns"`
	FirstOKAfterMs  float64 `json:"first_ok_after_ms"`             // from the event to the first acknowledged transfer that STARTED after it (a transfer in flight when the fault came may still succeed within milliseconds: this is not the outage)
	OutageEndMs     float64 `json:"first_ok_after_longest_gap_ms"` // from the event to the acknowledged transfer that ends the longest gap of the WHOLE system (-1: the gap lasts to the end of the run); for a partly available system (S4: one group of three) this is small, see the disturbed figures
	LongestGapMs    float64 `json:"longest_gap_ms"`                // the longest time with no acknowledged transfer completing anywhere, from the event on
	RecoveredAfterS float64 `json:"recovered_after_s"`             // from the event to the end of the last second below half of the rate before it (0: never below)
	Recovered90S    float64 `json:"recovered_90_after_s"`          // the same for 90 percent of the rate before the event
	BeforeRate      float64 `json:"before_rate_tps"`
	NeverRecovered  bool    `json:"never_recovered"`
	// What a partial outage looks like: the transfers that completed after the event and were disturbed (failed, unknown, or acknowledged only after a retry).
	DisturbedFirstMs      float64 `json:"disturbed_first_ms"`  // event to the first disturbed transfer to complete (-1: none)
	DisturbedUntilMs      float64 `json:"disturbed_until_ms"`  // event to the last disturbed transfer to complete (-1: none): the service of the affected part is whole again after this
	DisturbedCount        int     `json:"disturbed_transfers"` // disturbed transfers that completed from the event on
	DisturbedFailed       int     `json:"disturbed_failed"`
	DisturbedUnknown      int     `json:"disturbed_unknown"`
	DisturbedWallets      int     `json:"disturbed_wallets"`              // distinct source wallets of the disturbed transfers: the part of the wallet range that felt the outage
	AffectedShare         float64 `json:"disturbed_share"`                // disturbed transfers over all transfers that completed from the event to DisturbedUntil
	OutOfRange            bool    `json:"out_of_range"`                   // the event lies after the end of the run: nothing is measured
	BeforeDisturbedPerS   float64 `json:"before_disturbed_per_s"`         // the noise: disturbed transfers a second in the window before the event (a retry that happens in normal operation)
	DisturbedUntilNoiseMs float64 `json:"disturbed_until_above_noise_ms"` // event to the end of the last whole second whose disturbed count exceeds twice the noise (-1: none)
	Before90LowShare      float64 `json:"before_share_seconds_below_90"`  // share of the whole seconds before the event with fewer acknowledged transfers than 90 percent of that window mean: the jitter rate90 must be read against
}

// Recover measures the recovery after the event at eventNs, against the acknowledged rate of the window [beforeFrom, eventNs). endNs is the end of the run.
func Recover(ops []Op, beforeFrom, eventNs, endNs int64) Recovery {
	r := Recovery{EventNs: eventNs, DisturbedFirstMs: -1, DisturbedUntilMs: -1}
	if eventNs > endNs || eventNs < 0 || beforeFrom > eventNs {
		r.OutOfRange = true // an event outside the run (a broken clock) measures nothing; the caller refuses it
		r.FirstOKAfterMs, r.OutageEndMs = -1, -1
		return r
	}
	var before int
	var oks []int64
	first := int64(-1)
	for _, o := range ops {
		if o.Outcome != OutcomeOK {
			continue
		}
		if o.CompleteNs >= beforeFrom && o.CompleteNs < eventNs {
			before++
		}
		if o.CompleteNs >= eventNs {
			oks = append(oks, o.CompleteNs)
		}
		if o.InvokeNs >= eventNs && (first < 0 || o.CompleteNs < first) {
			first = o.CompleteNs
		}
	}
	if secs := float64(eventNs-beforeFrom) / 1e9; secs > 0 {
		r.BeforeRate = float64(before) / secs
	}
	if first >= 0 {
		r.FirstOKAfterMs = float64(first-eventNs) / 1e6
	} else {
		r.FirstOKAfterMs = -1
	}
	sort.Slice(oks, func(i, j int) bool { return oks[i] < oks[j] })
	prev := eventNs
	r.OutageEndMs = 0
	for _, t := range oks {
		if g := t - prev; float64(g)/1e6 > r.LongestGapMs {
			r.LongestGapMs = float64(g) / 1e6
			r.OutageEndMs = float64(t-eventNs) / 1e6
		}
		prev = t
	}
	if g := float64(endNs-prev) / 1e6; len(oks) == 0 || g > r.LongestGapMs {
		r.LongestGapMs = g
		r.OutageEndMs = -1
	}
	// the last whole second after the event whose acknowledged count is below half of the rate before it
	nsec := int((endNs - eventNs) / 1e9)
	counts := make([]int, nsec+1)
	for _, t := range oks {
		if i := int((t - eventNs) / 1e9); i <= nsec {
			counts[i]++
		}
	}
	last, last90 := -1, -1
	for i := 0; i < nsec; i++ { // the final partial second is not judged
		if float64(counts[i]) < r.BeforeRate/2 {
			last = i
		}
		if float64(counts[i]) < r.BeforeRate*0.9 {
			last90 = i
		}
	}
	if last90 >= 0 {
		r.Recovered90S = float64(last90 + 1)
	}
	r.disturbed(ops)
	r.noise(ops, beforeFrom)
	switch {
	case last == nsec-1 && nsec > 0:
		r.NeverRecovered = true
		r.RecoveredAfterS = float64(nsec)
	case last >= 0:
		r.RecoveredAfterS = float64(last + 1)
	}
	return r
}

// Summary lines ("name<TAB>value<TAB>unit") of a phase.
func (p Phase) Lines(prefix string) []string {
	f := func(n string, v any, u string) string { return fmt.Sprintf("%s%s\t%v\t%s", prefix, n, v, u) }
	return []string{
		f("transfers", p.Transfers, "tx"), f("ok", p.OK, "tx"), f("ok_direct", p.OKDirect, "tx"), f("ok_inferred", p.OKInferred, "tx"), f("failed", p.Failed, "tx"), f("unknown", p.Unknown, "tx"), f("retries", p.Retries, "attempts"),
		f("tps", fmt.Sprintf("%.1f", p.TPS), "tx/s"),
		f("latency_p50", fmt.Sprintf("%.3f", p.P50Ms), "ms"), f("latency_p95", fmt.Sprintf("%.3f", p.P95Ms), "ms"), f("latency_p99", fmt.Sprintf("%.3f", p.P99Ms), "ms"),
		f("latency_p99_from_due", fmt.Sprintf("%.3f", p.P99FromDue), "ms"), f("latency_max", fmt.Sprintf("%.3f", p.MaxMs), "ms"),
	}
}

// disturbed fills the figures of a partial outage: which transfers, completing from the event on, did not go through cleanly (failed, unknown, or
// acknowledged after a retry), when the first and the last of them completed, and how many distinct source wallets they touched. A system whose
// other shards keep acknowledging has a small longest gap and a large disturbed-until: the second figure is the one that shows the affected part.
func (r *Recovery) disturbed(ops []Op) {
	wallets := map[int64]bool{}
	var total int
	var lastNs, firstNs int64 = -1, -1
	for _, o := range ops {
		if o.CompleteNs < r.EventNs {
			continue
		}
		total++
		if o.Outcome == OutcomeOK && o.Attempts <= 1 {
			continue
		}
		r.DisturbedCount++
		switch o.Outcome {
		case OutcomeFail:
			r.DisturbedFailed++
		case OutcomeOK:
		default:
			r.DisturbedUnknown++
		}
		wallets[o.From] = true
		if firstNs < 0 || o.CompleteNs < firstNs {
			firstNs = o.CompleteNs
		}
		if o.CompleteNs > lastNs {
			lastNs = o.CompleteNs
		}
	}
	r.DisturbedWallets = len(wallets)
	if lastNs < 0 {
		return
	}
	r.DisturbedFirstMs = float64(firstNs-r.EventNs) / 1e6
	r.DisturbedUntilMs = float64(lastNs-r.EventNs) / 1e6
	var inWindow, dist int
	for _, o := range ops {
		if o.CompleteNs >= r.EventNs && o.CompleteNs <= lastNs {
			inWindow++
			if !(o.Outcome == OutcomeOK && o.Attempts <= 1) {
				dist++
			}
		}
	}
	if inWindow > 0 {
		r.AffectedShare = float64(dist) / float64(inWindow)
	}
}

// noise measures what the window before the event looks like: the disturbed transfers a second in normal operation, and how often a whole second falls below 90
// percent of the window's own mean. disturbed_until is then also given as the end of the last second whose disturbed count is above twice that noise (and at least one).
func (r *Recovery) noise(ops []Op, beforeFrom int64) {
	r.DisturbedUntilNoiseMs = -1
	nb := int((r.EventNs - beforeFrom) / 1e9)
	if nb < 1 {
		return
	}
	okSec := make([]int, nb)
	var dist, okTotal int
	for _, o := range ops {
		if o.CompleteNs < beforeFrom || o.CompleteNs >= beforeFrom+int64(nb)*1e9 {
			continue
		}
		if o.Outcome != OutcomeOK || o.Attempts > 1 {
			dist++
		}
		if o.Outcome == OutcomeOK {
			okSec[int((o.CompleteNs-beforeFrom)/1e9)]++
			okTotal++
		}
	}
	r.BeforeDisturbedPerS = float64(dist) / float64(nb)
	mean := float64(okTotal) / float64(nb)
	low := 0
	for _, c := range okSec {
		if float64(c) < mean*0.9 {
			low++
		}
	}
	r.Before90LowShare = float64(low) / float64(nb)
	// the last second after the event whose disturbed count exceeds twice the noise
	last := -1
	counts := map[int]int{}
	for _, o := range ops {
		if o.CompleteNs >= r.EventNs && (o.Outcome != OutcomeOK || o.Attempts > 1) {
			counts[int((o.CompleteNs-r.EventNs)/1e9)]++
		}
	}
	thr := 2 * r.BeforeDisturbedPerS
	if thr < 1 {
		thr = 1 // one stray retry in a second is not an outage
	}
	for s, c := range counts {
		if float64(c) > thr && s > last {
			last = s
		}
	}
	if last >= 0 {
		r.DisturbedUntilNoiseMs = float64(last+1) * 1000
	}
}
