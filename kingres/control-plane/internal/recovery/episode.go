// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package recovery

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ResolutionSeconds is the default interval of the leader's standby check, the resolution of every episode.
const ResolutionSeconds = 10

// OpenEpisode is the open episode of a group as the store holds it.
type OpenEpisode struct {
	ID      int64
	Min     int
	Last    int
	Request int
}

// Action is what one observation does to the episodes of a group.
type Action int

// The actions of EpisodeStep.
const (
	ActNone Action = iota
	ActOpen
	ActUpdate
	ActClose
)

// EpisodeStep decides what a check that found have standbys streaming of want requested does. A group that is whole closes an open
// episode; a group that is short opens one or, when one is open, lowers its minimum and records the last count. A check that saw the
// same thing as the last one only moves the time of the last sighting (ActUpdate with nothing else to change is cheap and keeps the
// last sighting honest).
func EpisodeStep(open *OpenEpisode, have, want int) Action {
	if want < 1 {
		// nothing is requested: there is nothing to be short of, and an open episode ends (it would otherwise stay open for ever)
		if open != nil {
			return ActClose
		}
		return ActNone
	}
	short := have < want
	switch {
	case open == nil && short:
		return ActOpen
	case open == nil:
		return ActNone
	case short:
		return ActUpdate
	default:
		return ActClose
	}
}

// Observe applies one check of group (have of want standbys streaming at now) to the table of episodes. It is called by the leader
// for a group whose primary answered; a group whose primary did not answer is not passed in and keeps its episode as it was.
func Observe(ctx context.Context, c *pgx.Conn, group int32, have, want int, now time.Time) error {
	tx, err := c.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var open *OpenEpisode
	var o OpenEpisode
	err = tx.QueryRow(ctx, `SELECT id, min_streaming, last_streaming, requested FROM kingres_cp.redundancy_episode WHERE group_id = $1 AND ended_at IS NULL FOR UPDATE`, group).
		Scan(&o.ID, &o.Min, &o.Last, &o.Request)
	switch {
	case err == nil:
		open = &o
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	switch EpisodeStep(open, have, want) {
	case ActOpen:
		if _, err := tx.Exec(ctx, `INSERT INTO kingres_cp.redundancy_episode (group_id, started_at, requested, min_streaming, last_streaming, last_seen_at)
			VALUES ($1, $2, $3, $4, $4, $2) ON CONFLICT DO NOTHING`, group, now, want, have); err != nil {
			return err
		}
	case ActUpdate:
		if _, err := tx.Exec(ctx, `UPDATE kingres_cp.redundancy_episode SET min_streaming = least(min_streaming, $2), last_streaming = $2, requested = $3, last_seen_at = $4 WHERE id = $1`,
			open.ID, have, want, now); err != nil {
			return err
		}
	case ActClose:
		reason := "whole"
		if want < 1 {
			reason = "notRequested"
		}
		// the group is seen whole after a gap longer than three checks (a leader change): the end is an upper bound
		if _, err := tx.Exec(ctx, `UPDATE kingres_cp.redundancy_episode SET ended_at = greatest($2, started_at), last_streaming = $3, end_reason = $4,
			end_uncertain = ($2 - last_seen_at) > make_interval(secs => $5), last_seen_at = $2 WHERE id = $1`, open.ID, now, have, reason, float64(3*ResolutionSeconds)); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// CloseGone ends the open episodes of groups that are not in keep (a group that left the cluster has no standbys to be short of), with the reason
// groupGone. keep must hold every group of the topology, also those whose primary did not answer.
func CloseGone(ctx context.Context, c *pgx.Conn, keep []int32, now time.Time) error {
	_, err := c.Exec(ctx, `UPDATE kingres_cp.redundancy_episode SET ended_at = greatest($2, started_at), end_reason = 'groupGone', end_uncertain = true, last_seen_at = $2
		WHERE ended_at IS NULL AND NOT (group_id = ANY($1::int[]))`, keep, now)
	return err
}

// GoneTracker closes an episode as groupGone only after its group was missing from the topology in two rounds in a row: a group that is briefly
// absent from one read of the catalogue (being added, or a catalogue mid-move) keeps its episode. The zero value is ready; it is used by one goroutine.
type GoneTracker struct{ prev map[int32]bool }

// Close is called once per round with the groups of the topology.
func (g *GoneTracker) Close(ctx context.Context, c *pgx.Conn, keep []int32, now time.Time) error {
	rows, err := c.Query(ctx, `SELECT DISTINCT group_id FROM kingres_cp.redundancy_episode WHERE ended_at IS NULL AND NOT (group_id = ANY($1::int[]))`, keep)
	if err != nil {
		return err
	}
	cur := map[int32]bool{}
	var confirmed []int32
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		cur[id] = true
		if g.prev[id] {
			confirmed = append(confirmed, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	g.prev = cur
	if len(confirmed) == 0 {
		return nil
	}
	_, err = c.Exec(ctx, `UPDATE kingres_cp.redundancy_episode SET ended_at = greatest($2, started_at), end_reason = 'groupGone', end_uncertain = true, last_seen_at = $2
		WHERE ended_at IS NULL AND group_id = ANY($1::int[])`, confirmed, now)
	return err
}
