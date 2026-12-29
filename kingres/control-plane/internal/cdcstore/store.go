// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package cdcstore reads and writes the records of phase 25 (migration 0061, design section 14): the sources, the mirrors, their tables, the journal and the cutover
// record. Every change of a mirror's state goes through cdcmirror.Apply inside the transaction that holds the row (SELECT ... FOR UPDATE), so two requests cannot both
// take an edge, and every answer that is a refusal carries the code of the design (an *Error). No record holds a secret: the source's secret is a slot of the shared
// credential store and the record keeps its id and generation.
package cdcstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnaming"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// NameRE is the shape of the name of a source and of a mirror; the tables of both have it as a CHECK, so a name outside it is refused here with a 400 and never reaches
// the table, which would answer with an error of PostgreSQL.
var NameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// Records opens a transaction on the system database (the same shape as livetransfer.Records).
type Records struct {
	Run func(ctx context.Context, f func(tx pgx.Tx) error) error
}

// Error is a refusal with the code of the REST answer.
type Error = cdcmirror.Error

// Codes the store adds to those of cdcmirror.
const (
	CodeNotFound    = "not_found"
	CodeSourceInUse = "source_in_use"
	CodeDuplicate   = "conflict"
	CodeBadInput    = "bad_request"
)

func refuse(code, detail string) error { return &Error{Code: code, Detail: detail} }

// The six kinds of source.
var kinds = map[string]bool{"postgres": true, "mysql": true, "mariadb": true, "sqlserver": true, "oracle": true, "db2": true}

// Actor is who asks (for created_by and the journal).
type Actor struct {
	Name string
	OID  int64
}

// Source is a source record without a secret.
type Source struct {
	ID               int64      `json:"sourceId"`
	Name             string     `json:"name"`
	Kind             string     `json:"kind"`
	Host             string     `json:"host"`
	Port             int        `json:"port"`
	Database         string     `json:"database"`
	Container        string     `json:"container,omitempty"`
	Instance         string     `json:"instance,omitempty"`
	User             string     `json:"user"`
	SSLMode          string     `json:"sslMode"`
	CADigest         string     `json:"caDigest,omitempty"`
	HasSecret        bool       `json:"hasPassword"`
	SecretID         string     `json:"-"`
	SecretGeneration int64      `json:"-"`
	CreatedBy        string     `json:"createdBy"`
	CreatedAt        time.Time  `json:"createdAt"`
	LastTestAt       *time.Time `json:"lastTestAt,omitempty"`
	LastTestCode     string     `json:"lastTestCode,omitempty"`
	LastTestVersion  string     `json:"lastTestVersion,omitempty"`
}

// SourceInput is a create or an update of a source.
type SourceInput struct {
	Name      string
	Kind      string
	Host      string
	Port      int
	Database  string
	Container string
	Instance  string
	User      string
	SSLMode   string
	CADigest  string
	SecretID  string // the slot the caller put the secret in; "" keeps the current one on an update
}

func (in SourceInput) validate() error {
	switch {
	case !kinds[in.Kind]:
		return refuse(CodeBadInput, "kind must be one of postgres, mysql, mariadb, sqlserver, oracle, db2")
	case in.Host == "" || in.Database == "" || in.User == "":
		return refuse(CodeBadInput, "host, database and user are required")
	case in.Port < 1 || in.Port > 65535:
		return refuse(CodeBadInput, "port must be 1 to 65535")
	case in.SSLMode != "verify-full" && in.SSLMode != "verify-ca":
		return refuse(CodeBadInput, "sslMode must be verify-full or verify-ca")
	}
	return nil
}

const sourceCols = `source_id, name, kind, host, port, database_name, coalesce(container_name,''), coalesce(instance_name,''), user_name, sslmode, coalesce(ca_digest,''),
	secret_id IS NOT NULL, coalesce(secret_id,''), secret_generation, created_by, created_at, last_test_at, coalesce(last_test_code,''), coalesce(last_test_version,'')`

func scanSource(r pgx.Row) (Source, error) {
	var s Source
	err := r.Scan(&s.ID, &s.Name, &s.Kind, &s.Host, &s.Port, &s.Database, &s.Container, &s.Instance, &s.User, &s.SSLMode, &s.CADigest, &s.HasSecret, &s.SecretID, &s.SecretGeneration,
		&s.CreatedBy, &s.CreatedAt, &s.LastTestAt, &s.LastTestCode, &s.LastTestVersion)
	return s, err
}

