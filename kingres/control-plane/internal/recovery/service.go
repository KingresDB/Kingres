// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// Conns opens a connection to the system database.
type Conns interface {
	ServiceConn(ctx context.Context, database string) (*pgx.Conn, error)
}

// Service answers the recovery reports from the leader's system database.
type Service struct {
	Conns Conns
	// Now is the clock (tests set it).
	Now func() time.Time
	// IsLeader says whether this server is the manager leader; the metrics are written by the leader only (a follower's copy of the records may lag).
	// nil: always.
	IsLeader func(ctx context.Context) bool
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) sys(ctx context.Context, f func(c *pgx.Conn) error) error {
	c, err := s.Conns.ServiceConn(ctx, sysdb.Database)
	if err != nil {
		return problem.New(problem.ServiceUnavailable, "The recovery records cannot be read now.").WithRetryAfter(5)
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	return f(c)
}

func validText(s string, max int) bool {
	return len(s) <= max && !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) })
}

func unprocessable(detail, field, msg string) *problem.Problem {
	p := problem.New(problem.Unprocessable, detail)
	p.Errors = []problem.FieldError{{Field: field, Message: msg, Code: "unprocessable"}}
	return p
}

// Validate checks an observation request and returns the problem for the first fault. The shape is validation_failed (400); a request that is well
// formed but cannot mean anything (a subject id that is not canonical, a read or write without a result or without a group) is 422.
func (r ObservationRequest) Validate(now time.Time) error {
	var errs []problem.FieldError
	bad := func(field, msg string) {
		errs = append(errs, problem.FieldError{Field: field, Message: msg, Code: "invalid"})
	}
	switch r.SubjectType {
	case SubjectFailover, SubjectRestore:
	default:
		bad("subjectType", "must be failoverReport or restore")
	}
	id, err := strconv.ParseInt(r.SubjectID, 10, 64)
	if err != nil {
		bad("subjectId", "must be the number of a failover report or of a restore")
	} else if id < 1 || strconv.FormatInt(id, 10) != r.SubjectID {
		return unprocessable("The subject id is not canonical.", "subjectId", "must be written as the plain decimal number, without sign or leading zeros")
	}
	switch r.Kind {
	case KindClientRead, KindClientWrite, KindDataCheck, KindApplicationCheck, KindLastConfirmedTransaction:
	default:
		bad("kind", "must be clientRead, clientWrite, dataCheck, applicationCheck or lastConfirmedTransaction")
	}
	if r.Result != nil && *r.Result != ResultPass && *r.Result != ResultFail {
		bad("result", "must be pass or fail")
	}
	if (r.Kind == KindDataCheck || r.Kind == KindApplicationCheck) && r.Result == nil {
		bad("result", "a data check and an application check need a result")
	}
	if r.Kind == KindLastConfirmedTransaction && r.Result != nil {
		bad("result", "the last confirmed transaction has no result")
	}
	if r.ShardGroupID != nil && (r.SubjectType != SubjectFailover || *r.ShardGroupID < 0) {
		bad("shardGroupId", "only for a failover report, and not negative")
	}
	if r.ObservedAt.IsZero() || r.ObservedAt.After(now.Add(MaxFuture)) {
		bad("observedAt", "is required and cannot lie more than five minutes in the future")
	}
	if !validText(r.Name, 100) {
		bad("name", "must be at most 100 characters without control characters")
	}
	if !validText(r.Detail, 500) {
		bad("detail", "must be at most 500 characters without control characters")
	}
	if len(errs) > 0 {
		return problem.Validation("The observation is not valid.", errs...)
	}
	if (r.Kind == KindClientRead || r.Kind == KindClientWrite) && r.Result == nil {
		return unprocessable("A client read or write needs a result.", "result", "pass or fail: a read or write that was only tried is not a success")
	}
	if (r.Kind == KindClientRead || r.Kind == KindClientWrite) && r.SubjectType == SubjectFailover && r.ShardGroupID == nil {
		return unprocessable("A client read or write of a failover names its group.", "shardGroupId", "the group whose data the client read or wrote")
	}
	return nil
}

const obsCols = `id, subject_type, subject_id, group_id, kind, name, result, observed_at, detail, recorded_by, recorded_at`

func scanObs(r pgx.Row) (Observation, error) {
	var o Observation
	err := r.Scan(&o.ID, &o.SubjectType, &o.SubjectID, &o.ShardGroupID, &o.Kind, &o.Name, &o.Result, &o.ObservedAt, &o.Detail, &o.RecordedBy, &o.RecordedAt)
	o.Source = "external"
	return o, err
}

