// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package membership

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
)

// EpochKeeper is this server's part of the epochs of the shard groups (ADR 0091).
type EpochKeeper interface {
	// Records is the highest record of every group that a majority of the members has.
	Records(ctx context.Context, members []string) ([]lease.GroupRecord, error)
	// Learn gives this server's grantor the records and the new set of the members.
	Learn(records []lease.GroupRecord, members []string) error
	// Told is the member list this server's grantor was last given.
	Told() []string
	// Forget removes everything this server recorded: it is no member any more.
	Forget() error
}

// handEpochs gives the records of the shard groups to every server of the new set of the members, before the set changes: a majority of
// the new set then has every record a majority of the old one had. A majority of the new set has to take them, and the server `joining`
// (empty: none) has to in any case. When the old set has no majority (a dead server is being removed from two) the records of the new set
// are used.
func (m *Manager) handEpochs(ctx context.Context, from, to []string, joining string) error {
	if m.Epochs == nil || len(to) == 0 {
		return nil
	}
	records, err := m.Epochs.Records(ctx, from)
	if err != nil {
		var nerr error
		if joining != "" {
			return fmt.Errorf("reading the epochs of the shard groups: %w", err)
		}
		if records, nerr = m.Epochs.Records(ctx, to); nerr != nil {
			return fmt.Errorf("reading the epochs of the shard groups: %w", errors.Join(err, nerr))
		}
		m.log().Warn("the epochs of the shard groups are read from the remaining servers only", "error", err)
	}
	req := lease.LearnRequest{Records: records, Members: to}
	learned := 0
	var failed []error
	for _, s := range to {
		var lerr error
		if s == m.Self {
			lerr = m.Epochs.Learn(records, to)
		} else {
			lerr = m.do(ctx, s, "POST", "/lease/learn", req, nil)
		}
		// A server before 0.6.0 has no such call. That is harmless while no group has a record.
		var ae *peerclient.APIError
		if errors.As(lerr, &ae) && ae.Status == 404 && len(records) == 0 {
			lerr = nil
		}
		if lerr == nil {
			learned++
			continue
		}
		if s == joining {
			return fmt.Errorf("the server %s did not take the epochs of the shard groups (a server before version 0.6.0 cannot join a cluster that has them): %w", s, lerr)
		}
		failed = append(failed, fmt.Errorf("%s: %w", s, lerr))
	}
	if learned < len(to)/2+1 {
		return fmt.Errorf("only %d of %d servers took the epochs of the shard groups: %w", learned, len(to), errors.Join(failed...))
	}
	return nil
}

// memberSets are the servers that count now (every one that is registered) and the ones that do after the change: with `add` or without `remove`.
func memberSets(rows []serverRow, add, remove string) (from, to []string) {
	for _, r := range rows {
		if r.Status != "pending" && r.ID != add {
			from = append(from, r.ID)
		}
	}
	slices.Sort(from)
	to = slices.Clone(from)
	if add != "" {
		to = append(to, add)
		slices.Sort(to)
	}
	return from, slices.DeleteFunc(to, func(s string) bool { return s == remove })
}

// changeEpochs is handEpochs for the server that is added or removed.
func (m *Manager) changeEpochs(ctx context.Context, add, remove string) error {
	if m.Epochs == nil {
		return nil
	}
	rows, err := m.epochRows(ctx)
	if err != nil {
		return err
	}
	from, to := memberSets(rows, add, remove)
	return m.handEpochs(ctx, from, to, add)
}

// forgetFailedAdd takes a server whose add failed out of the member list the grantor was given, before anything reads the catalog: with it
// still counted, a cluster of one has no majority and cannot read its catalog.
func (m *Manager) forgetFailedAdd(id string) {
	if m.Epochs == nil {
		return
	}
	told := m.Epochs.Told()
	if !slices.Contains(told, id) {
		return
	}
	if err := m.Epochs.Learn(nil, slices.DeleteFunc(slices.Clone(told), func(s string) bool { return s == id })); err != nil {
		m.log().Error("the failed server is still counted by the lease", "server", id, "error", err)
	}
}

// ReconcileEpochMembers corrects a member list that was left larger than a cluster of one by an add that did not finish.
func (m *Manager) ReconcileEpochMembers(ctx context.Context) error {
	if m.Epochs == nil || len(m.Epochs.Told()) < 2 {
		return nil
	}
	rows, err := m.epochRows(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(rows, func(r serverRow) bool { return r.Status == StatusPending }) {
		return nil
	}
	from, _ := memberSets(rows, "", "")
	if len(from) != 1 {
		return nil
	}
	return m.Epochs.Learn(nil, from)
}

// epochRows is listServers; a test gives the rows itself.
func (m *Manager) epochRows(ctx context.Context) ([]serverRow, error) {
	if m.serverRows != nil {
		return m.serverRows(ctx)
	}
	return m.listServers(ctx)
}