func notFound(err error, what string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return refuse(CodeNotFound, what)
	}
	return err
}

// CreateSource adds a source.
func (r Records) CreateSource(ctx context.Context, in SourceInput, who Actor) (Source, error) {
	if err := in.validate(); err != nil {
		return Source{}, err
	}
	var out Source
	err := r.Run(ctx, func(tx pgx.Tx) error {
		var err error
		out, err = InsertSourceTx(ctx, tx, in, who)
		return err
	})
	return out, err
}

// InsertSourceTx adds a source inside the caller's transaction (the service of the sources writes the secret under the same transaction, because the credential store asks
// the record for the binding).
func InsertSourceTx(ctx context.Context, tx pgx.Tx, in SourceInput, who Actor) (Source, error) {
	if err := in.validate(); err != nil {
		return Source{}, err
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.cdc_source WHERE name = $1)`, in.Name).Scan(&exists); err != nil {
		return Source{}, err
	}
	if exists {
		return Source{}, refuse(CodeDuplicate, "a source of this name exists")
	}
	return scanSource(tx.QueryRow(ctx, `INSERT INTO kingres_cp.cdc_source (name, kind, host, port, database_name, container_name, instance_name, user_name, sslmode, ca_digest, secret_id, created_by, created_by_oid)
		VALUES ($1,$2,$3,$4,$5,nullif($6,''),nullif($7,''),$8,$9,nullif($10,''),nullif($11,''),$12,$13) RETURNING `+sourceCols,
		in.Name, in.Kind, in.Host, in.Port, in.Database, in.Container, in.Instance, in.User, in.SSLMode, in.CADigest, in.SecretID, who.Name, who.OID))
}

// SetSourceSecretTx records the secret that the credential store now holds for a source (its id and generation).
func SetSourceSecretTx(ctx context.Context, tx pgx.Tx, id int64, secretID string, generation int64) (Source, error) {
	return scanSource(tx.QueryRow(ctx, `UPDATE kingres_cp.cdc_source SET secret_id = $2, secret_generation = $3 WHERE source_id = $1 RETURNING `+sourceCols, id, secretID, generation))
}

// LockSourceTx reads a source and holds its row until the transaction ends.
func LockSourceTx(ctx context.Context, tx pgx.Tx, id int64) (Source, error) {
	s, err := scanSource(tx.QueryRow(ctx, `SELECT `+sourceCols+` FROM kingres_cp.cdc_source WHERE source_id = $1 FOR UPDATE`, id))
	return s, notFound(err, "there is no such source")
}

// UpdateSourceTx changes a source's members inside the caller's transaction. The secret columns are not touched (SetSourceSecretTx does that).
func UpdateSourceTx(ctx context.Context, tx pgx.Tx, id int64, in SourceInput) (Source, error) {
	if err := in.validate(); err != nil {
		return Source{}, err
	}
	return scanSource(tx.QueryRow(ctx, `UPDATE kingres_cp.cdc_source SET kind = $2, host = $3, port = $4, database_name = $5, container_name = nullif($6,''), instance_name = nullif($7,''),
		user_name = $8, sslmode = $9, ca_digest = nullif($10,''), last_test_at = NULL, last_test_code = NULL, last_test_version = NULL WHERE source_id = $1 RETURNING `+sourceCols,
		id, in.Kind, in.Host, in.Port, in.Database, in.Container, in.Instance, in.User, in.SSLMode, in.CADigest))
}

// ListSources lists the sources by id.
func (r Records) ListSources(ctx context.Context) ([]Source, error) {
	var out []Source
	err := r.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+sourceCols+` FROM kingres_cp.cdc_source ORDER BY source_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			s, err := scanSource(rows)
			if err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	})
	return out, err
}

// GetSource reads one source.
func (r Records) GetSource(ctx context.Context, id int64) (Source, error) {
	var s Source
	err := r.Run(ctx, func(tx pgx.Tx) error {
		var err error
		s, err = scanSource(tx.QueryRow(ctx, `SELECT `+sourceCols+` FROM kingres_cp.cdc_source WHERE source_id = $1`, id))
		return notFound(err, "there is no such source")
	})
	return s, err
}

