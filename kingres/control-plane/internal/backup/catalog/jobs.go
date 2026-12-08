// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
)

// The access that the tasks of the feature (probe, run, expire, verify) need beyond the reads of the operations.

// RunOfTask returns the run that the task with this id started, or ErrNotFound. A step that is repeated after a change of the leader finds its run again this way.
func RunOfTask(ctx context.Context, db DB, taskID int64) (Run, error) {
	var r Run
	err := db.QueryRow(ctx, `SELECT id, task_id, trigger, kind, repository_id, state, started_at, finished_at FROM kingres_cp.backup_run WHERE task_id = $1 ORDER BY id LIMIT 1`, taskID).
		Scan(&r.ID, &r.TaskID, &r.Trigger, &r.Kind, &r.RepositoryID, &r.State, &r.StartedAt, &r.FinishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

// SetRunGroup records the outcome of one group in the totals of a run: totals.groups.<group> is the document. It is repeatable.
func SetRunGroup(ctx context.Context, db DB, runID int64, group int, doc any) error {
	b, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	tag, err := db.Exec(ctx, `UPDATE kingres_cp.backup_run SET totals = jsonb_set(CASE WHEN totals ? 'groups' THEN totals ELSE jsonb_set(totals, '{groups}', '{}'::jsonb) END,
		ARRAY['groups', $2::text], $3::jsonb), updated_at = now() WHERE id = $1`, runID, strconv.Itoa(group), string(b))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// RunGroups reads the per-group outcomes of a run (totals.groups), by group.
func RunGroups(ctx context.Context, db DB, runID int64) (map[int]json.RawMessage, error) {
	var raw []byte
	err := db.QueryRow(ctx, `SELECT COALESCE(totals -> 'groups', '{}'::jsonb) FROM kingres_cp.backup_run WHERE id = $1`, runID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	out := map[int]json.RawMessage{}
	for k, v := range m {
		var g int
		if err := json.Unmarshal([]byte(k), &g); err != nil {
			continue
		}
		out[g] = v
	}
	return out, nil
}

// GetRetention returns the retention policy of a repository: the defaults, with the two numbers that the settings document owns, with the fields that the repository's
// own row names laid over them. The result is validated.
func GetRetention(ctx context.Context, db DB, repositoryID int64) (settings.RetentionPolicy, error) {
	st, err := LoadSettings(ctx, db)
	if err != nil {
		return settings.RetentionPolicy{}, err
	}
	p := settings.DefaultRetention()
	p.KeepVerifiedDays, p.AbandonedBranchDays = st.Retention.KeepVerifiedDays, st.Retention.AbandonedBranchDays
	var raw []byte
	err = db.QueryRow(ctx, `SELECT policy FROM kingres_cp.backup_retention WHERE repository_id = $1`, repositoryID).Scan(&raw)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return p, err
	default:
		if err := json.Unmarshal(raw, &p); err != nil {
			return p, err
		}
	}
	return p, p.Validate()
}

// retentionRow is the part of the policy that the row of a repository holds: the two numbers that the settings document owns are not in it, so that the setting stays the
// one place they are changed.
type retentionRow struct {
	FullCount          int `json:"fullCount"`
	FullDays           int `json:"fullDays"`
	IncrementalPerFull int `json:"incrementalPerFull"`
	ArchiveDays        int `json:"archiveDays"`
	KeepRestorePoints  int `json:"keepRestorePoints"`
}

// SetRetention replaces the retention policy of a repository (the five numbers the repository owns). The policy is validated, with the settings' two numbers laid over it as
// GetRetention does. ErrNotFound is returned for a repository that does not exist.
func SetRetention(ctx context.Context, db DB, repositoryID int64, p settings.RetentionPolicy, actor string) error {
	st, err := LoadSettings(ctx, db)
	if err != nil {
		return err
	}
	p.KeepVerifiedDays, p.AbandonedBranchDays = st.Retention.KeepVerifiedDays, st.Retention.AbandonedBranchDays
	if err := p.Validate(); err != nil {
		return err
	}
	raw, _ := json.Marshal(retentionRow{p.FullCount, p.FullDays, p.IncrementalPerFull, p.ArchiveDays, p.KeepRestorePoints})
	var id int64
	err = db.QueryRow(ctx, `SELECT id FROM kingres_cp.backup_repository WHERE id = $1`, repositoryID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `INSERT INTO kingres_cp.backup_retention (repository_id, policy, actor) VALUES ($1, $2::jsonb, $3)
		ON CONFLICT (repository_id) DO UPDATE SET policy = $2::jsonb, actor = $3, updated_at = now()`, repositoryID, string(raw), actor)
	return err
}

// HasOwnRetention says whether the repository has a policy of its own (false: the defaults apply).
func HasOwnRetention(ctx context.Context, db DB, repositoryID int64) (bool, error) {
	var has bool
	err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.backup_retention WHERE repository_id = $1)`, repositoryID).Scan(&has)
	return has, err
}

// Protection says what the retention must leave alone in a lineage (design 11.3).
type Protection struct {
	// Labels are the parent of a backup that is running and the newest verified backup: they stay with their chains.
	Labels map[string]bool
	// RecentVerifyFailure is true when a verification failed less than the hold ago: nothing is deleted then, the old backups are the evidence.
	RecentVerifyFailure bool
}

// VerifyFailureHold is how long nothing is deleted after a failed verification.
const VerifyFailureHold = 30 * time.Minute

// ProtectionOf reads what the retention of a lineage must leave alone.
func ProtectionOf(ctx context.Context, db DB, lineageID int64, now time.Time) (Protection, error) {
	p := Protection{Labels: map[string]bool{}}
	rows, err := db.Query(ctx, `SELECT label, parent_label, state, updated_at FROM kingres_cp.backup_backup WHERE lineage_id = $1 ORDER BY label`, lineageID)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	newestVerified := ""
	for rows.Next() {
		var label, state string
		var parent *string
		var at time.Time
		if err := rows.Scan(&label, &parent, &state, &at); err != nil {
			return p, err
		}
		switch state {
		case "running", "verifying":
			p.Labels[label] = true
			if parent != nil {
				p.Labels[*parent] = true
			}
		case "verified":
			newestVerified = label
		case "verify_failed":
			if now.Sub(at) < VerifyFailureHold {
				p.RecentVerifyFailure = true
			}
		}
	}
	if newestVerified != "" {
		p.Labels[newestVerified] = true
	}
	return p, rows.Err()
}

// MarkExpired records that the backups of a lineage with these labels were removed from the repository.
func MarkExpired(ctx context.Context, db DB, lineageID int64, labels []string) error {
	if len(labels) == 0 {
		return nil
	}
	_, err := db.Exec(ctx, `UPDATE kingres_cp.backup_backup SET state = 'expired', updated_at = now() WHERE lineage_id = $1 AND label = ANY($2)`, lineageID, labels)
	return err
}

// SetBackupState moves a backup to a state of the table.
func SetBackupState(ctx context.Context, db DB, id int64, state string) error {
	tag, err := db.Exec(ctx, `UPDATE kingres_cp.backup_backup SET state = $2, updated_at = now() WHERE id = $1`, id, state)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// RecordVerification writes a finished verification and moves the backup to verified or verify_failed with it.
func RecordVerification(ctx context.Context, db DB, backupID int64, level int, ok bool, result any, actor string) error {
	b, err := json.Marshal(result)
	if err != nil {
		return err
	}
	state, bstate := "failed", "verify_failed"
	if ok {
		state, bstate = "passed", "verified"
	}
	var vid int64
	if err := db.QueryRow(ctx, `INSERT INTO kingres_cp.backup_verification (backup_id, mode, state, result, finished_at, actor) VALUES ($1, $2, $3, $4::jsonb, now(), $5) RETURNING id`,
		backupID, "level-"+itoa(level), state, string(b), actor).Scan(&vid); err != nil {
		return err
	}
	tag, err := db.Exec(ctx, `UPDATE kingres_cp.backup_backup SET state = $2, verification_id = $3, verified_at = CASE WHEN $2 = 'verified' THEN now() ELSE verified_at END, updated_at = now() WHERE id = $1`,
		backupID, bstate, vid)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func itoa(n int) string { return strconv.Itoa(n) }

// IncrementalsSinceFull counts, for the newest lineage of a group in a repository, the incremental backups after its newest full backup (the chain that the next
// incremental backup would lengthen). haveFull is false when the lineage has no full backup that counts.
func IncrementalsSinceFull(ctx context.Context, db DB, repositoryID int64, group int) (n int, haveFull bool, err error) {
	var lineage int64
	err = db.QueryRow(ctx, `SELECT id FROM kingres_cp.backup_lineage WHERE repository_id = $1 AND group_id = $2 AND state <> 'retired' ORDER BY id DESC LIMIT 1`, repositoryID, group).Scan(&lineage)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	var full *string
	if err = db.QueryRow(ctx, `SELECT max(label) FROM kingres_cp.backup_backup WHERE lineage_id = $1 AND kind = 'full' AND state IN ('complete', 'verifying', 'verified', 'verify_failed')`, lineage).Scan(&full); err != nil {
		return 0, false, err
	}
	if full == nil {
		return 0, false, nil
	}
	err = db.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.backup_backup WHERE lineage_id = $1 AND kind = 'incremental' AND label > $2 AND state IN ('complete', 'verifying', 'verified', 'verify_failed')`,
		lineage, *full).Scan(&n)
	return n, true, err
}

// SetRunSection records a document in the totals of a run under a name (totals.<name>); it is repeatable and leaves the other members alone. The restore points around a run
// are kept this way.
func SetRunSection(ctx context.Context, db DB, runID int64, name string, doc any) error {
	b, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	tag, err := db.Exec(ctx, `UPDATE kingres_cp.backup_run SET totals = jsonb_set(COALESCE(totals, '{}'::jsonb), ARRAY[$2::text], $3::jsonb), updated_at = now() WHERE id = $1`, runID, name, string(b))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// RunSection reads one member of the totals of a run; nil when it is not there.
func RunSection(ctx context.Context, db DB, runID int64, name string) (json.RawMessage, error) {
	var raw []byte
	err := db.QueryRow(ctx, `SELECT totals -> $2 FROM kingres_cp.backup_run WHERE id = $1`, runID, name).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return raw, err
}

// SetRunControlFiles records the report of the control files of a run (backup_run.control_files).
func SetRunControlFiles(ctx context.Context, db DB, runID int64, doc any) error {
	b, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `UPDATE kingres_cp.backup_run SET control_files = $2::jsonb, updated_at = now() WHERE id = $1`, runID, string(b))
	return err
}

// SetRunRestorePoint records the restore point that follows a run as the restore point of the run (backup_run.restore_point_id).
func SetRunRestorePoint(ctx context.Context, db DB, runID int64, name string) error {
	_, err := db.Exec(ctx, `UPDATE kingres_cp.backup_run SET restore_point_id = (SELECT id FROM kingres_cp.backup_restore_point WHERE name = $2), updated_at = now() WHERE id = $1`, runID, name)
	return err
}

// SetRunControlServer records the control-file report of one server in backup_run.control_files (a document by server).
func SetRunControlServer(ctx context.Context, db DB, runID int64, server string, doc any) error {
	b, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `UPDATE kingres_cp.backup_run SET control_files = jsonb_set(COALESCE(control_files, '{}'::jsonb), ARRAY[$2::text], $3::jsonb), updated_at = now() WHERE id = $1`, runID, server, string(b))
	return err
}