// Record adds an observation. The subject must exist and may hold MaxObservationsPerSubject; the count and the insert are made under a lock of the
// subject, so two requests cannot both take the last place. An observation that cannot mean anything is refused (422): a client read or write before
// the failover started, a check of a restore that has not completed, or a check made before the restore finished.
func (s *Service) Record(ctx context.Context, actor string, req ObservationRequest) (Observation, error) {
	if err := req.Validate(s.now()); err != nil {
		return Observation{}, err
	}
	var out Observation
	err := s.sys(ctx, func(c *pgx.Conn) error {
		id, _ := strconv.ParseInt(req.SubjectID, 10, 64)
		tx, err := c.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 118))`, req.SubjectType+":"+req.SubjectID); err != nil {
			return err
		}
		if req.SubjectType == SubjectFailover {
			var started time.Time
			err = tx.QueryRow(ctx, `SELECT started_at FROM kingres_cp.failover_run WHERE task_id = $1`, id).Scan(&started)
			if errors.Is(err, pgx.ErrNoRows) {
				return problem.New(problem.NotFound, "No failover report "+req.SubjectID+".")
			}
			if err != nil {
				return err
			}
			if req.ShardGroupID != nil {
				var in bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.failover_group WHERE task_id = $1 AND group_id = $2)`, id, *req.ShardGroupID).Scan(&in); err != nil {
					return err
				}
				if !in {
					return problem.Validation("The observation is not valid.", problem.FieldError{Field: "shardGroupId", Message: "the failover report has no such group", Code: "unknown_value"})
				}
			}
			if (req.Kind == KindClientRead || req.Kind == KindClientWrite) && req.ObservedAt.Add(WindowTolerance).Before(started) {
				return unprocessable("The observation is before the failover started.", "observedAt", "a client read or write before the failover started says nothing about the recovery")
			}
		} else {
			var state string
			var finished *time.Time
			err = tx.QueryRow(ctx, `SELECT state, finished_at FROM kingres_cp.backup_restore WHERE id = $1`, id).Scan(&state, &finished)
			if errors.Is(err, pgx.ErrNoRows) {
				return problem.New(problem.NotFound, "No restore "+req.SubjectID+".")
			}
			if err != nil {
				return err
			}
			if req.Kind == KindDataCheck || req.Kind == KindApplicationCheck {
				if state != "completed" || finished == nil {
					return unprocessable("The restore has not completed.", "subjectId", "a check of the restored copy is recorded after the restore completed")
				}
				if req.ObservedAt.Add(WindowTolerance).Before(*finished) {
					return unprocessable("The check is before the restore finished.", "observedAt", "a check made before the restore finished says nothing about the restored copy")
				}
			}
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.recovery_observation WHERE subject_type = $1 AND subject_id = $2`, req.SubjectType, req.SubjectID).Scan(&n); err != nil {
			return err
		}
		if n >= MaxObservationsPerSubject {
			return problem.New(problem.ValidationFailed, fmt.Sprintf("A report takes at most %d observations.", MaxObservationsPerSubject))
		}
		out, err = scanObs(tx.QueryRow(ctx, `INSERT INTO kingres_cp.recovery_observation (subject_type, subject_id, group_id, kind, name, result, observed_at, detail, recorded_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING `+obsCols, req.SubjectType, req.SubjectID, req.ShardGroupID, req.Kind, req.Name, req.Result, req.ObservedAt, req.Detail, actor))
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	return out, err
}

func (s *Service) observations(ctx context.Context, c *pgx.Conn, subject, id string) ([]Observation, error) {
	rows, err := c.Query(ctx, `SELECT `+obsCols+` FROM kingres_cp.recovery_observation WHERE subject_type = $1 AND subject_id = $2 ORDER BY id`, subject, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Observation{}
	for rows.Next() {
		o, err := scanObs(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

const episodeCols = `id, group_id, started_at, ended_at, requested, min_streaming, last_streaming, last_seen_at, end_reason, end_uncertain`

func scanEpisode(r pgx.Row) (Episode, error) {
	var e Episode
	if err := r.Scan(&e.ID, &e.ShardGroupID, &e.StartedAt, &e.EndedAt, &e.Requested, &e.MinStreaming, &e.LastStreaming, &e.LastSeenAt, &e.EndReason, &e.EndUncertain); err != nil {
		return e, err
	}
	e.Open = e.EndedAt == nil
	end := e.LastSeenAt
	if e.EndedAt != nil {
		end = *e.EndedAt
	}
	e.DegradedSeconds = end.Sub(e.StartedAt).Seconds()
	return e, nil
}

// Episodes lists the redundancy episodes, newest first; group < 0 means every group.
func (s *Service) Episodes(ctx context.Context, group int32, onlyOpen bool, limit int, cursor string) (EpisodePage, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	var before int64 = 1<<62 - 1
	if cursor != "" {
		n, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil || n < 1 {
			return EpisodePage{}, problem.New(problem.BadRequest, "The cursor is not valid.")
		}
		before = n
	}
	page := EpisodePage{Items: []Episode{}, ResolutionSeconds: ResolutionSeconds}
	err := s.sys(ctx, func(c *pgx.Conn) error {
		rows, err := c.Query(ctx, `SELECT `+episodeCols+` FROM kingres_cp.redundancy_episode
			WHERE id < $1 AND ($2 < 0 OR group_id = $2) AND (NOT $3 OR ended_at IS NULL) ORDER BY id DESC LIMIT $4`, before, group, onlyOpen, limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			e, err := scanEpisode(rows)
			if err != nil {
				return err
			}
			if len(page.Items) == limit {
				next := strconv.FormatInt(page.Items[limit-1].ID, 10)
				page.NextCursor = &next
				break
			}
			page.Items = append(page.Items, e)
		}
		return rows.Err()
	})
	return page, err
}

// FailoverRecovery implements getFailoverRecoveryReport.
func (s *Service) FailoverRecovery(ctx context.Context, id int64) (FailoverRecovery, error) {
	out := FailoverRecovery{ReportID: id, ResolutionSeconds: ResolutionSeconds, Groups: []GroupRecovery{}, NotClaimed: NotClaimed}
	err := s.sys(ctx, func(c *pgx.Conn) error {
		var options []byte
		err := c.QueryRow(ctx, `SELECT trigger, started_at, finished_at, outcome, options FROM kingres_cp.failover_run WHERE task_id = $1`, id).
			Scan(&out.Trigger, &out.StartedAt, &out.FinishedAt, &out.Outcome, &options)
		if errors.Is(err, pgx.ErrNoRows) {
			return problem.New(problem.NotFound, "No failover report "+strconv.FormatInt(id, 10)+".")
		}
		if err != nil {
			return err
		}
		var in struct {
			DetectedAt *time.Time `json:"detectedAt"`
		}
		_ = json.Unmarshal(options, &in)
		obs, err := s.observations(ctx, c, SubjectFailover, strconv.FormatInt(id, 10))
		if err != nil {
			return err
		}
		type grow struct {
			group              int32
			from, to, state    string
			promoted, finished *time.Time
		}
		rows, err := c.Query(ctx, `SELECT group_id, coalesce(old_server, ''), coalesce(new_server, ''), state, promoted_at, finished_at FROM kingres_cp.failover_group WHERE task_id = $1 ORDER BY seq`, id)
		if err != nil {
			return err
		}
		var gs []grow
		for rows.Next() {
			var g grow
			if err := rows.Scan(&g.group, &g.from, &g.to, &g.state, &g.promoted, &g.finished); err != nil {
				rows.Close()
				return err
			}
			gs = append(gs, g)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		requested := 0
		var raw []byte
		if err := c.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = 'replica.default'`).Scan(&raw); err == nil {
			_ = json.Unmarshal(raw, &requested)
		}
		now := s.now()
		for _, g := range gs {
			f := GroupFacts{Group: g.group, FromServer: g.from, ToServer: g.to, DecidedAt: out.StartedAt, PromotedAt: g.promoted, FinishedAt: g.finished, Requested: requested}
			switch g.state {
			case "done", "failed", "skipped":
				f.Outcome = g.state
			default:
				f.Outcome = "pending"
			}
			if f.FinishedAt == nil {
				f.FinishedAt = out.FinishedAt
			}
			if out.Trigger == "automatic" {
				f.DetectedAt = in.DetectedAt
			}
			var wr time.Time
			if err := c.QueryRow(ctx, `SELECT at FROM kingres_cp.failover_event WHERE task_id = $1 AND kind = 'writesResumed' AND (group_id = $2 OR group_id IS NULL) ORDER BY seq LIMIT 1`, id, g.group).Scan(&wr); err == nil {
				f.WritesResumed = &wr
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			// The episode of this failover: the one that contains the start of the run (a shortage that was there already and goes on), else the first one
			// that began after the start and no later than five minutes after the group finished. An episode that ended because nothing was requested any
			// more or the group left (end_reason other than whole) belongs to no failover.
			limit := now
			if f.FinishedAt != nil {
				limit = *f.FinishedAt
			}
			e, err := scanEpisode(c.QueryRow(ctx, `SELECT `+episodeCols+` FROM kingres_cp.redundancy_episode
				WHERE group_id = $1 AND (end_reason IS NULL OR end_reason = 'whole') AND (
					(started_at <= $2 AND (ended_at IS NULL OR ended_at > $2))
					OR (started_at > $2 AND started_at <= $3))
				ORDER BY (started_at <= $2) DESC, started_at LIMIT 1`, g.group, out.StartedAt, limit.Add(5*time.Minute)))
			switch {
			case err == nil:
				f.Episode = &e
			case !errors.Is(err, pgx.ErrNoRows):
				return err
			}
			for _, o := range obs {
				// an observation that names no group is a data check or a note about the failover as a whole; a read or write always names its group
				if o.ShardGroupID == nil || *o.ShardGroupID == g.group {
					f.Observations = append(f.Observations, o)
				}
			}
			out.Groups = append(out.Groups, BuildGroup(f, now))
		}
		return nil
	})
	return out, err
}

