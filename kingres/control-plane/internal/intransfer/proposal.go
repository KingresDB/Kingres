// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package intransfer

import (
	"fmt"
	"sort"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

// The distribution assistant (design section 11): the cluster has no catalog to read the distribution from, so the report proposes a kind per table and the
// administrator confirms or changes it.
const (
	// DistributeAbove is the size above which a table with a usable primary key is proposed as distributed.
	DistributeAbove = int64(1) << 30
	// ReferenceAtMost is the size up to which a table that a distributed table points at is proposed as a reference table.
	ReferenceAtMost = int64(64) << 20
)

// The kinds of the table choices.
const (
	KindLocal       = "local"
	KindReference   = "reference"
	KindDistributed = "distributed"
)

// distColumn is the first column of the key whose type has an extended hash function ("" when there is none).
func distColumn(t SourceTableFacts) string {
	if !t.HasKey || t.Partitioned || t.Parent != "" {
		return ""
	}
	byName := map[string]SourceColumn{}
	for _, c := range t.Columns {
		byName[c.Name] = c
	}
	for _, k := range t.KeyColumns {
		if byName[k].Hashable {
			return k
		}
		// only the first column of the key counts (the distribution column of a table is one column and it is the first of the key by the proposal)
		return ""
	}
	return ""
}

// inKey says whether a column is one of the columns of the key of the table (the primary key, or the index of the replica identity).
func inKey(t SourceTableFacts, column string) bool {
	for _, k := range t.KeyColumns {
		if k == column {
			return true
		}
	}
	return false
}

// Propose returns one report per table of the source with the proposed kind and distribution. buckets, when positive, is the bucket count of the cluster and is
// shown in the proposal. The result is in the order of the facts (schema, name).
func Propose(f SourceFacts, buckets int) []livetransfer.InTableReport {
	dist := map[string]string{} // schema.name -> distribution column
	for _, t := range f.Tables {
		if t.SizeBytes > DistributeAbove && !t.Partitioned && t.Parent == "" {
			if c := distColumn(t); c != "" {
				dist[t.QName()] = c
			}
		}
	}
	// colocation: tables joined by a foreign key through their distribution columns share a group; the smallest name of the group is its anchor.
	parent := map[string]string{}
	var find func(string) string
	find = func(x string) string {
		if parent[x] == "" || parent[x] == x {
			return x
		}
		parent[x] = find(parent[x])
		return parent[x]
	}
	for n := range dist {
		parent[n] = n
	}
	reference := map[string]bool{}
	for _, k := range f.ForeignKeys {
		dc, ok := dist[k.Table]
		if !ok {
			continue
		}
		if rc, ok := dist[k.RefTable]; ok {
			// colocated only when the foreign key joins the two distribution columns
			if len(k.Columns) > 0 && k.Columns[0] == dc && len(k.RefColumns) > 0 && k.RefColumns[0] == rc {
				a, b := find(k.Table), find(k.RefTable)
				if a != b {
					if a < b {
						parent[b] = a
					} else {
						parent[a] = b
					}
				}
			}
			continue
		}
		reference[k.RefTable] = true
	}
	var out []livetransfer.InTableReport
	for _, t := range f.Tables {
		q := t.QName()
		r := livetransfer.InTableReport{Schema: t.Schema, Name: t.Name, SizeBytes: t.SizeBytes, HasKey: t.HasKey}
		if t.HasKey {
			r.KeyColumns = append([]string(nil), t.KeyColumns...)
		}
		prop := livetransfer.InTableChoice{Schema: t.Schema, Name: t.Name, Kind: KindLocal}
		switch c, isDist := dist[q]; {
		case isDist:
			prop.Kind = KindDistributed
			prop.Distribution = &livetransfer.InDistribution{Column: c, BucketCount: buckets}
			if anchor := find(q); anchor != q {
				prop.Distribution.ColocateWith = anchor
			}
		case reference[q] && t.SizeBytes <= ReferenceAtMost && !t.Partitioned && t.Parent == "":
			prop.Kind = KindReference
		}
		r.Kind = prop.Kind
		r.Proposal = &prop
		out = append(out, r)
	}
	return out
}

// ApplyChoices applies the choices of the request over the proposal. With no choices every table of the facts is kept as proposed (a partitioned parent is left out:
// its leaves are the tables of the stream). With choices, a table that is not listed is excluded (the request says one choice per table). A choice that names
// no table of the source, a kind that is not one of the three, a distributed table whose column is not a column of its key or cannot be hashed, or a colocation with
// a table that is not distributed is a problem; the problems are returned and the choice is not applied. It returns the reports and the selected tables (schema.name).
func ApplyChoices(f SourceFacts, prop []livetransfer.InTableReport, choices []livetransfer.InTableChoice) (reports []livetransfer.InTableReport, selected []string, problems []string) {
	reports = append([]livetransfer.InTableReport(nil), prop...)
	idx := map[string]int{}
	for i, r := range reports {
		idx[r.Schema+"."+r.Name] = i
	}
	if len(choices) == 0 {
		for i := range reports {
			if t, _ := f.Table(reports[i].Schema + "." + reports[i].Name); t.Partitioned {
				reports[i].State = "excluded"
				continue
			}
			selected = append(selected, reports[i].Schema+"."+reports[i].Name)
		}
		sort.Strings(selected)
		return
	}
	chosen := map[string]livetransfer.InTableChoice{}
	for _, c := range choices {
		q := c.Schema + "." + c.Name
		if _, ok := idx[q]; !ok {
			problems = append(problems, fmt.Sprintf("table_unknown: %s", q))
			continue
		}
		if _, dup := chosen[q]; dup {
			problems = append(problems, fmt.Sprintf("table_listed_twice: %s", q))
			continue
		}
		chosen[q] = c
	}
	for i := range reports {
		q := reports[i].Schema + "." + reports[i].Name
		c, ok := chosen[q]
		if !ok || c.Excluded {
			reports[i].State = "excluded"
			continue
		}
		if c.Kind == "" {
			c.Kind = reports[i].Kind
			if c.Distribution == nil {
				c.Distribution = reports[i].Proposal.Distribution
			}
		}
		t, _ := f.Table(q)
		switch c.Kind {
		case KindLocal, KindReference:
			c.Distribution = nil
		case KindDistributed:
			if c.Distribution == nil || c.Distribution.Column == "" {
				problems = append(problems, "distribution_column_missing: "+q)
				continue
			}
			var col *SourceColumn
			for j := range t.Columns {
				if t.Columns[j].Name == c.Distribution.Column {
					col = &t.Columns[j]
				}
			}
			switch {
			case col == nil:
				problems = append(problems, "distribution_column_unknown: "+q)
				continue
			case !col.Hashable:
				problems = append(problems, "distribution_column_not_hashable: "+q)
				continue
			case !t.HasKey:
				problems = append(problems, "distribution_needs_key: "+q)
				continue
			case !inKey(t, col.Name):
				// the cluster refuses a unique constraint that does not hold the distribution column (SQLSTATE 42P16, after the copy has started): the key of the table is the one the stream
				// finds rows by, and it is a unique index, so the column must be one of its columns
				problems = append(problems, "distribution_column_not_in_key: "+q)
				continue
			}
		default:
			problems = append(problems, "kind_unknown: "+q)
			continue
		}
		if c.Ledger != "" && c.Ledger != livetransfer.LedgerAppendOnly && c.Ledger != livetransfer.LedgerUpdatable {
			problems = append(problems, "ledger_mode_unknown: "+q)
			continue
		}
		reports[i].Kind = c.Kind
		cc := c
		reports[i].Proposal = &cc
		selected = append(selected, q)
	}
	// a colocation must name a table of the transfer that is distributed
	for _, q := range selected {
		r := reports[idx[q]]
		if r.Kind == KindDistributed && r.Proposal.Distribution.ColocateWith != "" {
			o, ok := idx[r.Proposal.Distribution.ColocateWith]
			if !ok || reports[o].Kind != KindDistributed || reports[o].State == "excluded" {
				problems = append(problems, "colocation_not_distributed: "+q)
			}
		}
	}
	sort.Strings(selected)
	return
}
