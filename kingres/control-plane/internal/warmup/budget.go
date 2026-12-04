// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import "sort"

// The budget arithmetic of the design (section 13, "Arithmetic per instance" and "The refusal of a selection", rule 7). It is pure: the figures come
// from the inspect of the servers and the stored observations, never from a guess.

// InstanceFigures are the figures of one running instance.
type InstanceFigures struct {
	ServerID           string
	InstanceID         int
	Role               string
	SharedBuffersBytes int64 // what runs now, from pg_settings (setting x block size); a staged value is not used
	BudgetPercent      int   // the override of the server, else budget.budgetPercent
}

// BudgetBytes is floor(shared_buffers x budgetPercent / 100).
func (f InstanceFigures) BudgetBytes() int64 {
	return f.SharedBuffersBytes * int64(f.BudgetPercent) / 100
}

// Key identifies an instance.
type Key struct {
	ServerID   string
	InstanceID int
}

// BudgetRow is one line of the figures of a refusal or a preview: for every instance, not only the ones that fail.
type BudgetRow struct {
	ServerID           string `json:"serverId"`
	InstanceID         int    `json:"instanceId"`
	Role               string `json:"role"`
	SharedBuffersBytes int64  `json:"sharedBuffersBytes"`
	BudgetBytes        int64  `json:"budgetBytes"`
	DemandBytes        int64  `json:"demandBytes"`
	WithPolicyBytes    int64  `json:"withPolicyBytes"`
	OverByBytes        *int64 `json:"overByBytes"`
}

// Evaluate computes, for every instance, the demand of the other policies (`others`, by instance), the size the new or replaced policy would have
// there (`newSize`; `oldSize` is what a replaced policy had), and whether it fits. A row's OverByBytes is set when the demand with the policy is above
// the budget AND the change raises the demand: a replace that only changes the options and makes no bigger demand is not refused for an instance that is
// already over budget for other reasons (the refusal is about the change). The second result says whether any instance refuses. Rows are sorted by
// OverByBytes, the largest first, the instances that fit last (by server and instance).
func Evaluate(instances []InstanceFigures, others, oldSize, newSize map[Key]int64) ([]BudgetRow, bool) {
	rows := make([]BudgetRow, 0, len(instances))
	refused := false
	for _, f := range instances {
		k := Key{f.ServerID, f.InstanceID}
		demand := others[k] + oldSize[k] // D_i: every policy of the instance, the old version of this one included
		with := others[k] + newSize[k]   // D_i + size(new) - size(old)
		row := BudgetRow{ServerID: f.ServerID, InstanceID: f.InstanceID, Role: f.Role, SharedBuffersBytes: f.SharedBuffersBytes, BudgetBytes: f.BudgetBytes(),
			DemandBytes: demand, WithPolicyBytes: with}
		if with > row.BudgetBytes && with > demand {
			over := with - row.BudgetBytes
			row.OverByBytes = &over
			refused = true
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i].OverByBytes, rows[j].OverByBytes
		switch {
		case a != nil && b != nil:
			return *a > *b
		case a != nil:
			return true
		case b != nil:
			return false
		}
		if rows[i].ServerID != rows[j].ServerID {
			return rows[i].ServerID < rows[j].ServerID
		}
		return rows[i].InstanceID < rows[j].InstanceID
	})
	return rows, refused
}

// PolicySize is what one policy needs on one instance.
type PolicySize struct {
	PolicyID int64
	Priority int
	Bytes    int64
}

// Select walks the policies of one instance in the order of priority (descending, then id) and takes a policy when its size fits in what is left of
// the budget; a policy is in or out as a whole (M24), and a small policy behind a large one that does not fit is still taken. It returns the ids in
// budget and the ids that are over budget.
func Select(budget int64, ps []PolicySize) (in, over []int64) {
	sorted := append([]PolicySize(nil), ps...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Priority != sorted[j].Priority {
			return sorted[i].Priority > sorted[j].Priority
		}
		return sorted[i].PolicyID < sorted[j].PolicyID
	})
	var taken int64
	for _, p := range sorted {
		if p.Bytes <= budget-taken {
			taken += p.Bytes
			in = append(in, p.PolicyID)
		} else {
			over = append(over, p.PolicyID)
		}
	}
	return in, over
}