// SetState writes a number under a key of backup_state (the counters of the feature: restorepoint.failures).
func SetState(ctx context.Context, db DB, key string, n int) error {
	_, err := db.Exec(ctx, `INSERT INTO kingres_cp.backup_state (key, value) VALUES ($1, to_jsonb($2::int)) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, key, n)
	return err
}

// GetStateInt reads a number of backup_state; 0 when the key is not there.
func GetStateInt(ctx context.Context, db DB, key string) (int, error) {
	var n int
	err := db.QueryRow(ctx, `SELECT COALESCE((SELECT (value #>> '{}')::int FROM kingres_cp.backup_state WHERE key = $1), 0)`, key).Scan(&n)
	return n, err
}

// RunRow is a row of backup_run as the operations show it.
type RunRow struct {
	ID             int64
	TaskID         *int64
	Trigger        string
	ScheduleID     *int64
	Kind           string
	RepositoryID   int64
	RestorePointID *int64
	State          string
	StartedAt      time.Time
	FinishedAt     *time.Time
	Totals         json.RawMessage
	ControlFiles   json.RawMessage
}

const runCols = `id, task_id, trigger, schedule_id, kind, repository_id, restore_point_id, state, started_at, finished_at, totals, control_files`

func scanRunRow(r pgx.Row) (RunRow, error) {
	var x RunRow
	err := r.Scan(&x.ID, &x.TaskID, &x.Trigger, &x.ScheduleID, &x.Kind, &x.RepositoryID, &x.RestorePointID, &x.State, &x.StartedAt, &x.FinishedAt, &x.Totals, &x.ControlFiles)
	if errors.Is(err, pgx.ErrNoRows) {
		return x, ErrNotFound
	}
	return x, err
}

// GetRun reads one run.
func GetRun(ctx context.Context, db DB, id int64) (RunRow, error) {
	return scanRunRow(db.QueryRow(ctx, `SELECT `+runCols+` FROM kingres_cp.backup_run WHERE id = $1`, id))
}

// ListRuns reads the runs, newest first.
func ListRuns(ctx context.Context, db DB) ([]RunRow, error) {
	rows, err := db.Query(ctx, `SELECT `+runCols+` FROM kingres_cp.backup_run ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunRow
	for rows.Next() {
		x, err := scanRunRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}