type restoreRow struct {
	id                int64
	kind, state       string
	target, result    []byte
	started, finished *time.Time
}

func (s *Service) drillOf(ctx context.Context, c *pgx.Conn, r restoreRow) (RestoreDrill, error) {
	d := RestoreDrill{RestoreID: r.id, Kind: r.kind, State: r.state, StartedAt: r.started, FinishedAt: r.finished, NotClaimed: NotClaimed[:2], Checks: []Check{}}
	if len(r.target) > 0 {
		_ = json.Unmarshal(r.target, &d.RequestedRecoveryPoint)
	}
	var res map[string]any
	if len(r.result) > 0 {
		_ = json.Unmarshal(r.result, &res)
	}
	if res != nil {
		if v, ok := res["restorePoint"]; ok {
			d.RestoredTo = v
		}
		if label, ok := res["backup"].(string); ok && label != "" {
			bv := &BackupVerification{Label: label, State: "notVerified"}
			err := c.QueryRow(ctx, `SELECT v.state, v.mode, v.finished_at FROM kingres_cp.backup_verification v JOIN kingres_cp.backup_backup b ON b.id = v.backup_id
				WHERE b.label = $1 ORDER BY v.started_at DESC LIMIT 1`, label).Scan(&bv.State, &bv.Mode, &bv.FinishedAt)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return d, err
			}
			d.Backup = bv
		}
	}
	obs, err := s.observations(ctx, c, SubjectRestore, strconv.FormatInt(r.id, 10))
	if err != nil {
		return d, err
	}
	for i := range obs {
		o := obs[i]
		switch o.Kind {
		case KindLastConfirmedTransaction:
			d.LastConfirmedTransaction = &o
		case KindDataCheck, KindApplicationCheck:
			res := ""
			if o.Result != nil {
				res = *o.Result
			}
			d.Checks = append(d.Checks, Check{Name: o.Name, Kind: o.Kind, Result: res, ObservedAt: o.ObservedAt, Observer: o.RecordedBy, Detail: o.Detail})
		}
	}
	d.Status, d.Unknown = DrillStatus(DrillFacts{State: r.state, Finished: r.finished, Observations: obs})
	MarkDrillWindow(r.state, r.finished, obs)
	d.Checks = d.Checks[:0]
	for i := range obs {
		o := obs[i]
		if o.Kind == KindDataCheck || o.Kind == KindApplicationCheck {
			res := ""
			if o.Result != nil {
				res = *o.Result
			}
			d.Checks = append(d.Checks, Check{Name: o.Name, Kind: o.Kind, Result: res, ObservedAt: o.ObservedAt, Observer: o.RecordedBy, Detail: o.Detail, OutsideWindow: o.OutsideWindow})
		}
	}
	return d, nil
}

