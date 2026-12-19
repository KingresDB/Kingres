// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package catalog is the access of the backup feature to the system database (design: backup-restore-phase22.md, section 6): the switch and the settings (rows of
// cluster_setting), repositories, lineages, backups and runs. The repository is the truth for backups and lineages; the rows are caches that Rebuild fills again from it.
//
// The switch is read at the moment of each decision and never cached (design 4): Enabled returns an error when the row cannot be read, and the caller stops new
// work and closes nothing.
package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
)

// The keys of cluster_setting that the feature owns.
const (
	KeyEnabled  = "backup.enabled"
	KeyPaused   = "backup.paused"
	KeySettings = "backup.settings"
)

// DB is what the catalog needs of a connection; a pgx connection, a pool and a transaction all have it.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ErrNotFound is returned when a row is not there.
var ErrNotFound = errors.New("not found")

// ErrStoredSettingsInvalid wraps the error of LoadSettings when the stored document backup.settings does not validate.
var ErrStoredSettingsInvalid = errors.New("the stored backup settings are not valid")

func readBool(ctx context.Context, db DB, key string) (bool, error) {
	var raw []byte
	err := db.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = $1`, key).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil // no row: the feature was never switched on
	}
	if err != nil {
		return false, fmt.Errorf("reading %s: %w", key, err)
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return false, fmt.Errorf("%s holds %q, which is not a boolean", key, raw)
	}
	return b, nil
}

// enabledShared reads backup.enabled and keeps its row under a shared lock until the transaction ends.
func enabledShared(ctx context.Context, tx pgx.Tx) (bool, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = $1 FOR SHARE`, KeyEnabled).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading %s: %w", KeyEnabled, err)
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return false, fmt.Errorf("%s holds %q, which is not a boolean", KeyEnabled, raw)
	}
	return b, nil
}

func writeJSON(ctx context.Context, db DB, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ($1, $2::jsonb)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, key, string(b))
	return err
}

// Enabled reads the switch backup.enabled. A missing row is "off"; a row that cannot be read is an error, and the caller must not start new work on an error.
func Enabled(ctx context.Context, db DB) (bool, error) { return readBool(ctx, db, KeyEnabled) }

// Paused reads backup.paused (R18).
func Paused(ctx context.Context, db DB) (bool, error) { return readBool(ctx, db, KeyPaused) }

// SetEnabled writes the switch.
func SetEnabled(ctx context.Context, db DB, on bool) error { return writeJSON(ctx, db, KeyEnabled, on) }

// SetPaused writes the pause.
func SetPaused(ctx context.Context, db DB, p bool) error { return writeJSON(ctx, db, KeyPaused, p) }

