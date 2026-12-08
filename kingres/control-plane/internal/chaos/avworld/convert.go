// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package avworld is the cluster glue of the phase 17 chaos campaign (design
// section 22, item G1): the chaos.World and chaos.Live on the cluster of the
// phase 8 harness (internal/avharness over internal/clustertest), the nemeses
// of the catalogue on top of the faults of that harness, the real Store of
// the workloads, the register Dialer, and FromAvEvents, the one-way converter
// from a history of the phase 8 harness to the history that the checks C1 to
// C5 read. The package that runs a cluster is only imported by the test
// binary or the command that forms one; chaos itself stays free of it.
package avworld

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/avharness"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
)

// ObsNemesis is the observation kind of a start, stop or error line of the
// nemesis of an avharness history. No check reads it; it keeps the faults
// beside the operations in the converted file.
const ObsNemesis = "nemesis"

// NemesisObs is the payload of an ObsNemesis observation.
type NemesisObs struct {
	Name string `json:"name"`
	Note string `json:"note,omitempty"`
}

// ConvertOptions tune FromAvEvents.
type ConvertOptions struct {
	// Workload is the chaos workload the writes are converted to: chaos.WAppend
	// (the default), which makes C3 judge lost, phantom and duplicate writes
	// from the final read. A converted history is checked in a file of its own;
	// it is not merged with the history of a chaos run that also has H-append,
	// because both would be read as the same table.
	Workload string
}