// UpdateSource changes a source. A change of the kind, host, port, user, database, container or instance needs a new secret (rule C12: the old one must not be sent to a
// new address): without one the answer is 422 secret_rebind_required.
func (r Records) UpdateSource(ctx context.Context, id int64, in SourceInput) (Source, error) {
	if err := in.validate(); err != nil {
		return Source{}, err
	}
	var out Source
	err := r.Run(ctx, func(tx pgx.Tx) error {
		cur, err := scanSource(tx.QueryRow(ctx, `SELECT `+sourceCols+` FROM kingres_cp.cdc_source WHERE source_id = $1 FOR UPDATE`, id))
		if err != nil {
			return notFound(err, "there is no such source")
		}
		moved := cur.Kind != in.Kind || cur.Host != in.Host || cur.Port != in.Port || cur.User != in.User || cur.Database != in.Database || cur.Container != in.Container || cur.Instance != in.Instance
		if moved && in.SecretID == "" {
			return refuse("secret_rebind_required", "the address or the account changed: send the secret again")
		}
		out, err = scanSource(tx.QueryRow(ctx, `UPDATE kingres_cp.cdc_source SET name = $2, kind = $3, host = $4, port = $5, database_name = $6, container_name = nullif($7,''), instance_name = nullif($8,''),
			user_name = $9, sslmode = $10, ca_digest = nullif($11,''), secret_id = coalesce(nullif($12,''), secret_id),
			secret_generation = secret_generation + CASE WHEN $12 <> '' THEN 1 ELSE 0 END WHERE source_id = $1 RETURNING `+sourceCols,
			id, in.Name, in.Kind, in.Host, in.Port, in.Database, in.Container, in.Instance, in.User, in.SSLMode, in.CADigest, in.SecretID))
		return err
	})
	return out, err
}

// DeleteSource removes a source that no mirror uses (409 source_in_use).
func (r Records) DeleteSource(ctx context.Context, id int64) (secretID string, err error) {
	err = r.Run(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT coalesce(secret_id,'') FROM kingres_cp.cdc_source WHERE source_id = $1 FOR UPDATE`, id).Scan(&secretID); err != nil {
			return notFound(err, "there is no such source")
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.cdc_mirror WHERE source_id = $1`, id).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return refuse(CodeSourceInUse, fmt.Sprintf("%d mirror(s) use this source", n))
		}
		_, err := tx.Exec(ctx, `DELETE FROM kingres_cp.cdc_source WHERE source_id = $1`, id)
		return err
	})
	return secretID, err
}

// RecordSourceTest stores the result of a test of a source.
func (r Records) RecordSourceTest(ctx context.Context, id int64, code, version string) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_source SET last_test_at = now(), last_test_code = nullif($2,''), last_test_version = nullif($3,'') WHERE source_id = $1`, id, code, version)
		return err
	})
}

// Mirror is a mirror record.
type Mirror struct {
	ID             int64           `json:"mirrorId"`
	Name           string          `json:"name"`
	SourceID       int64           `json:"sourceId"`
	Database       string          `json:"database"`
	State          string          `json:"state"`
	StateDetail    string          `json:"stateDetail,omitempty"`
	NameCase       string          `json:"nameCase"`
	OnTruncate     string          `json:"onTruncate"`
	OnBlockedTable string          `json:"onBlockedTable"`
	SnapshotMode   string          `json:"snapshotMode"`
	Options        json.RawMessage `json:"options"`
	Progress       json.RawMessage `json:"progress,omitempty"`
	// Preflight is the report of the last preflight (nil before the first).
	Preflight    json.RawMessage `json:"preflight,omitempty"`
	Term         int64           `json:"-"`
	RestoreEpoch int64           `json:"-"`
	// RecordSeq is the commit_seq of the progress row that the keeper last saw (kingres_cp.cdc_mirror.record_seq); the progress row of the target must never be behind it.
	RecordSeq int64      `json:"-"`
	CreatedBy string     `json:"createdBy"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
	StartedAt *time.Time `json:"startedAt,omitempty"`
	StoppedAt *time.Time `json:"stoppedAt,omitempty"`
	// NameTag and ReplicaID are the names at the source chosen when the mirror was made (kingres_cp.cdc_mirror.name_tag, replica_id); empty and 0 for a mirror made before 0.6.0, which keeps the old names.
	NameTag   string `json:"-"`
	ReplicaID int64  `json:"-"`
}