// LoadSettings reads the document backup.settings; a missing row gives the defaults, and a document that does not validate is an error.
func LoadSettings(ctx context.Context, db DB) (settings.Settings, error) {
	var raw []byte
	err := db.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = $1`, KeySettings).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return settings.Defaults(), nil
	}
	if err != nil {
		return settings.Settings{}, fmt.Errorf("reading %s: %w", KeySettings, err)
	}
	st, err := settings.Parse(raw)
	if err != nil {
		// The document that is stored no longer validates (contract: 422 backup_setting_conflict). It is not the fault of the request that read it.
		return settings.Settings{}, fmt.Errorf("%w: %w", ErrStoredSettingsInvalid, err)
	}
	return st, nil
}

// PatchSettings merges a patch into the stored document, validates the result and stores it, in one transaction that locks the row; it returns the new document.
// A stored document that no longer validates is an error (ErrStoredSettingsInvalid): a step of the service that changes one setting does not repair the document
// on the way. Only the request of an operator does, through RepairSettings.
func PatchSettings(ctx context.Context, tx pgx.Tx, patch []byte) (settings.Settings, error) {
	return patchSettings(ctx, tx, patch, false)
}

// RepairSettings is PatchSettings for the PATCH of an operator (PATCH /backup/settings): when the stored document no longer validates only because a value is out of
// its range or two values disagree, the patch is laid over the whole document and the result is validated, so the operator can repair it (the contract's 422
// backup_setting_conflict says to). A stored document with a name this version does not know or a value of the wrong type stays an error: reading it would drop that
// value, and the next write would replace it by the default without anyone choosing that.
func RepairSettings(ctx context.Context, tx pgx.Tx, patch []byte) (settings.Settings, error) {
	return patchSettings(ctx, tx, patch, true)
}

func patchSettings(ctx context.Context, tx pgx.Tx, patch []byte, repair bool) (settings.Settings, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('kingres_cp.backup.settings')::bigint)`); err != nil {
		return settings.Settings{}, err
	}
	cur, err := LoadSettings(ctx, tx)
	if repair && errors.Is(err, ErrStoredSettingsInvalid) {
		var raw []byte
		if qerr := tx.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = $1`, KeySettings).Scan(&raw); qerr != nil {
			return settings.Settings{}, qerr
		}
		if whole, perr := settings.ParseUnvalidated(raw); perr == nil {
			cur, err = whole, nil
		}
		// else: err stays ErrStoredSettingsInvalid (422), and nothing is written
	}
	if err != nil {
		return settings.Settings{}, err
	}
	next, err := settings.Merge(cur, patch)
	if err != nil {
		return settings.Settings{}, err
	}
	if err := writeJSON(ctx, tx, KeySettings, next); err != nil {
		return settings.Settings{}, err
	}
	return next, nil
}

// Repository is a row of backup_repository. Config holds the endpoint or the path and never a secret.
type Repository struct {
	ID             int64
	Name           string
	Kind           string
	Config         json.RawMessage
	CredGeneration int64
	Encryption     json.RawMessage
	Identity       string
	State          string
	StateDetail    string
	LastProbeAt    *time.Time
	LastProbe      json.RawMessage
	ClusterDefault bool
	// S3SecretID and KeySecretID are the ids of the secrets of the repository in the shared credential store (kinds backup.s3 and backup.repokey; empty: none). CredServers is what
	// the last task that checked the keys found on each server.
	S3SecretID        string
	KeySecretID       string
	CredChangedBy     string
	CredChangedAt     *time.Time
	CredServers       json.RawMessage
	KeySheetCheckedAt *time.Time
}

// DirectoryPath is the directory of a repository of the kind directory ("" for any other kind).
func (r Repository) DirectoryPath() string {
	if r.Kind != "directory" {
		return ""
	}
	var cfg struct {
		Directory string `json:"directory"`
	}
	_ = json.Unmarshal(r.Config, &cfg)
	return cfg.Directory
}

// FreePercentOf reads how much of the file system of a directory is free; the tests replace it.
var FreePercentOf = repo.FreePercent

// FreePercent is how much of the file system of a directory repository is free, in percent. known is false for a repository whose room cannot be read from here (a bucket,
// or a file system that cannot be read): such a repository is never full.
func (r Repository) FreePercent() (pct float64, known bool) {
	dir := r.DirectoryPath()
	if dir == "" {
		return 0, false
	}
	p, err := FreePercentOf(dir)
	return p, err == nil
}

// IsFull says whether the repository has less than fullPercentFree percent free (repository.fullPercentFree, design 11.3).
func (r Repository) IsFull(fullPercentFree int) bool {
	pct, known := r.FreePercent()
	return known && pct < float64(fullPercentFree)
}

const repoCols = `id, name, kind, config, cred_generation, encryption, identity, state, state_detail, last_probe_at, last_probe, cluster_default,
	s3_secret_id, key_secret_id, cred_changed_by, cred_changed_at, cred_servers, key_sheet_checked_at`

func scanRepo(r pgx.Row) (Repository, error) {
	var x Repository
	var probe []byte
	err := r.Scan(&x.ID, &x.Name, &x.Kind, &x.Config, &x.CredGeneration, &x.Encryption, &x.Identity, &x.State, &x.StateDetail, &x.LastProbeAt, &probe, &x.ClusterDefault,
		&x.S3SecretID, &x.KeySecretID, &x.CredChangedBy, &x.CredChangedAt, &x.CredServers, &x.KeySheetCheckedAt)
	x.LastProbe = probe
	if errors.Is(err, pgx.ErrNoRows) {
		return x, ErrNotFound
	}
	return x, err
}

// CreateRepository inserts a repository in the state "new" and returns it. identity is the cluster id written in its identity file.
func CreateRepository(ctx context.Context, db DB, name, kind string, config, encryption json.RawMessage, identity, actor string) (Repository, error) {
	if len(encryption) == 0 {
		encryption = json.RawMessage(`{"mode":"none"}`)
	}
	return scanRepo(db.QueryRow(ctx, `INSERT INTO kingres_cp.backup_repository (name, kind, config, encryption, identity, actor) VALUES ($1, $2, $3::jsonb, $4::jsonb, $5, $6)
		RETURNING `+repoCols, name, kind, string(config), string(encryption), identity, actor))
}

// ReserveGeneration takes the next generation of the credentials of a repository and returns it: the one step that makes two administrators who set the keys at the same
// time get two generations (a server never writes a lower one over a higher one).
func ReserveGeneration(ctx context.Context, db DB, id int64) (int64, error) {
	var g int64
	err := db.QueryRow(ctx, `UPDATE kingres_cp.backup_repository SET cred_generation = cred_generation + 1, updated_at = now() WHERE id = $1 AND state <> 'retired' RETURNING cred_generation`, id).Scan(&g)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return g, err
}

// RecordCredentials records who changed the keys of a repository and when. The secrets themselves are in the shared credential store.
func RecordCredentials(ctx context.Context, db DB, id int64, actor string) error {
	tag, err := db.Exec(ctx, `UPDATE kingres_cp.backup_repository SET cred_changed_by = $2, cred_changed_at = now(), updated_at = now() WHERE id = $1`, id, actor)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetSecretRefs records the ids of the secrets of a repository in the shared credential store; an empty id leaves that one as it is.
func SetSecretRefs(ctx context.Context, db DB, id int64, s3, key string) error {
	tag, err := db.Exec(ctx, `UPDATE kingres_cp.backup_repository SET s3_secret_id = CASE WHEN $2 <> '' THEN $2 ELSE s3_secret_id END,
		key_secret_id = CASE WHEN $3 <> '' THEN $3 ELSE key_secret_id END, updated_at = now() WHERE id = $1`, id, s3, key)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// RecordCredentialServers stores what the task that sends the keys found on each server.
func RecordCredentialServers(ctx context.Context, db DB, id int64, servers any) error {
	b, err := json.Marshal(servers)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `UPDATE kingres_cp.backup_repository SET cred_servers = $2::jsonb, updated_at = now() WHERE id = $1`, id, string(b))
	return err
}

// MarkKeySheetChecked records that the key on the recovery sheet opened the repository.
func MarkKeySheetChecked(ctx context.Context, db DB, id int64) (time.Time, error) {
	var at time.Time
	err := db.QueryRow(ctx, `UPDATE kingres_cp.backup_repository SET key_sheet_checked_at = now(), updated_at = now() WHERE id = $1 RETURNING key_sheet_checked_at`, id).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return at, ErrNotFound
	}
	return at, err
}

// GetRepository reads one repository.
func GetRepository(ctx context.Context, db DB, id int64) (Repository, error) {
	return scanRepo(db.QueryRow(ctx, `SELECT `+repoCols+` FROM kingres_cp.backup_repository WHERE id = $1`, id))
}

// ListRepositories reads every repository, by id.
func ListRepositories(ctx context.Context, db DB) ([]Repository, error) {
	rows, err := db.Query(ctx, `SELECT `+repoCols+` FROM kingres_cp.backup_repository ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Repository
	for rows.Next() {
		x, err := scanRepo(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// RecordProbe stores the result of a probe and moves the repository to "ready" when it succeeded and to "unreachable" when it did not (R10: a repository is ready only
// when the probe has succeeded on every server, which the caller decides; ok is that decision).
func RecordProbe(ctx context.Context, db DB, id int64, ok bool, detail string, probe any) error {
	b, err := json.Marshal(probe)
	if err != nil {
		return err
	}
	state := "unreachable"
	if ok {
		state = "ready"
	}
	tag, err := db.Exec(ctx, `UPDATE kingres_cp.backup_repository SET state = $2, state_detail = $3, last_probe_at = now(), last_probe = $4::jsonb, updated_at = now()
		WHERE id = $1 AND state <> 'retired'`, id, state, detail, string(b))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Lineage is a row of backup_lineage.
type Lineage struct {
	ID               int64
	RepositoryID     int64
	GroupID          int
	SystemIdentifier string
	State            string
	FirstTimeline    *int
	CurrentTimeline  *int
}

// EnsureLineage returns the lineage of a group in a repository, making it when it is not there. A different system identifier for the same group is a different
// lineage (R5): an instance that was made again is a new lineage.
func EnsureLineage(ctx context.Context, db DB, repositoryID int64, l repo.Lineage, actor string) (Lineage, error) {
	var x Lineage
	err := db.QueryRow(ctx, `INSERT INTO kingres_cp.backup_lineage (repository_id, group_id, system_identifier, actor) VALUES ($1, $2, $3, $4)
		ON CONFLICT (repository_id, group_id, system_identifier) DO UPDATE SET updated_at = now()
		RETURNING id, repository_id, group_id, system_identifier, state, first_timeline, current_timeline`, repositoryID, l.GroupID, l.SystemIdentifier, actor).
		Scan(&x.ID, &x.RepositoryID, &x.GroupID, &x.SystemIdentifier, &x.State, &x.FirstTimeline, &x.CurrentTimeline)
	return x, err
}

// SetLineageState moves a lineage to a state (archiving, chain_broken, retired).
func SetLineageState(ctx context.Context, db DB, id int64, state string) error {
	tag, err := db.Exec(ctx, `UPDATE kingres_cp.backup_lineage SET state = $2, updated_at = now() WHERE id = $1`, id, state)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Run is a row of backup_run.
type Run struct {
	ID           int64
	TaskID       *int64
	Trigger      string
	Kind         string
	RepositoryID int64
	State        string
	StartedAt    time.Time
	FinishedAt   *time.Time
}

// StartRun records the start of a run over the groups of a repository.
func StartRun(ctx context.Context, db DB, taskID *int64, trigger, kind string, repositoryID int64, actor string) (Run, error) {
	return StartScheduledRun(ctx, db, taskID, trigger, nil, kind, repositoryID, actor)
}

// StartScheduledRun is StartRun for a run that a schedule started: scheduleID is the schedule (nil for a run an administrator asked for).
func StartScheduledRun(ctx context.Context, db DB, taskID *int64, trigger string, scheduleID *int64, kind string, repositoryID int64, actor string) (Run, error) {
	var r Run
	err := db.QueryRow(ctx, `INSERT INTO kingres_cp.backup_run (task_id, trigger, schedule_id, kind, repository_id, actor) VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, task_id, trigger, kind, repository_id, state, started_at, finished_at`, taskID, trigger, scheduleID, kind, repositoryID, actor).
		Scan(&r.ID, &r.TaskID, &r.Trigger, &r.Kind, &r.RepositoryID, &r.State, &r.StartedAt, &r.FinishedAt)
	return r, err
}

// FinishRun records the end of a run: state is complete, partial, failed or canceled; totals is a document with the counts.
func FinishRun(ctx context.Context, db DB, id int64, state string, totals any) error {
	b, err := json.Marshal(totals)
	if err != nil {
		return err
	}
	tag, err := db.Exec(ctx, `UPDATE kingres_cp.backup_run SET state = $2, finished_at = now(), totals = COALESCE(totals, '{}'::jsonb) || $3::jsonb, updated_at = now() WHERE id = $1`, id, state, string(b))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Backup is a row of backup_backup.
type Backup struct {
	ID          int64
	LineageID   int64
	RunID       *int64
	Label       string
	Kind        string
	ParentLabel *string
	State       string
	StartLSN    *string
	EndLSN      *string
	Timeline    *int
	SizeBytes   int64
	StoredBytes int64
	Files       int64
	PGMajor     int
}

// UpsertBackup records a complete backup from its record in the repository (the repository is the truth: the row is a cache of it).
func UpsertBackup(ctx context.Context, db DB, lineageID int64, runID *int64, rec repo.BackupRecord, actor string) (Backup, error) {
	var parent *string
	if rec.ParentLabel != "" {
		parent = &rec.ParentLabel
	}
	walStart, walEnd := walNames(rec)
	var b Backup
	err := db.QueryRow(ctx, `INSERT INTO kingres_cp.backup_backup (run_id, lineage_id, label, kind, parent_label, source_instance, source_role, start_lsn, end_lsn, timeline,
			wal_start, wal_end, size_bytes, stored_bytes, files, pg_major, state, actor)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::pg_lsn, $9::pg_lsn, $10, $11, $12, $13, $14, $15, $16, 'complete', $17)
		ON CONFLICT (lineage_id, label) DO UPDATE SET size_bytes = EXCLUDED.size_bytes, stored_bytes = EXCLUDED.stored_bytes, files = EXCLUDED.files,
			state = CASE WHEN backup_backup.state IN ('expired') THEN backup_backup.state ELSE 'complete' END, updated_at = now()
		RETURNING id, lineage_id, run_id, label, kind, parent_label, state, start_lsn::text, end_lsn::text, timeline, size_bytes, stored_bytes, files, pg_major`,
		runID, lineageID, rec.Label, rec.Kind, parent, rec.SourceInstance, rec.SourceRole, rec.StartLSN, rec.EndLSN, int(rec.Timeline),
		walStart, walEnd, rec.SizeBytes, rec.StoredBytes, rec.Files, rec.PGMajor, actor).
		Scan(&b.ID, &b.LineageID, &b.RunID, &b.Label, &b.Kind, &b.ParentLabel, &b.State, &b.StartLSN, &b.EndLSN, &b.Timeline, &b.SizeBytes, &b.StoredBytes, &b.Files, &b.PGMajor)
	return b, err
}

// walNames gives the name of the first segment the backup needs (wal_start) and of the last (wal_end), from its WAL ranges and the segment size.
func walNames(rec repo.BackupRecord) (start, end string) {
	r := rec.WALRanges
	if len(r) == 0 || rec.WALSegmentSize <= 0 {
		return "", ""
	}
	seg := uint64(rec.WALSegmentSize)
	s, err1 := repo.ParseLSN(r[0].StartLSN)
	e, err2 := repo.ParseLSN(r[len(r)-1].EndLSN)
	if err1 != nil || err2 != nil {
		return "", ""
	}
	if e > s {
		e--
	}
	return repo.SegmentName(r[0].Timeline, s, seg), repo.SegmentName(r[len(r)-1].Timeline, e, seg)
}

// ListBackups reads the backups of a lineage, oldest first.
func ListBackups(ctx context.Context, db DB, lineageID int64) ([]Backup, error) {
	rows, err := db.Query(ctx, `SELECT id, lineage_id, run_id, label, kind, parent_label, state, start_lsn::text, end_lsn::text, timeline, size_bytes, stored_bytes, files, pg_major
		FROM kingres_cp.backup_backup WHERE lineage_id = $1 ORDER BY label`, lineageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Backup
	for rows.Next() {
		var b Backup
		if err := rows.Scan(&b.ID, &b.LineageID, &b.RunID, &b.Label, &b.Kind, &b.ParentLabel, &b.State, &b.StartLSN, &b.EndLSN, &b.Timeline, &b.SizeBytes, &b.StoredBytes, &b.Files, &b.PGMajor); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// RebuildResult counts what Rebuild did.
type RebuildResult struct {
	Lineages, Backups, RestorePoints int
}

// Rebuild fills the caches of one repository from the repository itself (the task backup.catalog.rebuild, design 6.1): every lineage that has a backup directory or an
// archive gets a row, and every complete backup gets a row or is brought up to date. A backup that is in the rows and no longer in the repository is marked expired.
// It is safe to run again, and it is what a restore into an empty cluster starts with.
func Rebuild(ctx context.Context, db DB, repositoryID int64, store repo.Store, actor string) (RebuildResult, error) {
	var res RebuildResult
	lins, err := repo.Lineages(ctx, store)
	if err != nil {
		return res, err
	}
	for _, l := range lins {
		row, err := EnsureLineage(ctx, db, repositoryID, l, actor)
		if err != nil {
			return res, err
		}
		res.Lineages++
		recs, _, err := repo.ListBackups(ctx, store, l)
		if err != nil {
			return res, err
		}
		have := map[string]bool{}
		for _, rec := range recs {
			if _, err := UpsertBackup(ctx, db, row.ID, nil, rec, actor); err != nil {
				return res, err
			}
			have[rec.Label] = true
			res.Backups++
		}
		existing, err := ListBackups(ctx, db, row.ID)
		if err != nil {
			return res, err
		}
		for _, b := range existing {
			if !have[b.Label] && b.State != "expired" && b.State != "failed" {
				if _, err := db.Exec(ctx, `UPDATE kingres_cp.backup_backup SET state = 'expired', updated_at = now() WHERE id = $1`, b.ID); err != nil {
					return res, err
				}
			}
		}
	}
	n, err := rebuildRestorePoints(ctx, db, repositoryID, store, actor)
	res.RestorePoints = n
	return res, err
}

// ListLineages reads every lineage, by id.
func ListLineages(ctx context.Context, db DB) ([]Lineage, error) {
	rows, err := db.Query(ctx, `SELECT id, repository_id, group_id, system_identifier, state, first_timeline, current_timeline FROM kingres_cp.backup_lineage ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Lineage
	for rows.Next() {
		var x Lineage
		if err := rows.Scan(&x.ID, &x.RepositoryID, &x.GroupID, &x.SystemIdentifier, &x.State, &x.FirstTimeline, &x.CurrentTimeline); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

const backupCols = `id, lineage_id, run_id, label, kind, parent_label, state, start_lsn::text, end_lsn::text, timeline, size_bytes, stored_bytes, files, pg_major`

func scanBackup(r pgx.Row) (Backup, error) {
	var b Backup
	err := r.Scan(&b.ID, &b.LineageID, &b.RunID, &b.Label, &b.Kind, &b.ParentLabel, &b.State, &b.StartLSN, &b.EndLSN, &b.Timeline, &b.SizeBytes, &b.StoredBytes, &b.Files, &b.PGMajor)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrNotFound
	}
	return b, err
}

// GetBackup reads one backup by id.
func GetBackup(ctx context.Context, db DB, id int64) (Backup, error) {
	return scanBackup(db.QueryRow(ctx, `SELECT `+backupCols+` FROM kingres_cp.backup_backup WHERE id = $1`, id))
}

// BackupFilter narrows ListAllBackups; an empty field does not filter.
type BackupFilter struct {
	LineageID   *int64
	Kind, State string
}

// ListAllBackups reads the backups of every lineage, newest first (by label, which starts with the time).
func ListAllBackups(ctx context.Context, db DB, f BackupFilter) ([]Backup, error) {
	rows, err := db.Query(ctx, `SELECT `+backupCols+` FROM kingres_cp.backup_backup
		WHERE ($1::bigint IS NULL OR lineage_id = $1) AND ($2 = '' OR kind = $2) AND ($3 = '' OR state = $3) ORDER BY label DESC, id DESC`, f.LineageID, f.Kind, f.State)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Backup
	for rows.Next() {
		b, err := scanBackup(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// Encrypted says whether the repository is encrypted (shared-key or public-key): only such a repository has a key that a recovery sheet protects.
func (r Repository) Encrypted() bool {
	var enc struct {
		Mode string `json:"mode"`
	}
	if json.Unmarshal(r.Encryption, &enc) != nil {
		return false
	}
	return enc.Mode != "" && enc.Mode != "none"
}

// SheetUnchecked says whether the recovery sheet of the repository was never checked: an encrypted repository whose key canary was never opened with the key as printed.
func (r Repository) SheetUnchecked() bool { return r.Encrypted() && r.KeySheetCheckedAt == nil }

// DeleteNewRepository removes a repository that was just created and never used (state new): the creation that could not put its key into the store.
func DeleteNewRepository(ctx context.Context, db DB, id int64) error {
	_, err := db.Exec(ctx, `DELETE FROM kingres_cp.backup_repository WHERE id = $1 AND state = 'new'`, id)
	return err
}

// InUseError says why a repository cannot be deleted: each reason is one sentence for the administrator.
type InUseError struct{ Reasons []string }

func (e *InUseError) Error() string {
	return "the repository is in use: " + strings.Join(e.Reasons, "; ")
}

// RepositoryUse lists what still needs a repository (nothing: it may be deleted). enabled is whether backup and restore is switched on. A repository is in use when
//   - backup is switched on and it is the default repository, which is the one the archive goes to;
//   - a schedule names it;
//   - a backup or an expiry runs into it;
//   - a restore is planned or running (a paused task of a restore has a running restore): the restore row does not name its repository (the plan chose one, the default when
//     the request names none), so while one is open no repository is deleted;
//   - a restore point that was taken needs it (the restore point names the repository that holds the WAL it restores to);
//   - it holds a backup that is not expired or failed: retention keeps it until it expires it (expireBackups), and a backup that is kept is what a restore reads.
func RepositoryUse(ctx context.Context, db DB, id int64, enabled bool) ([]string, error) {
	var out []string
	var def bool
	if err := db.QueryRow(ctx, `SELECT cluster_default FROM kingres_cp.backup_repository WHERE id = $1`, id).Scan(&def); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if enabled && def {
		out = append(out, "backup is switched on and this repository is the one the archive goes to: switch backup off first")
	}
	var n int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.backup_restore WHERE state IN ('planned', 'running')`).Scan(&n); err != nil {
		return nil, err
	}
	if n > 0 {
		out = append(out, fmt.Sprintf("%d restore(s) are planned or running (also paused): a repository is not deleted while a restore may read it", n))
	}
	var names []string
	rows, err := db.Query(ctx, `SELECT name FROM kingres_cp.backup_schedule WHERE repository_id = $1 ORDER BY name`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var nm string
		if err := rows.Scan(&nm); err != nil {
			rows.Close()
			return nil, err
		}
		names = append(names, nm)
	}
	rows.Close()
	if len(names) > 0 {
		out = append(out, fmt.Sprintf("%d schedule(s) name it (%s): delete them or give them another repository", len(names), joinFirst(names, 3)))
	}
	if err := db.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.backup_run WHERE repository_id = $1 AND state = 'running'`, id).Scan(&n); err != nil {
		return nil, err
	}
	if n > 0 {
		out = append(out, fmt.Sprintf("%d backup run(s) are writing into it", n))
	}
	names = nil
	rows, err = db.Query(ctx, `SELECT name FROM kingres_cp.backup_restore_point WHERE repository_id = $1 AND state = 'taken' ORDER BY taken_at DESC`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var nm string
		if err := rows.Scan(&nm); err != nil {
			rows.Close()
			return nil, err
		}
		names = append(names, nm)
	}
	rows.Close()
	if len(names) > 0 {
		out = append(out, fmt.Sprintf("%d restore point(s) need it (%s)", len(names), joinFirst(names, 3)))
	}
	if err := db.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.backup_backup b JOIN kingres_cp.backup_lineage l ON l.id = b.lineage_id
		WHERE l.repository_id = $1 AND b.state NOT IN ('failed', 'expired')`, id).Scan(&n); err != nil {
		return nil, err
	}
	if n > 0 {
		out = append(out, fmt.Sprintf("it holds %d backup(s) that retention still keeps: expire them first (expireBackups)", n))
	}
	return out, nil
}

func joinFirst(names []string, max int) string {
	if len(names) > max {
		return strings.Join(names[:max], ", ") + ", ..."
	}
	return strings.Join(names, ", ")
}

// DeleteRepository removes a repository from the catalogue when nothing needs it (RepositoryUse; *InUseError otherwise) and returns the row that was removed. The rows that
// only describe what the repository held (its lineages, its expired and failed backups, its finished runs) go with it; the retention policy goes by the foreign key. What is in the
// directory or the bucket is not touched: this removes the repository from the cluster, not its files. The caller holds a transaction.
func DeleteRepository(ctx context.Context, tx pgx.Tx, id int64) (Repository, error) {
	r, err := scanRepo(tx.QueryRow(ctx, `SELECT `+repoCols+` FROM kingres_cp.backup_repository WHERE id = $1 FOR UPDATE`, id))
	if err != nil {
		return r, err
	}
	// The switch is read here, in the transaction, and held with a shared lock until it ends: a switch-on that is written meanwhile waits for the delete, so the
	// repository cannot be the archive's after the check said that it was not.
	enabled, err := enabledShared(ctx, tx)
	if err != nil {
		return r, err
	}
	use, err := RepositoryUse(ctx, tx, id, enabled)
	if err != nil {
		return r, err
	}
	if len(use) > 0 {
		return r, &InUseError{Reasons: use}
	}
	for _, q := range []string{
		`DELETE FROM kingres_cp.backup_backup WHERE lineage_id IN (SELECT id FROM kingres_cp.backup_lineage WHERE repository_id = $1)`,
		`DELETE FROM kingres_cp.backup_lineage WHERE repository_id = $1`,
		`DELETE FROM kingres_cp.backup_run WHERE repository_id = $1`,
		`DELETE FROM kingres_cp.backup_repository WHERE id = $1`,
	} {
		if _, err := tx.Exec(ctx, q, id); err != nil {
			return r, err
		}
	}
	return r, nil
}
