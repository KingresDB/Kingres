// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"fmt"
	"sort"
)

// M1Result is the time to recover of one injected fault, read from the history of the register workload (design 12.7, measure M1; W8 of design 8.1).
// All times are on the clock of the history (nanoseconds since the start of the recorder).
type M1Result struct {
	FaultNs int64 `json:"fault_ns"`
	// Keys written after the fault, and the keys that had a write that failed or was indeterminate at or after it (the affected key range: for S4
	// the keys of the group that lost its primary, for S2 every key).
	Keys     int `json:"keys"`
	Affected int `json:"affected"`
	// FirstFailNs is the invocation of the first failed or indeterminate write at or after the fault; zero when there was none (the fault was
	// not noticed by any client).
	FirstFailNs int64 `json:"first_fail_ns"`
	// M1FirstMs: from the last successful write completion before the first failure to the first successful write completion after it, over all keys
	// (the first moment the database accepts a write again). M1AllMs: until every affected key has accepted a write again. M1MedianMs and M1MaxMs are
	// over the affected keys, each from its own last success before its own first failure to its own first success after it.
	M1FirstMs  float64 `json:"m1_first_ms"`
	M1AllMs    float64 `json:"m1_all_ms"`
	M1MedianMs float64 `json:"m1_median_ms"`
	M1MaxMs    float64 `json:"m1_max_ms"`
	// FailedWrites and InfoWrites count the writes that failed or were indeterminate between the fault and M1All; OKWrites the successful ones in the
	// same window (the unavailable range is not the whole database on S4).
	FailedWrites int `json:"failed_writes"`
	InfoWrites   int `json:"info_writes"`
	OKWrites     int `json:"ok_writes_in_window"`
	// Unrecovered is the number of affected keys with no successful write after the failure by the end of the history (the run was too short).
	Unrecovered int `json:"unrecovered"`
}

// ComputeM1 reads the time to recover from the register history. Only writes count (a read that succeeds against a standby says nothing about
// writability). A history without a failed or indeterminate write at or after faultNs gives Affected 0.
func ComputeM1(h *History, faultNs int64) (M1Result, error) {
	res := M1Result{FaultNs: faultNs}
	type per struct {
		firstFail   int64
		lastOKBefor int64 // complete_ns of the last ok write completed before firstFail (faultNs when none)
		firstOKAft  int64
	}
	byKey := map[string][]Record{}
	for _, r := range h.Ops {
		if r.Rec == RecOp && r.Op == "write" {
			byKey[r.Key] = append(byKey[r.Key], r)
		}
	}
	if len(byKey) == 0 {
		return res, fmt.Errorf("m1: the history holds no write")
	}
	res.Keys = len(byKey)
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var m1s []float64
	var globalFirstFail int64
	var globalLastOKBefore int64
	globalFirstOKAfter := int64(-1)
	var allEnd int64
	windowEnd := int64(0)
	pers := map[string]per{}
	for _, k := range keys {
		ops := byKey[k]
		sort.Slice(ops, func(i, j int) bool { return ops[i].InvokeNs < ops[j].InvokeNs })
		p := per{lastOKBefor: -1, firstOKAft: -1}
		for _, o := range ops { // the first write at or after the fault that did not succeed
			if o.InvokeNs >= faultNs && o.Type != OK {
				p.firstFail = o.InvokeNs
				break
			}
		}
		for _, o := range ops {
			if o.Type != OK || p.firstFail == 0 {
				continue
			}
			if o.CompleteNs <= p.firstFail && o.CompleteNs > p.lastOKBefor {
				p.lastOKBefor = o.CompleteNs // the last success before the first failure
			}
			if o.InvokeNs >= p.firstFail && (p.firstOKAft < 0 || o.CompleteNs < p.firstOKAft) {
				p.firstOKAft = o.CompleteNs
			}
		}
		if p.lastOKBefor < 0 {
			p.lastOKBefor = faultNs
		}
		pers[k] = p
		if p.firstFail == 0 {
			continue
		}
		res.Affected++
		if globalFirstFail == 0 || p.firstFail < globalFirstFail {
			globalFirstFail = p.firstFail
		}
		if p.firstOKAft < 0 {
			res.Unrecovered++
			continue
		}
		m1s = append(m1s, float64(p.firstOKAft-p.lastOKBefor)/1e6)
		if p.firstOKAft > allEnd {
			allEnd = p.firstOKAft
		}
	}
	if res.Affected == 0 {
		return res, nil
	}
	res.FirstFailNs = globalFirstFail
	// the whole-database figure: the last success of ANY key completed before the first failure, the first success of any key after it
	for _, k := range keys {
		for _, o := range byKey[k] {
			if o.Type != OK {
				continue
			}
			if o.CompleteNs <= globalFirstFail && o.CompleteNs > globalLastOKBefore {
				globalLastOKBefore = o.CompleteNs
			}
			if o.CompleteNs > globalFirstFail && (globalFirstOKAfter < 0 || o.CompleteNs < globalFirstOKAfter) {
				globalFirstOKAfter = o.CompleteNs
			}
		}
	}
	if globalFirstOKAfter > 0 {
		res.M1FirstMs = float64(globalFirstOKAfter-globalLastOKBefore) / 1e6
	}
	if len(m1s) > 0 {
		sort.Float64s(m1s)
		res.M1MedianMs = m1s[len(m1s)/2]
		res.M1MaxMs = m1s[len(m1s)-1]
		windowEnd = allEnd
		res.M1AllMs = float64(allEnd-globalLastOKBefore) / 1e6
	}
	if windowEnd == 0 {
		windowEnd = h.lastNs()
	}
	for _, k := range keys {
		for _, o := range byKey[k] {
			if o.InvokeNs < globalFirstFail || o.InvokeNs > windowEnd {
				continue
			}
			switch o.Type {
			case OK:
				res.OKWrites++
			case Fail:
				res.FailedWrites++
			case Info:
				res.InfoWrites++
			}
		}
	}
	return res, nil
}

// lastNs is the latest completion in the history.
func (h *History) lastNs() int64 {
	var m int64
	for _, o := range h.Ops {
		if o.CompleteNs > m {
			m = o.CompleteNs
		}
	}
	return m
}
