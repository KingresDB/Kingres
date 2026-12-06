// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"fmt"
	"sort"
)

// Violation is one finding of the checker. Check is C1 to C5 or "HM" for the
// stale-read check of H-mono. A violation names the kind, so a control history
// with one injected defect can be checked to produce exactly that kind.
type Violation struct {
	Check  string `json:"check"`
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

// Result is the outcome of a check.
type Result struct {
	Violations []Violation `json:"violations"`
	// Suspects are reported but are not violations (a split brain that is not
	// proven by a missing acknowledged probe row).
	Suspects []string `json:"suspects,omitempty"`
	// Info lists what is informational (an incident with no anomaly,
	// duplicates across groups).
	Info []string `json:"info,omitempty"`
	// Budget is the class the run was judged by.
	Budget BudgetState `json:"budget"`
	// Coverage says what the check looked at, so that a check that did not
	// run is visible in the verdict and not read as a pass.
	Coverage Coverage `json:"coverage"`
}

// Coverage lists the checks that ran and what they were given.
type Coverage struct {
	Ops           int            `json:"ops"`
	Observations  int            `json:"observations"`
	OpsByWorkload map[string]int `json:"ops_by_workload"`
	Checks        []string       `json:"checks_run"`
	NotRun        []string       `json:"checks_not_run"`
}

// Kinds returns the sorted distinct violation kinds.
func (r *Result) Kinds() []string {
	set := map[string]bool{}
	for _, v := range r.Violations {
		set[v.Check+"/"+v.Kind] = true
	}
	var out []string
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Config holds what the checker needs beyond the history.
type Config struct {
	// ClockErrorNs is the maximum clock error of the rig, which widens the
	// windows of the probe check (printed with the window width).
	ClockErrorNs int64
	// Budget is the live class of the run. When nil the history's own
	// "budget" observation is used; none means within budget.
	Budget *BudgetState
	// Linearizable adds the per-key linearizability check of H-mono (step 14).
	Linearizable bool
	// LinearizeBudget bounds the search states per key (0: DefaultLinearizeBudget).
	LinearizeBudget int
}

// Payloads of the observations.
type (
	// TopologyObs: the claims of primaries at one instant.
	TopologyObs struct {
		Groups []struct {
			Group  int   `json:"group"`
			Term   int64 `json:"term"`
			Claims []struct {
				Server     string `json:"server"`
				LeaseValid bool   `json:"lease_valid"`
			} `json:"claims"`
		} `json:"groups"`
	}
	// QuiescentObs: the state of one instance after the final heal.
	QuiescentObs struct {
		Instance      string `json:"instance"`
		Term          int64  `json:"term"`
		MapVersion    int64  `json:"map_version"`
		PlacementHash string `json:"placement_hash"`
	}
	QuiescenceObs struct {
		Reached bool `json:"reached"`
	}
	PreparedObs struct {
		Instance string `json:"instance"`
		Count    int    `json:"count"`
	}
	AppendFinalObs struct {
		Values []int64 `json:"values"`
	}
	// TwinFinalObs maps a transaction key to how many of its two rows exist.
	TwinFinalObs struct {
		Rows map[string]int `json:"rows"`
	}
	BankFinalObs struct {
		Sum     int64 `json:"sum"`
		Initial int64 `json:"initial"`
	}
	ProbeFinalObs struct {
		Present []int64 `json:"present"`
	}
	IncidentObs struct {
		Kind string `json:"kind"`
	}
	// PlanObs is what the failover's dry run announced: the most acknowledged
	// writes it said could be lost, and the unreplicated sequence tail.
	PlanObs struct {
		AnnouncedBound int `json:"announced_bound"`
		SeqTail        int `json:"seq_tail"`
	}
	LedgerObs struct {
		Group        int  `json:"group"`
		VerifyOK     bool `json:"verify_ok"`
		ChainLen     int  `json:"chain_len"`
		ExportedLen  int  `json:"exported_len"`
		Alert        bool `json:"alert"` // ledgerChainDiverged was raised
		AckedMissing int  `json:"acked_missing"`
	}
)

// Incident kinds that account for a bank anomaly in a beyond-budget run (F6).
var accountingIncidents = map[string]bool{
	"prepared_rolled_back_after_failover":    true,
	"participant_lost_committed_transaction": true,
}

// Check runs C1 to C5 and the stale-read check on a history.
func Check(h *History, cfg Config) (*Result, error) {
	res := &Result{}
	if cfg.Budget != nil {
		res.Budget = *cfg.Budget
	} else {
		b, err := h.Budget()
		if err != nil {
			return nil, err
		}
		res.Budget = b
	}
	plan := PlanObs{}
	for _, o := range h.obsOf(ObsPlan) {
		p, err := decode[PlanObs](o)
		if err != nil {
			return nil, err
		}
		plan = p
	}
	checkCoverage(h, cfg, res)
	steps := []func(*History, Config, *Result, PlanObs) error{checkC1, checkC2, checkC3, checkMono, checkLinear, checkC4, checkC5}
	for _, s := range steps {
		if err := s(h, cfg, res, plan); err != nil {
			return nil, err
		}
	}
	return res, nil
}

func (r *Result) violate(check, kind, format string, a ...any) {
	r.Violations = append(r.Violations, Violation{Check: check, Kind: kind, Detail: fmt.Sprintf(format, a...)})
}

func (h *History) opsOf(workload string) []Record {
	var out []Record
	for _, o := range h.Ops {
		if o.Workload == workload {
			out = append(out, o)
		}
	}
	return out
}

// ---- C1 ----

func checkC1(h *History, cfg Config, res *Result, _ PlanObs) error {
	// Probe monitor: suspects, then proof.
	probes := h.opsOf(WProbe)
	var okProbes []Record
	for _, p := range probes {
		if p.Type == OK && p.Op == "write" {
			okProbes = append(okProbes, p)
		}
	}
	suspect := false
	for i := range okProbes {
		for j := i + 1; j < len(okProbes); j++ {
			a, b := okProbes[i], okProbes[j]
			if a.Group != b.Group || a.Host == b.Host {
				continue
			}
			if a.InvokeNs-cfg.ClockErrorNs <= b.CompleteNs+cfg.ClockErrorNs && b.InvokeNs-cfg.ClockErrorNs <= a.CompleteNs+cfg.ClockErrorNs {
				suspect = true
				res.Suspects = append(res.Suspects, fmt.Sprintf("split_brain_suspected: group %d, hosts %s and %s completed probe writes %d and %d with overlapping windows (clock error %d ns)", a.Group, a.Host, b.Host, a.ID, b.ID, cfg.ClockErrorNs))
			}
		}
	}
	for _, o := range h.obsOf(ObsProbeFinal) {
		pf, err := decode[ProbeFinalObs](o)
		if err != nil {
			return err
		}
		present := map[int64]bool{}
		for _, v := range pf.Present {
			present[v] = true
		}
		var missing []int64
		for _, p := range okProbes {
			if !present[p.Value] {
				missing = append(missing, p.Value)
			}
		}
		if len(missing) > 0 {
			res.violate("C1", "split_brain", "acknowledged probe writes %s are missing on the surviving primary: a second timeline accepted them (suspect: %v)", joinInts(missing, 5), suspect)
		}
	}
	// Topology monitor.
	lastTerm := map[int]int64{}
	for _, o := range h.obsOf(ObsTopology) {
		t, err := decode[TopologyObs](o)
		if err != nil {
			return err
		}
		for _, g := range t.Groups {
			valid := 0
			for _, c := range g.Claims {
				if c.LeaseValid {
					valid++
				}
			}
			if valid > 1 {
				res.violate("C1", "two_primaries", "group %d had %d servers claiming primary with a valid lease at %d ms", g.Group, valid, o.AtMs)
			}
			if prev, ok := lastTerm[g.Group]; ok && g.Term < prev {
				res.violate("C1", "term_went_back", "group %d catalog term went from %d to %d at %d ms", g.Group, prev, g.Term, o.AtMs)
			}
			if g.Term > lastTerm[g.Group] {
				lastTerm[g.Group] = g.Term
			}
		}
	}
	qs := h.obsOf(ObsQuiescent)
	for i := 1; i < len(qs); i++ {
		a, err := decode[QuiescentObs](qs[0])
		if err != nil {
			return err
		}
		b, err := decode[QuiescentObs](qs[i])
		if err != nil {
			return err
		}
		if a.Term != b.Term || a.MapVersion != b.MapVersion || a.PlacementHash != b.PlacementHash {
			res.violate("C1", "state_differs", "after quiescence %s and %s differ in term, map version or bucket placement", a.Instance, b.Instance)
		}
	}
	return nil
}

// ---- C2 ----

func checkC2(h *History, cfg Config, res *Result, _ PlanObs) error {
	for _, o := range h.obsOf(ObsQuiescence) {
		q, err := decode[QuiescenceObs](o)
		if err != nil {
			return err
		}
		if !q.Reached {
			res.violate("C2", "no_quiescence", "no quiescence was reached within the bounded wait")
		}
	}
	for _, o := range h.obsOf(ObsPrepared) {
		p, err := decode[PreparedObs](o)
		if err != nil {
			return err
		}
		if p.Count != 0 {
			res.violate("C2", "prepared_left", "%s holds %d prepared transactions at quiescence", p.Instance, p.Count)
		}
	}
	// H-twin.
	for _, o := range h.obsOf(ObsTwinFinal) {
		tf, err := decode[TwinFinalObs](o)
		if err != nil {
			return err
		}
		for _, op := range h.opsOf(WTwin) {
			rows := tf.Rows[op.Key]
			switch {
			case rows == 1:
				res.violate("C2", "half_committed", "transaction %s has exactly one of its two rows (completed %s)", op.Key, op.Type)
			case op.Type == OK && rows != 2:
				res.violate("C2", "acked_twin_missing", "acknowledged transaction %s has %d rows", op.Key, rows)
			case op.Type == Fail && rows != 0:
				res.violate("C2", "failed_twin_present", "failed transaction %s has %d rows", op.Key, rows)
			}
		}
	}
	// H-bank.
	incidents := 0
	for _, o := range h.obsOf(ObsIncident) {
		in, err := decode[IncidentObs](o)
		if err != nil {
			return err
		}
		if accountingIncidents[in.Kind] {
			incidents++
		}
	}
	for _, o := range h.obsOf(ObsBankFinal) {
		bf, err := decode[BankFinalObs](o)
		if err != nil {
			return err
		}
		switch {
		case bf.Sum != bf.Initial && !res.Budget.Beyond:
			res.violate("C2", "bank_sum_off", "sum is %d, initial %d, within budget: no incident excuses it", bf.Sum, bf.Initial)
		case bf.Sum != bf.Initial && incidents == 0:
			res.violate("C2", "bank_sum_off", "sum is %d, initial %d, beyond budget but no kingres.dtx_incident accounts for it (silent loss)", bf.Sum, bf.Initial)
		case bf.Sum != bf.Initial:
			res.Info = append(res.Info, fmt.Sprintf("bank sum differs by %d and %d incidents account for it", bf.Sum-bf.Initial, incidents))
		case incidents > 0:
			res.Info = append(res.Info, fmt.Sprintf("%d incidents with no anomaly in the sum", incidents))
		}
	}
	return nil
}

// ---- C3 ----

func checkC3(h *History, cfg Config, res *Result, plan PlanObs) error {
	for _, o := range h.obsOf(ObsAppendFinal) {
		af, err := decode[AppendFinalObs](o)
		if err != nil {
			return err
		}
		count := map[int64]int{}
		for _, v := range af.Values {
			count[v]++
		}
		var dups []int64
		for v, n := range count {
			if n > 1 {
				dups = append(dups, v)
			}
		}
		sort.Slice(dups, func(i, j int) bool { return dups[i] < dups[j] })
		if len(dups) > 0 {
			res.violate("C3", "duplicate", "values present more than once: %s", joinInts(dups, 5))
		}
		var lost []Record
		var phantoms []int64
		for _, op := range h.opsOf(WAppend) {
			if op.Op != "insert" {
				continue
			}
			switch {
			case op.Type == OK && count[op.Value] == 0:
				lost = append(lost, op)
			case op.Type == Fail && count[op.Value] > 0:
				phantoms = append(phantoms, op.Value)
			}
		}
		sort.Slice(phantoms, func(i, j int) bool { return phantoms[i] < phantoms[j] })
		if len(phantoms) > 0 {
			res.violate("C3", "phantom", "failed inserts present in the final state: %s", joinInts(phantoms, 5))
		}
		var unexcused []int64
		for _, op := range lost {
			if !res.Budget.LossExcused(op.CompleteNs/1e6, len(lost), plan.AnnouncedBound) {
				unexcused = append(unexcused, op.Value)
			}
		}
		if len(unexcused) > 0 {
			kind := "lost_write"
			if res.Budget.Beyond && len(lost) > plan.AnnouncedBound {
				kind = "loss_above_announced_bound"
			}
			res.violate("C3", kind, "%d acknowledged writes are missing (%s); beyond budget %v at event %d; announced bound %d", len(unexcused), joinInts(unexcused, 5), res.Budget.Beyond, res.Budget.AtEvent, plan.AnnouncedBound)
		} else if len(lost) > 0 {
			res.Info = append(res.Info, fmt.Sprintf("%d acknowledged writes lost after event %d, within the announced bound %d", len(lost), res.Budget.AtEvent, plan.AnnouncedBound))
		}
	}
	return nil
}

// checkMono is the stale-read check of H-mono: a read that began after a
// write of the same key completed ok must not return a smaller value. Writers
// of a key write increasing values.
func checkMono(h *History, cfg Config, res *Result, _ PlanObs) error {
	// Per key: the acknowledged writes sorted by completion with the running
	// maximum, so each read is one binary search (a soak history holds
	// millions of operations; the pairwise form was quadratic).
	type wr struct {
		complete, value int64
		id              int
		max             int64
		maxID           int
	}
	ops := h.opsOf(WMono)
	writes := map[string][]wr{}
	for _, w := range ops {
		if w.Op == "write" && w.Type == OK {
			writes[w.Key] = append(writes[w.Key], wr{complete: w.CompleteNs, value: w.Value, id: w.ID})
		}
	}
	for _, ws := range writes {
		sort.Slice(ws, func(i, j int) bool { return ws[i].complete < ws[j].complete })
		for i := range ws {
			ws[i].max, ws[i].maxID = ws[i].value, ws[i].id
			if i > 0 && ws[i-1].max >= ws[i].max {
				ws[i].max, ws[i].maxID = ws[i-1].max, ws[i-1].maxID
			}
		}
	}
	for _, r := range ops {
		if r.Op != "read" || r.Type != OK {
			continue
		}
		ws := writes[r.Key]
		// the writes that completed before the read began
		n := sort.Search(len(ws), func(i int) bool { return ws[i].complete >= r.InvokeNs })
		if n > 0 && r.Value < ws[n-1].max {
			res.violate("HM", "stale_read", "read %d of key %s returned %d after write %d of %d completed", r.ID, r.Key, r.Value, ws[n-1].maxID, ws[n-1].max)
		}
	}
	return nil
}

// ---- C4 ----

func checkC4(h *History, cfg Config, res *Result, _ PlanObs) error {
	for _, o := range h.obsOf(ObsLedger) {
		l, err := decode[LedgerObs](o)
		if err != nil {
			return err
		}
		if !l.VerifyOK {
			res.violate("C4", "chain_does_not_verify", "group %d: the chain does not verify", l.Group)
		}
		if l.ChainLen < l.ExportedLen {
			if l.Alert {
				res.Info = append(res.Info, fmt.Sprintf("group %d: chain of %d is shorter than the exported %d and ledgerChainDiverged was raised", l.Group, l.ChainLen, l.ExportedLen))
			} else {
				res.violate("C4", "chain_shorter_without_alert", "group %d: chain of %d is shorter than the digest exported earlier (%d) and no alert was raised", l.Group, l.ChainLen, l.ExportedLen)
			}
		}
		if l.AckedMissing > 0 {
			res.violate("C4", "acked_ledger_row_missing", "group %d: %d acknowledged ledger rows are missing from the chain", l.Group, l.AckedMissing)
		}
	}
	return nil
}

// ---- C5 ----

func checkC5(h *History, cfg Config, res *Result, plan PlanObs) error {
	type key struct {
		group int
		value int64
	}
	seen := map[key]int{}
	byValue := map[int64]map[int]bool{}
	dupInGroup := 0
	for _, op := range h.opsOf(WSeq) {
		if op.Op != "nextval" || op.Type != OK {
			continue
		}
		k := key{op.Group, op.Value}
		seen[k]++
		if seen[k] == 2 {
			dupInGroup++
		}
		if byValue[op.Value] == nil {
			byValue[op.Value] = map[int]bool{}
		}
		byValue[op.Value][op.Group] = true
	}
	switch {
	case dupInGroup > 0 && !res.Budget.Beyond:
		res.violate("C5", "seq_duplicate", "%d sequence values were handed out twice within one group, within budget", dupInGroup)
	case dupInGroup > plan.SeqTail && res.Budget.Beyond:
		res.violate("C5", "seq_duplicate", "%d repeated values exceed the tail announced by the failover plan (%d)", dupInGroup, plan.SeqTail)
	case dupInGroup > 0:
		res.Info = append(res.Info, fmt.Sprintf("%d repeated sequence values, within the announced tail %d", dupInGroup, plan.SeqTail))
	}
	cross := 0
	for _, gs := range byValue {
		if len(gs) > 1 {
			cross++
		}
	}
	if cross > 0 {
		res.Info = append(res.Info, fmt.Sprintf("%d values were handed out by more than one group (node-local sequences: documented, not a violation)", cross))
	}
	return nil
}

// finalOf names the observation that the end of a workload must have written:
// a driver that died before it wrote it must not pass (design 13).
var finalOf = map[string]string{
	WAppend: ObsAppendFinal,
	WTwin:   ObsTwinFinal,
	WBank:   ObsBankFinal,
	WProbe:  ObsProbeFinal,
	WLedger: ObsLedger,
}

// checkCoverage refuses an empty history and a history in which a workload has
// operations but not its final observation (or the quiescence observation
// that C2 needs), and records what the checker looked at.
func checkCoverage(h *History, cfg Config, res *Result) {
	cov := &res.Coverage
	cov.Ops, cov.Observations = len(h.Ops), len(h.Obs)
	cov.OpsByWorkload = map[string]int{}
	for _, o := range h.Ops {
		cov.OpsByWorkload[o.Workload]++
	}
	if len(h.Ops) == 0 {
		res.violate("INPUT", "empty_history", "the history has no operations: nothing was checked")
	}
	have := map[string]bool{}
	for _, o := range h.Obs {
		have[o.Kind] = true
	}
	var wl []string
	for w := range cov.OpsByWorkload {
		wl = append(wl, w)
	}
	sort.Strings(wl)
	for _, w := range wl {
		if k, ok := finalOf[w]; ok && !have[k] {
			res.violate("INPUT", "missing_observation", "workload %s has %d operations but the history has no %q observation (the driver may have died before the end)", w, cov.OpsByWorkload[w], k)
		}
	}
	for _, w := range []string{WAppend, WTwin, WBank} {
		if cov.OpsByWorkload[w] > 0 && !have[ObsQuiescence] {
			res.violate("INPUT", "missing_observation", "workload %s has operations but the history has no %q observation", w, ObsQuiescence)
			break
		}
	}
	cov.Checks = []string{"C1", "C2", "C3", "HM", "C4", "C5"}
	if cfg.Linearizable {
		cov.Checks = append(cov.Checks, "HL")
	} else {
		cov.NotRun = append(cov.NotRun, "HL (per-key linearizability: not requested, use -linearizable)")
	}
	if cov.OpsByWorkload[WMono] == 0 {
		cov.NotRun = append(cov.NotRun, "HM (no H-mono operations in the history)")
	}
}