// MirrorInput is the request of createCdcMirror (the tables are added by AddTables).
type MirrorInput struct {
	Name           string
	SourceID       int64
	Database       string
	NameCase       string // lower (default) or exact
	OnTruncate     string // block (default, decision P25-6) or apply
	OnBlockedTable string // pause (default, P25-11) or skip
	SnapshotMode   string // auto (default), initial or incremental
	Options        json.RawMessage
}

func orDefault(v, d string, allowed ...string) (string, error) {
	if v == "" {
		return d, nil
	}
	for _, a := range allowed {
		if v == a {
			return v, nil
		}
	}
	return "", refuse(CodeBadInput, "the value "+v+" is not one of "+fmt.Sprint(allowed))
}

const mirrorCols = `mirror_id, name, source_id, database_name, state, coalesce(state_detail,''), name_case, on_truncate, on_blocked_table, snapshot_mode, options, progress, preflight, term, restore_epoch, record_seq,
	created_by, created_at, updated_at, started_at, stopped_at, coalesce(name_tag, ''), coalesce(replica_id, 0)`

func scanMirror(r pgx.Row) (Mirror, error) {
	var m Mirror
	err := r.Scan(&m.ID, &m.Name, &m.SourceID, &m.Database, &m.State, &m.StateDetail, &m.NameCase, &m.OnTruncate, &m.OnBlockedTable, &m.SnapshotMode, &m.Options, &m.Progress, &m.Preflight, &m.Term, &m.RestoreEpoch, &m.RecordSeq,
		&m.CreatedBy, &m.CreatedAt, &m.UpdatedAt, &m.StartedAt, &m.StoppedAt, &m.NameTag, &m.ReplicaID)
	if err == nil {
		cdcnaming.Remember(m.ID, m.NameTag, m.ReplicaID) // the names at the source are a stored fact of the mirror (ADR 0086)
	}
	return m, err
}

