// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package restoreledger is what a restore says about the ledger (design 16): which chains went back, how much each recorded after the point, and which
// acknowledgements are still open. It reads, never writes: the acknowledgement is the existing operation of the ledger (a person states what happened), and
// this package only lists it and names the link. The chains are read through the Source of the hooks, so the report is the same for every kind of restore.
package restoreledger

import (
	"context"
	"fmt"
	"sort"
)

// Chain is one ledger chain as a restore sees it: the one of a database in a shard group.
type Chain struct {
	Database string `json:"database"`
	GroupID  int    `json:"groupId"`
	// PublishedSize is the size of the log that the leader published for the chain (its mirrors and anchors hold it); ChainSize is the size of the chain in the
	// restored database. A chain that was never published has PublishedSize 0.
	PublishedSize int64 `json:"publishedSize"`
	ChainSize     int64 `json:"chainSize"`
	// Diverged is true when the publisher already found that the restored chain does not extend the published log and stopped signing it.
	Diverged bool `json:"diverged"`
}

// Source reads the chains that a restore concerns. A source that cannot be read is reported, never guessed.
type Source interface {
	Chains(ctx context.Context) ([]Chain, error)
}

// Entry is the line of the report for one chain.
type Entry struct {
	Database string `json:"database"`
	GroupID  int    `json:"groupId"`
	// Lost is what the published log holds beyond the restored chain (0 when the chain is as long as the log or longer). The unit is the size of the log (leaves).
	Lost     int64 `json:"lost"`
	Diverged bool  `json:"diverged"`
	// Acknowledge is the operation that closes the divergence, or empty when the chain needs none.
	Acknowledge string `json:"acknowledge,omitempty"`
}

// Report is the ledger part of the report of a restore.
type Report struct {
	Chains []Entry `json:"chains"`
	// Open lists, for the console and the CLI, the acknowledgements that are still open, one line per chain.
	Open []string `json:"open,omitempty"`
	// Unreadable is set when the chains could not be read; the restore went on and the administrator reads the ledger page.
	Unreadable string `json:"unreadable,omitempty"`
}

// Build makes the report from the chains. A chain needs an acknowledgement when the log that was published is longer than the restored chain (it lost entries) or
// when the publisher already stopped signing it; a chain that is as long as its log, or that was never published, needs none. The order is by database and group.
func Build(chains []Chain) Report {
	rep := Report{Chains: []Entry{}}
	sorted := append([]Chain(nil), chains...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Database != sorted[j].Database {
			return sorted[i].Database < sorted[j].Database
		}
		return sorted[i].GroupID < sorted[j].GroupID
	})
	for _, c := range sorted {
		e := Entry{Database: c.Database, GroupID: c.GroupID, Diverged: c.Diverged}
		if c.PublishedSize > c.ChainSize {
			e.Lost = c.PublishedSize - c.ChainSize
		}
		if e.Lost > 0 || c.Diverged {
			e.Acknowledge = fmt.Sprintf("POST /databases/%s/ledger/chains/%d/acknowledge", c.Database, c.GroupID)
			rep.Open = append(rep.Open, fmt.Sprintf("database %s, shard group %d: %d entries of the published log are not in the restored chain; acknowledge with %s (kingres_admin, confirm = the database name, and a reason)", c.Database, c.GroupID, e.Lost, e.Acknowledge))
		}
		rep.Chains = append(rep.Chains, e)
	}
	return rep
}

// Read asks the source and builds the report. An error from the source is kept in the report and returned nowhere: a restore that has gone past its point of no return
// must finish, and the acknowledgement is asked for anyway (the confirmation of the plan holds `acknowledgeLedger`).
func Read(ctx context.Context, s Source) Report {
	chains, err := s.Chains(ctx)
	if err != nil {
		return Report{Chains: []Entry{}, Unreadable: err.Error()}
	}
	return Build(chains)
}

// Lines turns a report into the lines for the notes of the restore report: the open acknowledgements, or the reason they are unknown.
func (r Report) Lines() []string {
	if r.Unreadable != "" {
		return []string{"The ledger chains could not be read after the restore (" + r.Unreadable + "): open the ledger page of every database that has a ledger and acknowledge each chain that it shows as diverged."}
	}
	return append([]string(nil), r.Open...)
}