// FromAvEvents converts the history of the phase 8 harness into operations
// and observations of the chaos checker. One way only: the details that only
// avcheck judges (which transaction a read saw, fractured and torn reads,
// retire atomicity) stay in the avharness file.
//
// The conversion:
//   - an invoke of a write and its completion on the same process is one
//     operation "insert" with the transaction value as its value and key; ok,
//     fail and info keep their meaning (info is never read as fail); an invoke
//     with no completion at the end, or a completion with no invoke, is an
//     info operation;
//   - a write that a later retire deleted (retire ok or info) is left out:
//     its rows are expected to be gone, which only avcheck judges;
//   - a read is an operation "read" of the workload with no value;
//   - the final read that completed ok becomes one append_final observation
//     with each transaction value present once, twice when one of its keys
//     was returned twice (a duplicate, C3); a final read that failed leaves
//     the observation out, so the checker reports the missing observation;
//   - nemesis lines become observations of kind "nemesis".
//
// Times: the operations keep the nanosecond time of the avharness recorder;
// observations carry the same instant in milliseconds.
func FromAvEvents(events []avharness.Event, opt ConvertOptions) (*chaos.History, error) {
	wl := opt.Workload
	if wl == "" {
		wl = chaos.WAppend
	}
	type open struct {
		inv avharness.Event
	}
	pending := map[int]open{}
	h := &chaos.History{}
	var last int64
	var retired = map[int64]bool{}
	type write struct {
		idx int // index into h.Ops
		tx  int64
	}
	var writes []write
	var final []avharness.Seen
	finalOK := false
	var finalAt int64

	emit := func(inv, done avharness.Event, typ chaos.OpType) {
		rec := chaos.Record{Rec: chaos.RecOp, Client: inv.Process, Workload: wl, InvokeNs: inv.TimeNS, CompleteNs: done.TimeNS, Type: typ}
		if done.Err != "" {
			rec.Error = done.Err
		}
		switch inv.F {
		case avharness.FWrite:
			rec.Op, rec.Value, rec.Key = "insert", inv.Tx, fmt.Sprint(inv.Tx)
			writes = append(writes, write{len(h.Ops), inv.Tx})
		case avharness.FRetire:
			if typ == chaos.OK || typ == chaos.Info {
				retired[inv.Tx] = true
			}
			return
		case avharness.FRead:
			rec.Op = "read"
		case avharness.FFinalRead:
			if typ == chaos.OK {
				final, finalOK, finalAt = done.Seen, true, done.TimeNS/1e6
			}
			return
		default:
			return
		}
		h.Ops = append(h.Ops, rec)
	}
	typeOf := func(t string) (chaos.OpType, bool) {
		switch t {
		case avharness.OK:
			return chaos.OK, true
		case avharness.Fail:
			return chaos.Fail, true
		case avharness.Info:
			return chaos.Info, true
		}
		return "", false
	}

	for i, e := range events {
		if e.TimeNS > last {
			last = e.TimeNS
		}
		switch e.Type {
		case avharness.Invoke:
			if old, ok := pending[e.Process]; ok {
				// the process invoked again without a completion: the first is unknown
				emit(old.inv, avharness.Event{TimeNS: e.TimeNS, Type: avharness.Info, F: old.inv.F, Err: "no completion before the next invocation"}, chaos.Info)
			}
			pending[e.Process] = open{e}
		case avharness.OK, avharness.Fail, avharness.Info:
			typ, _ := typeOf(e.Type)
			inv, ok := pending[e.Process]
			if !ok {
				// a completion with no invoke: unknown whether it happened, from its own instant
				e2 := e
				emit(avharness.Event{Process: e.Process, TimeNS: e.TimeNS, Type: avharness.Invoke, F: e.F, Tx: e.Tx}, e2, chaos.Info)
				continue
			}
			delete(pending, e.Process)
			if inv.inv.F == "" || (e.F != "" && e.F != inv.inv.F) {
				return nil, fmt.Errorf("avharness history event %d: completion of %q on a process that invoked %q", i, e.F, inv.inv.F)
			}
			done := e
			done.F = inv.inv.F
			emit(inv.inv, done, typ)
		case avharness.NemesisEvent:
			h.Obs = append(h.Obs, chaos.MakeObs(ObsNemesis, e.TimeNS/1e6, NemesisObs{Name: e.F, Note: e.Note}))
		default:
			return nil, fmt.Errorf("avharness history event %d: unknown type %q", i, e.Type)
		}
	}
	// the invocations that never completed, in process order so the output is stable
	var procs []int
	for p := range pending {
		procs = append(procs, p)
	}
	sort.Ints(procs)
	for _, p := range procs {
		inv := pending[p].inv
		emit(inv, avharness.Event{TimeNS: last, Type: avharness.Info, F: inv.F, Err: "no completion at the end of the history"}, chaos.Info)
	}

	// a write that a retire deleted is not expected in the final state
	if len(retired) > 0 {
		keep := h.Ops[:0]
		drop := map[int]bool{}
		for _, w := range writes {
			if retired[w.tx] {
				drop[w.idx] = true
			}
		}
		for i, op := range h.Ops {
			if !drop[i] {
				keep = append(keep, op)
			}
		}
		h.Ops = keep
	}
	if finalOK {
		var vals []int64
		for _, s := range final {
			if len(s.Keys) == 0 {
				continue
			}
			vals = append(vals, s.Tx)
			seen := map[int64]bool{}
			for _, k := range s.Keys {
				if seen[k] {
					vals = append(vals, s.Tx) // a key returned twice: the row is a duplicate
					break
				}
				seen[k] = true
			}
		}
		sort.Slice(vals, func(i, j int) bool { return vals[i] < vals[j] })
		h.Obs = append(h.Obs, chaos.MakeObs(chaos.ObsAppendFinal, finalAt, chaos.AppendFinalObs{Values: vals}))
	}
	// operations are in the order of their completion in the file; order them by invocation like the chaos recorder
	sort.SliceStable(h.Ops, func(i, j int) bool { return h.Ops[i].InvokeNs < h.Ops[j].InvokeNs })
	for i := range h.Ops {
		h.Ops[i].ID = i + 1
	}
	return h, nil
}

// MarshalHistory is chaos.WriteHistory into a byte slice (for fixtures).
func MarshalHistory(h *chaos.History) ([]byte, error) {
	var b []byte
	for _, r := range h.Ops {
		r.Rec = chaos.RecOp
		l, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		b = append(append(b, l...), '\n')
	}
	for _, r := range h.Obs {
		r.Rec = chaos.RecObs
		l, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		b = append(append(b, l...), '\n')
	}
	return b, nil
}