// CreateMirror adds a mirror in the state draft.
func (r Records) CreateMirror(ctx context.Context, in MirrorInput, who Actor) (Mirror, error) {
	var err error
	nc, err := orDefault(in.NameCase, "lower", "lower", "exact")
	if err != nil {
		return Mirror{}, err
	}
	ot, err := orDefault(in.OnTruncate, "block", "block", "apply")
	if err != nil {
		return Mirror{}, err
	}
	ob, err := orDefault(in.OnBlockedTable, "pause", "pause", "skip")
	if err != nil {
		return Mirror{}, err
	}
	sm, err := orDefault(in.SnapshotMode, "auto", "auto", "initial", "incremental")
	if err != nil {
		return Mirror{}, err
	}
	if in.Database == "" {
		return Mirror{}, refuse(CodeBadInput, "the target database is required")
	}
	opts := in.Options
	if len(opts) == 0 {
		opts = json.RawMessage(`{}`)
	}
	if err := cdcnaming.ValidTag(); err != nil {
		return Mirror{}, problem.New(problem.ServiceUnavailable, "The cluster id is not known yet, so the names of a new mirror at its source cannot be chosen. Try again in a moment.").WithRetryAfter(10)
	}
	var out Mirror
	err = r.Run(ctx, func(tx pgx.Tx) error {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.cdc_source WHERE source_id = $1)`, in.SourceID).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return refuse(CodeNotFound, "there is no such source")
		}
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.cdc_mirror WHERE name = $1)`, in.Name).Scan(&ok); err != nil {
			return err
		}
		if ok {
			return refuse(CodeDuplicate, "a mirror of this name exists")
		}
		var e error
		out, e = scanMirror(tx.QueryRow(ctx, `INSERT INTO kingres_cp.cdc_mirror (name, source_id, database_name, state, name_case, on_truncate, on_blocked_table, snapshot_mode, options, created_by, created_by_oid)
			VALUES ($1,$2,$3,'draft',$4,$5,$6,$7,$8,$9,$10) RETURNING `+mirrorCols, in.Name, in.SourceID, in.Database, nc, ot, ob, sm, opts, who.Name, who.OID))
		if e != nil {
			return e
		}
		// the names at the source are chosen here and stored in the same transaction; with no cluster id the mirror is not made
		tag, replica, e := cdcnaming.NewNames(out.ID)
		if e != nil {
			return problem.New(problem.ServiceUnavailable, "The cluster id is not known yet, so the names of a new mirror at its source cannot be chosen. Try again in a moment.").WithRetryAfter(10)
		}
		if tag != "" {
			if _, e := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror SET name_tag = $2, replica_id = $3 WHERE mirror_id = $1`, out.ID, tag, replica); e != nil {
				return e
			}
			out.NameTag, out.ReplicaID = tag, replica
			cdcnaming.Remember(out.ID, tag, replica)
		}
		return nil
	})
	return out, err
}

// ListMirrors lists the mirrors by id.
func (r Records) ListMirrors(ctx context.Context) ([]Mirror, error) {
	var out []Mirror
	err := r.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+mirrorCols+` FROM kingres_cp.cdc_mirror ORDER BY mirror_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			m, err := scanMirror(rows)
			if err != nil {
				return err
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	return out, err
}

// GetMirror reads one mirror.
func (r Records) GetMirror(ctx context.Context, id int64) (Mirror, error) {
	var m Mirror
	err := r.Run(ctx, func(tx pgx.Tx) error {
		var err error
		m, err = scanMirror(tx.QueryRow(ctx, `SELECT `+mirrorCols+` FROM kingres_cp.cdc_mirror WHERE mirror_id = $1`, id))
		return notFound(err, "there is no such mirror")
	})
	return m, err
}

// lock reads a mirror's row for update.
func lock(ctx context.Context, tx pgx.Tx, id int64) (Mirror, error) {
	m, err := scanMirror(tx.QueryRow(ctx, `SELECT `+mirrorCols+` FROM kingres_cp.cdc_mirror WHERE mirror_id = $1 FOR UPDATE`, id))
	return m, notFound(err, "there is no such mirror")
}

func journal(ctx context.Context, tx pgx.Tx, id int64, code, table string, detail any) error {
	var d []byte
	if detail != nil {
		var err error
		if d, err = json.Marshal(detail); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.cdc_mirror_event (mirror_id, code, table_ref, detail) VALUES ($1, $2, nullif($3,''), $4)`, id, code, table, d)
	return err
}

// Transition takes the edge a request names (cdcmirror.Apply, so the cutover rules come first), writes the new state and journals it. detail is the code and short
// sentence of the new state, "" to clear it.
func (r Records) Transition(ctx context.Context, id int64, req cdcmirror.Request, detail string) (Mirror, error) {
	var out Mirror
	err := r.Run(ctx, func(tx pgx.Tx) error {
		m, err := lock(ctx, tx, id)
		if err != nil {
			return err
		}
		next, err := cdcmirror.Apply(cdcmirror.State(m.State), req)
		if err != nil {
			return err
		}
		out, err = scanMirror(tx.QueryRow(ctx, `UPDATE kingres_cp.cdc_mirror SET state = $2, state_detail = nullif($3,''), updated_at = now(),
			started_at = CASE WHEN started_at IS NULL AND $2 IN ('preparing','snapshotting','streaming') THEN now() ELSE started_at END,
			stopped_at = CASE WHEN $2 IN ('stopped','finished') THEN now() ELSE stopped_at END WHERE mirror_id = $1 RETURNING `+mirrorCols, id, string(next), detail))
		if err != nil {
			return err
		}
		return journal(ctx, tx, id, "state_"+string(next), "", map[string]string{"from": m.State, "request": string(req)})
	})
	return out, err
}

// DeleteMirror removes a mirror record where the lifecycle allows it (deleteCdcMirror: draft, ready, failed, finished; the cutover rules answer first).
func (r Records) DeleteMirror(ctx context.Context, id int64) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		m, err := lock(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := cdcmirror.Apply(cdcmirror.State(m.State), cdcmirror.ReqDelete); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM kingres_cp.cdc_mirror WHERE mirror_id = $1`, id)
		return err
	})
}

