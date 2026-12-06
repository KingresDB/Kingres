// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// OpType is how an operation completed (design 12.2). Info is never read as
// fail: the connection was lost or a timeout occurred after the statement or
// the commit was sent, so the operation may or may not have happened.
type OpType string

const (
	OK   OpType = "ok"
	Fail OpType = "fail"
	Info OpType = "info"
)

// Record kinds of the history file.
const (
	RecOp  = "op"
	RecObs = "obs"
)

// Workload names of the chaos workloads (design 12.8).
const (
	WAppend = "append" // H-append: unique values inserted, read back at the end
	WTwin   = "twin"   // H-twin: two rows in two groups per transaction
	WBank   = "bank"   // H-bank: transfers with a constant sum
	WSeq    = "seq"    // H-seq: values from a sequence
	WProbe  = "probe"  // H-probe: a write to each instance of each group
	WMono   = "mono"   // H-mono: increasing writes and reads of one key
	WLedger = "ledger" // H-ledger: rows of one group in a ledger table
)

// Observation kinds.
const (
	ObsTopology    = "topology"
	ObsQuiescent   = "quiescent_state"
	ObsQuiescence  = "quiescence"
	ObsPrepared    = "prepared"
	ObsAppendFinal = "append_final"
	ObsTwinFinal   = "twin_final"
	ObsBankFinal   = "bank_final"
	ObsProbeFinal  = "probe_final"
	ObsIncident    = "incident"
	ObsPlan        = "plan"
	ObsLedger      = "ledger"
	ObsBudget      = "budget"
)

// Record is one line of the history file. The history is the only input of the
// checker, so a history from a rig can be checked on a laptop and a failing
// one can be a test fixture.
type Record struct {
	Rec string `json:"rec"`

	// Operation fields.
	ID         int    `json:"id,omitempty"`
	Client     int    `json:"client,omitempty"`
	Workload   string `json:"workload,omitempty"`
	Op         string `json:"op,omitempty"`
	Key        string `json:"key,omitempty"`
	Value      int64  `json:"value,omitempty"`
	InvokeNs   int64  `json:"invoke_ns,omitempty"`
	CompleteNs int64  `json:"complete_ns,omitempty"`
	Type       OpType `json:"type,omitempty"`
	SQLState   string `json:"sqlstate,omitempty"`
	Error      string `json:"error,omitempty"`
	Host       string `json:"host,omitempty"`
	Group      int    `json:"group,omitempty"`

	// Observation fields.
	Kind string          `json:"kind,omitempty"`
	AtMs int64           `json:"at_ms,omitempty"`
	Data json.RawMessage `json:"data,omitempty"`
}

// History is a parsed history file.
type History struct {
	Ops []Record
	Obs []Record
}

// ReadHistory parses JSON lines. A line that does not parse, or a record of
// an unknown kind, is an error: a checker that skips what it does not
// understand would pass a broken history.
func ReadHistory(r io.Reader) (*History, error) {
	h := &History{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	n := 0
	for sc.Scan() {
		n++
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec Record
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&rec); err != nil {
			return nil, fmt.Errorf("history line %d: %w", n, err)
		}
		switch rec.Rec {
		case RecOp:
			switch rec.Type {
			case OK, Fail, Info:
			default:
				return nil, fmt.Errorf("history line %d: operation type %q", n, rec.Type)
			}
			if rec.CompleteNs < rec.InvokeNs {
				return nil, fmt.Errorf("history line %d: completion before invocation", n)
			}
			h.Ops = append(h.Ops, rec)
		case RecObs:
			if rec.Kind == "" {
				return nil, fmt.Errorf("history line %d: observation without a kind", n)
			}
			h.Obs = append(h.Obs, rec)
		default:
			return nil, fmt.Errorf("history line %d: record kind %q", n, rec.Rec)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return h, nil
}

// WriteHistory writes the history as JSON lines, operations first.
func WriteHistory(w io.Writer, h *History) error {
	enc := json.NewEncoder(w)
	for _, r := range h.Ops {
		r.Rec = RecOp
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	for _, r := range h.Obs {
		r.Rec = RecObs
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return nil
}

// obsOf returns the observations of a kind, in file order.
func (h *History) obsOf(kind string) []Record {
	var out []Record
	for _, o := range h.Obs {
		if o.Kind == kind {
			out = append(out, o)
		}
	}
	return out
}

func decode[T any](o Record) (T, error) {
	var v T
	if err := json.Unmarshal(o.Data, &v); err != nil {
		return v, fmt.Errorf("observation %q at %d ms: %w", o.Kind, o.AtMs, err)
	}
	return v, nil
}

// Budget returns the budget class that the run recorded (kind "budget").
func (h *History) Budget() (BudgetState, error) {
	for _, o := range h.obsOf(ObsBudget) {
		v, err := decode[BudgetState](o)
		return v, err
	}
	return BudgetState{}, nil
}

// MakeObs builds an observation record from a payload.
func MakeObs(kind string, atMs int64, payload any) Record {
	b, err := json.Marshal(payload)
	if err != nil {
		panic(err) // a payload of the checker's own types always marshals
	}
	return Record{Rec: RecObs, Kind: kind, AtMs: atMs, Data: b}
}

func joinInts(v []int64, max int) string {
	var s []string
	for i, x := range v {
		if i == max {
			s = append(s, "...")
			break
		}
		s = append(s, fmt.Sprint(x))
	}
	return strings.Join(s, ",")
}