const restoreSelect = `SELECT id, kind, state, target, result, started_at, finished_at FROM kingres_cp.backup_restore`

func scanRestoreRow(r pgx.Row) (restoreRow, error) {
	var x restoreRow
	err := r.Scan(&x.id, &x.kind, &x.state, &x.target, &x.result, &x.started, &x.finished)
	return x, err
}

// Drill implements getRestoreDrill.
func (s *Service) Drill(ctx context.Context, id int64) (RestoreDrill, error) {
	var out RestoreDrill
	err := s.sys(ctx, func(c *pgx.Conn) error {
		x, err := scanRestoreRow(c.QueryRow(ctx, restoreSelect+` WHERE id = $1`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return problem.New(problem.NotFound, "No restore "+strconv.FormatInt(id, 10)+".")
		}
		if err != nil {
			return err
		}
		out, err = s.drillOf(ctx, c, x)
		return err
	})
	return out, err
}

// Drills implements listRestoreDrills.
func (s *Service) Drills(ctx context.Context, limit int, cursor string) (RestoreDrillPage, error) {
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	var before int64 = 1<<62 - 1
	if cursor != "" {
		n, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil || n < 1 {
			return RestoreDrillPage{}, problem.New(problem.BadRequest, "The cursor is not valid.")
		}
		before = n
	}
	page := RestoreDrillPage{Items: []RestoreDrill{}}
	err := s.sys(ctx, func(c *pgx.Conn) error {
		rows, err := c.Query(ctx, restoreSelect+` WHERE id < $1 ORDER BY id DESC LIMIT $2`, before, limit+1)
		if err != nil {
			return err
		}
		var xs []restoreRow
		for rows.Next() {
			x, err := scanRestoreRow(rows)
			if err != nil {
				rows.Close()
				return err
			}
			xs = append(xs, x)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for i, x := range xs {
			if i == limit {
				next := strconv.FormatInt(xs[limit-1].id, 10)
				page.NextCursor = &next
				break
			}
			d, err := s.drillOf(ctx, c, x)
			if err != nil {
				return err
			}
			page.Items = append(page.Items, d)
		}
		return nil
	})
	return page, err
}

// Metrics writes the redundancy lines in the Prometheus text format: the seconds the group has been short of standbys right now (0 when whole),
// the number of episodes and the length of the last finished one. It writes nothing when the system database cannot be read (a follower).
func (s *Service) Metrics(w io.Writer) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if s.IsLeader != nil && !s.IsLeader(ctx) {
		return
	}
	type line struct {
		group           int32
		open            bool
		since, lastSeen time.Time
		count           int64
		lastLen         *float64
	}
	var ls []line
	err := s.sys(ctx, func(c *pgx.Conn) error {
		rows, err := c.Query(ctx, `SELECT group_id, count(*), bool_or(ended_at IS NULL), max(started_at) FILTER (WHERE ended_at IS NULL), max(last_seen_at) FILTER (WHERE ended_at IS NULL),
				(array_agg(extract(epoch FROM ended_at - started_at) ORDER BY id DESC) FILTER (WHERE ended_at IS NOT NULL))[1]
			FROM kingres_cp.redundancy_episode GROUP BY group_id ORDER BY group_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l line
			var since, seen *time.Time
			if err := rows.Scan(&l.group, &l.count, &l.open, &since, &seen, &l.lastLen); err != nil {
				return err
			}
			if since != nil {
				l.since = *since
			}
			if seen != nil {
				l.lastSeen = *seen
			}
			ls = append(ls, l)
		}
		return rows.Err()
	})
	if err != nil || len(ls) == 0 {
		return
	}
	now := s.now()
	fmt.Fprintln(w, "# HELP kingres_group_redundancy_degraded_seconds Seconds the shard group has had fewer standbys streaming than requested (0 when whole).")
	fmt.Fprintln(w, "# TYPE kingres_group_redundancy_degraded_seconds gauge")
	for _, l := range ls {
		v := 0.0
		if l.open {
			// an episode whose last sighting is old (the standby check does not see the group) has no honest number: no sample, not a frozen one
			if now.Sub(l.lastSeen) >= 2*time.Minute {
				continue
			}
			v = now.Sub(l.since).Seconds()
		}
		fmt.Fprintf(w, "kingres_group_redundancy_degraded_seconds{group=\"%d\"} %.0f\n", l.group, v)
	}
	fmt.Fprintln(w, "# HELP kingres_group_redundancy_episodes_total Redundancy episodes recorded for the shard group.")
	fmt.Fprintln(w, "# TYPE kingres_group_redundancy_episodes_total counter")
	for _, l := range ls {
		fmt.Fprintf(w, "kingres_group_redundancy_episodes_total{group=\"%d\"} %d\n", l.group, l.count)
	}
	fmt.Fprintln(w, "# HELP kingres_group_redundancy_last_episode_seconds Length of the last finished redundancy episode of the shard group.")
	fmt.Fprintln(w, "# TYPE kingres_group_redundancy_last_episode_seconds gauge")
	for _, l := range ls {
		if l.lastLen != nil {
			fmt.Fprintf(w, "kingres_group_redundancy_last_episode_seconds{group=\"%d\"} %.0f\n", l.group, *l.lastLen)
		}
	}
}