// TableSettings is one per-table override in updateCdcMirrorSettings.
type TableSettings struct {
	Schema     string
	Table      string
	OnTruncate string // inherit, block or apply
}

// SettingsChange is what changed, for the audit record (old and new values, section 21).
type SettingsChange struct {
	Scope string // "mirror" or "schema.table"
	Old   string
	New   string
}

// UpdateSettings is updateCdcMirrorSettings: onTruncate of the mirror and the overrides of tables, while the state allows (409 settings_not_applicable). It returns the
// changes (empty when nothing changed) for the audit.
func (r Records) UpdateSettings(ctx context.Context, id int64, onTruncate string, tables []TableSettings) (Mirror, []SettingsChange, error) {
	return r.UpdateSettingsBy(ctx, id, onTruncate, tables, "")
}

// UpdateSettingsBy is UpdateSettings with the name of the actor in the journal entry (the console shows who changed the setting and when).
func (r Records) UpdateSettingsBy(ctx context.Context, id int64, onTruncate string, tables []TableSettings, by string) (Mirror, []SettingsChange, error) {
	var out Mirror
	var changes []SettingsChange
	if onTruncate != "" && onTruncate != "block" && onTruncate != "apply" {
		return out, nil, refuse(CodeBadInput, "onTruncate must be block or apply")
	}
	for _, t := range tables {
		if t.OnTruncate != "inherit" && t.OnTruncate != "block" && t.OnTruncate != "apply" {
			return out, nil, refuse(CodeBadInput, "a table's onTruncate must be inherit, block or apply")
		}
	}
	err := r.Run(ctx, func(tx pgx.Tx) error {
		m, err := lock(ctx, tx, id)
		if err != nil {
			return err
		}
		if !cdcmirror.SettingsApplicable(cdcmirror.State(m.State)) {
			return refuse(cdcmirror.CodeSettingsNotApplic, "the mirror is "+m.State)
		}
		if onTruncate != "" && onTruncate != m.OnTruncate {
			changes = append(changes, SettingsChange{Scope: "mirror", Old: m.OnTruncate, New: onTruncate})
			if _, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror SET on_truncate = $2, updated_at = now() WHERE mirror_id = $1`, id, onTruncate); err != nil {
				return err
			}
		}
		for _, t := range tables {
			var old *string
			if err := tx.QueryRow(ctx, `SELECT on_truncate FROM kingres_cp.cdc_mirror_table WHERE mirror_id = $1 AND source_schema = $2 AND source_table = $3 FOR UPDATE`, id, t.Schema, t.Table).Scan(&old); err != nil {
				return notFound(err, "there is no table "+t.Schema+"."+t.Table+" in this mirror")
			}
			was := "inherit"
			if old != nil {
				was = *old
			}
			if was == t.OnTruncate {
				continue
			}
			changes = append(changes, SettingsChange{Scope: t.Schema + "." + t.Table, Old: was, New: t.OnTruncate})
			if _, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror_table SET on_truncate = CASE WHEN $4 = 'inherit' THEN NULL ELSE $4 END WHERE mirror_id = $1 AND source_schema = $2 AND source_table = $3`, id, t.Schema, t.Table, t.OnTruncate); err != nil {
				return err
			}
		}
		for _, c := range changes {
			if err := journal(ctx, tx, id, "settings_changed", c.Scope, map[string]string{"old": c.Old, "new": c.New, "by": by}); err != nil {
				return err
			}
		}
		out, err = scanMirror(tx.QueryRow(ctx, `SELECT `+mirrorCols+` FROM kingres_cp.cdc_mirror WHERE mirror_id = $1`, id))
		return err
	})
	return out, changes, err
}

// TableRecord is a table of a mirror.
type TableRecord struct {
	SourceSchema  string          `json:"sourceSchema"`
	SourceTable   string          `json:"sourceTable"`
	TargetSchema  string          `json:"targetSchema"`
	TargetTable   string          `json:"targetTable"`
	Kind          string          `json:"kind"`
	Distribution  json.RawMessage `json:"distribution,omitempty"`
	State         string          `json:"state"`
	InsertOnly    bool            `json:"insertOnly"`
	BlockedCode   string          `json:"blockedCode,omitempty"`
	SkippedEvents int64           `json:"skippedEvents"`
	OnTruncate    string          `json:"onTruncate"` // inherit, block or apply
	RowsCopied    int64           `json:"rowsCopied"`
	RowsApplied   int64           `json:"rowsApplied"`
	LastCode      string          `json:"lastCode,omitempty"`
	Columns       json.RawMessage `json:"columns,omitempty"`
}

// TableInput is a table added to a draft mirror.
type TableInput struct {
	SourceSchema, SourceTable, TargetSchema, TargetTable, Kind string
	Distribution                                               json.RawMessage
	Columns                                                    json.RawMessage
	StructureDigest                                            string
	InsertOnly                                                 bool
}

// AddTables sets the tables of a mirror that is draft or ready (replacing the earlier list).
func (r Records) AddTables(ctx context.Context, id int64, tables []TableInput) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		m, err := lock(ctx, tx, id)
		if err != nil {
			return err
		}
		if !cdcmirror.OtherSettingsApplicable(cdcmirror.State(m.State)) || m.State == "paused" {
			return refuse(cdcmirror.CodeMirrorActive, "the tables of a "+m.State+" mirror cannot be replaced")
		}
		if _, err := tx.Exec(ctx, `DELETE FROM kingres_cp.cdc_mirror_table WHERE mirror_id = $1`, id); err != nil {
			return err
		}
		for _, t := range tables {
			cols := t.Columns
			if len(cols) == 0 {
				cols = json.RawMessage(`[]`)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO kingres_cp.cdc_mirror_table (mirror_id, source_schema, source_table, target_schema, target_table, kind, distribution, state, columns, structure_digest, insert_only)
				VALUES ($1,$2,$3,$4,$5,$6,$7,'pending',$8,$9,$10)`, id, t.SourceSchema, t.SourceTable, t.TargetSchema, t.TargetTable, t.Kind, nullJSON(t.Distribution), cols, t.StructureDigest, t.InsertOnly); err != nil {
				return err
			}
		}
		return nil
	})
}

func nullJSON(b json.RawMessage) any {
	if len(b) == 0 {
		return nil
	}
	return []byte(b)
}

// ListTables lists the tables of a mirror.
func (r Records) ListTables(ctx context.Context, id int64) ([]TableRecord, error) {
	var out []TableRecord
	err := r.Run(ctx, func(tx pgx.Tx) error {
		if _, err := scanMirror(tx.QueryRow(ctx, `SELECT `+mirrorCols+` FROM kingres_cp.cdc_mirror WHERE mirror_id = $1`, id)); err != nil {
			return notFound(err, "there is no such mirror")
		}
		rows, err := tx.Query(ctx, `SELECT source_schema, source_table, target_schema, target_table, kind, distribution, state, insert_only, coalesce(blocked_code,''), skipped_events,
				coalesce(on_truncate,'inherit'), rows_copied, rows_applied, coalesce(last_code,'') FROM kingres_cp.cdc_mirror_table WHERE mirror_id = $1 ORDER BY source_schema, source_table`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t TableRecord
			if err := rows.Scan(&t.SourceSchema, &t.SourceTable, &t.TargetSchema, &t.TargetTable, &t.Kind, &t.Distribution, &t.State, &t.InsertOnly, &t.BlockedCode, &t.SkippedEvents, &t.OnTruncate,
				&t.RowsCopied, &t.RowsApplied, &t.LastCode); err != nil {
				return err
			}
			out = append(out, t)
		}
		return rows.Err()
	})
	return out, err
}

func tableForUpdate(ctx context.Context, tx pgx.Tx, id int64, schema, table string) (TableRecord, error) {
	var t TableRecord
	err := tx.QueryRow(ctx, `SELECT source_schema, source_table, target_schema, target_table, kind, state, coalesce(blocked_code,''), skipped_events
		FROM kingres_cp.cdc_mirror_table WHERE mirror_id = $1 AND source_schema = $2 AND source_table = $3 FOR UPDATE`, id, schema, table).
		Scan(&t.SourceSchema, &t.SourceTable, &t.TargetSchema, &t.TargetTable, &t.Kind, &t.State, &t.BlockedCode, &t.SkippedEvents)
	return t, notFound(err, "there is no such table in this mirror")
}

func asTable(t TableRecord) cdcmirror.Table {
	return cdcmirror.Table{Name: t.SourceSchema + "." + t.SourceTable, State: cdcmirror.TableState(t.State), SkippedEvents: t.SkippedEvents}
}

// RetryTable is retryCdcTable (cdcmirror.RetryCheck): the table goes back to pending, with its blocked code cleared.
func (r Records) RetryTable(ctx context.Context, id int64, schema, table string) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		t, err := tableForUpdate(ctx, tx, id, schema, table)
		if err != nil {
			return err
		}
		if err := cdcmirror.RetryCheck(asTable(t)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror_table SET state = 'pending', blocked_code = NULL, blocked_at = NULL, last_code = NULL, structure_digest = '', columns = '[]'::jsonb WHERE mirror_id = $1 AND source_schema = $2 AND source_table = $3`, id, schema, table); err != nil {
			return err
		}
		return journal(ctx, tx, id, "table_retried", schema+"."+table, nil)
	})
}

// ExcludeTable stops mirroring one table (excludeCdcTable): its state is excluded.
func (r Records) ExcludeTable(ctx context.Context, id int64, schema, table string) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		t, err := tableForUpdate(ctx, tx, id, schema, table)
		if err != nil {
			return err
		}
		if t.State == "excluded" || t.State == "released" {
			return refuse(cdcmirror.CodeInvalidState, "the table is "+t.State)
		}
		if _, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror_table SET state = 'excluded' WHERE mirror_id = $1 AND source_schema = $2 AND source_table = $3`, id, schema, table); err != nil {
			return err
		}
		return journal(ctx, tx, id, "table_excluded", schema+"."+table, nil)
	})
}

// ApproveTruncate is applyCdcTruncate (cdcmirror.ApplyTruncateCheck): the one-shot approval is recorded at the position where the table was blocked; the keeper then
// resumes the mirror.
func (r Records) ApproveTruncate(ctx context.Context, id int64, schema, table string) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		t, err := tableForUpdate(ctx, tx, id, schema, table)
		if err != nil {
			return err
		}
		if err := cdcmirror.ApplyTruncateCheck(asTable(t), t.BlockedCode); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror_table SET truncate_approved = coalesce(blocked_at, '{}'::jsonb) WHERE mirror_id = $1 AND source_schema = $2 AND source_table = $3`, id, schema, table); err != nil {
			return err
		}
		return journal(ctx, tx, id, "truncate_apply_approved", schema+"."+table, nil)
	})
}

// Event is a journal entry.
type Event struct {
	ID    int64           `json:"eventId"`
	At    time.Time       `json:"at"`
	Code  string          `json:"code"`
	Table string          `json:"table,omitempty"`
	Info  json.RawMessage `json:"detail,omitempty"`
}

// AppendEvent adds a journal entry (the detail is bounded by the caller).
func (r Records) AppendEvent(ctx context.Context, id int64, code, table string, detail any) error {
	return r.Run(ctx, func(tx pgx.Tx) error { return journal(ctx, tx, id, code, table, detail) })
}

// HasEvent says whether the journal of the mirror has an entry with the code.
func (r Records) HasEvent(ctx context.Context, id int64, code string) (has bool, err error) {
	err = r.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.cdc_mirror_event WHERE mirror_id = $1 AND code = $2)`, id, code).Scan(&has)
	})
	return has, err
}

// ListEvents returns up to limit entries older than before (0: the newest), newest first.
func (r Records) ListEvents(ctx context.Context, id int64, before int64, limit int) ([]Event, error) {
	if limit < 1 || limit > 500 {
		limit = 100
	}
	var out []Event
	err := r.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT event_id, at, code, coalesce(table_ref,''), detail FROM kingres_cp.cdc_mirror_event WHERE mirror_id = $1 AND ($2 = 0 OR event_id < $2) ORDER BY event_id DESC LIMIT $3`, id, before, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e Event
			if err := rows.Scan(&e.ID, &e.At, &e.Code, &e.Table, &e.Info); err != nil {
				return err
			}
			out = append(out, e)
		}
		return rows.Err()
	})
	return out, err
}
