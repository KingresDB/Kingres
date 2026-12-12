// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package transferconn

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// Open makes one connection to the other server of a connection with its secrets: the address rule first, the TLS settings of the connection, the password only
// through SCRAM (require_auth, V-S4 of the credential store), and the dial of the guard, so that the connection goes to the address that was checked. The error is a
// *livetransfer.TargetError with a code and nothing else. The caller closes the connection.
func (g *Guard) Open(ctx context.Context, c Connection, s Secrets, timeout time.Duration, params map[string]string) (*pgx.Conn, error) {
	cfg, timeout, err := g.config(ctx, c, s, timeout, params)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, &livetransfer.TargetError{Code: classifyError(err)}
	}
	return conn, nil
}

// OpenReplication is Open for a replication connection (replication=database), which is how the main slot and the temporary slots of the copy are made and read.
// The caller closes it.
func (g *Guard) OpenReplication(ctx context.Context, c Connection, s Secrets, timeout time.Duration, params map[string]string) (*pgconn.PgConn, error) {
	p := map[string]string{"replication": "database", "TimeZone": "UTC", "DateStyle": "ISO", "extra_float_digits": "3", "bytea_output": "hex"}
	for k, v := range params {
		p[k] = v
	}
	cfg, timeout, err := g.config(ctx, c, s, timeout, p)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := pgconn.ConnectConfig(ctx, &cfg.Config)
	if err != nil {
		return nil, &livetransfer.TargetError{Code: classifyError(err)}
	}
	return conn, nil
}

func (g *Guard) config(ctx context.Context, c Connection, s Secrets, timeout time.Duration, params map[string]string) (*pgx.ConnConfig, time.Duration, error) {
	if _, err := g.Check(ctx, c.Host); err != nil {
		if _, ok := IsRefused(err); ok {
			return nil, 0, &livetransfer.TargetError{Code: CodeAddressRefused}
		}
		return nil, 0, &livetransfer.TargetError{Code: CodeUnreachable}
	}
	tcfg, err := tlsConfig(c, s)
	if err != nil {
		return nil, 0, &livetransfer.TargetError{Code: CodeTLSFailed}
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	// the host, the user and the database are given to the config as fields, never in a string that could be printed; the string holds no password (G2)
	dsn, err := pgconninfo.Format(pgconninfo.Pair{Key: "host", Value: "x"}, pgconninfo.Pair{Key: "port", Value: strconv.Itoa(c.Port)}, pgconninfo.Pair{Key: "dbname", Value: "x"}, pgconninfo.Pair{Key: "user", Value: "x"})
	if err != nil {
		return nil, 0, &livetransfer.TargetError{Code: CodeUnreachable}
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, 0, &livetransfer.TargetError{Code: CodeUnreachable}
	}
	cfg.Host, cfg.Port, cfg.Database, cfg.User = c.Host, uint16(c.Port), c.Database, c.User
	if pw := s[SecretPassword]; len(pw) > 0 {
		cfg.Password = string(pw)
		cfg.RequireAuth = "scram-sha-256"
	}
	cfg.TLSConfig = tcfg
	cfg.Fallbacks = nil
	cfg.DialFunc = g.DialContext
	cfg.ConnectTimeout = timeout
	cfg.RuntimeParams = map[string]string{}
	for k, v := range params {
		cfg.RuntimeParams[k] = v
	}
	return cfg, timeout, nil
}

func targetErr(err error) error {
	if err == nil {
		return nil
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return &livetransfer.TargetError{Code: pe.Code}
	}
	var te *livetransfer.TargetError
	if errors.As(err, &te) {
		return te
	}
	return &livetransfer.TargetError{Code: classifyError(err)}
}

// Target is the adapter of the other server of a push (livetransfer.Target): the saved connection, its secrets and the guard. The statements of the transfer run on one
// session that is opened at the first use; **a statement that carries the replication password never does: ExecSecret opens a connection of its own for it, runs the
// session settings and the statement on that same connection, and closes it before it returns** (G5 of the credential store design; L2 of the review). Every error is a
// code. Close ends the session.
type Target struct {
	Guard   *Guard
	Conn    Connection
	Secrets Secrets
	Timeout time.Duration

	mu   sync.Mutex
	conn *pgx.Conn
}

var _ livetransfer.Target = (*Target)(nil)

// session returns the open session, making it when there is none.
func (t *Target) session(ctx context.Context) (*pgx.Conn, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.conn != nil && !t.conn.IsClosed() {
		return t.conn, nil
	}
	c, err := t.Guard.Open(ctx, t.Conn, t.Secrets, t.Timeout, sessionParams("kingres-transfer"))
	if err != nil {
		return nil, err
	}
	t.conn = c
	return c, nil
}

// Close ends the session; a Target that was never used closes nothing.
func (t *Target) Close(ctx context.Context) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.conn != nil {
		_ = t.conn.Close(ctx)
		t.conn = nil
	}
}

// Exec implements livetransfer.Target.
func (t *Target) Exec(ctx context.Context, st livetransfer.Stmt) error {
	c, err := t.session(ctx)
	if err != nil {
		return err
	}
	_, err = c.Exec(ctx, st.SQL, st.Args...)
	return targetErr(err)
}

// ExecSecret implements livetransfer.Target: a connection of its own, never the session and never a pool, closed before it returns.
func (t *Target) ExecSecret(ctx context.Context, session []livetransfer.Stmt, st livetransfer.Stmt) error {
	c, err := t.Guard.Open(ctx, t.Conn, t.Secrets, t.Timeout, sessionParams("kingres-transfer-secret"))
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	for _, s := range session {
		if _, err := c.Exec(ctx, s.SQL, s.Args...); err != nil {
			return targetErr(err)
		}
	}
	_, err = c.Exec(ctx, st.SQL, st.Args...)
	return targetErr(err)
}

// QueryOID implements livetransfer.Target.
func (t *Target) QueryOID(ctx context.Context, st livetransfer.Stmt) (uint32, error) {
	c, err := t.session(ctx)
	if err != nil {
		return 0, err
	}
	var oid int64
	err = c.QueryRow(ctx, st.SQL, st.Args...).Scan(&oid)
	return uint32(oid), targetErr(err)
}

// QueryText implements livetransfer.Target.
func (t *Target) QueryText(ctx context.Context, st livetransfer.Stmt) (string, error) {
	c, err := t.session(ctx)
	if err != nil {
		return "", err
	}
	var s *string
	err = c.QueryRow(ctx, st.SQL, st.Args...).Scan(&s)
	if err != nil || s == nil {
		return "", targetErr(err)
	}
	return *s, nil
}

// TableStates implements livetransfer.Target.
func (t *Target) TableStates(ctx context.Context, id livetransfer.Identity) ([]livetransfer.TableState, error) {
	prefix, err := livetransfer.SubscriptionPrefix(id)
	if err != nil {
		return nil, err
	}
	c, err := t.session(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := c.Query(ctx, livetransfer.TableStatesSQL, prefix)
	if err != nil {
		return nil, targetErr(err)
	}
	defer rows.Close()
	var out []livetransfer.TableState
	for rows.Next() {
		var s, n, st, sub string
		if err := rows.Scan(&s, &n, &st, &sub); err != nil {
			return nil, targetErr(err)
		}
		if ts, ok := livetransfer.TableStateOf(id, s, n, st, sub); ok {
			out = append(out, ts)
		}
	}
	return out, targetErr(rows.Err())
}

// Count implements livetransfer.Target.
func (t *Target) Count(ctx context.Context, tb livetransfer.Table) (int64, error) {
	c, err := t.session(ctx)
	if err != nil {
		return 0, err
	}
	var n int64
	err = c.QueryRow(ctx, fmt.Sprintf("SELECT count(*) FROM %s.%s", pgx.Identifier{tb.Schema}.Sanitize(), pgx.Identifier{tb.Name}.Sanitize())).Scan(&n)
	return n, targetErr(err)
}

// Exists implements livetransfer.Target: a subscription by name, or a table by schema-qualified name with its comment (the marker).
func (t *Target) Exists(ctx context.Context, kind, name string) (bool, string, error) {
	c, err := t.session(ctx)
	if err != nil {
		return false, "", err
	}
	switch kind {
	case livetransfer.KindSubscription:
		var n int
		err := c.QueryRow(ctx, "SELECT count(*) FROM pg_subscription WHERE subname = $1", name).Scan(&n)
		return n > 0, "", targetErr(err)
	case livetransfer.KindTable:
		var found bool
		var comment *string
		if err := c.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL, obj_description(to_regclass($1), 'pg_class')", name).Scan(&found, &comment); err != nil {
			return false, "", targetErr(err)
		}
		if comment == nil {
			return found, "", nil
		}
		return found, *comment, nil
	case livetransfer.KindSequence, livetransfer.KindType, livetransfer.KindDomain:
		schema, n, _ := strings.Cut(name, ".")
		q, err := sqlx.QualifiedIdent(schema, n)
		if err != nil {
			return false, "", err
		}
		sql := "SELECT to_regclass($1) IS NOT NULL, obj_description(to_regclass($1), 'pg_class')"
		if kind != livetransfer.KindSequence {
			sql = "SELECT to_regtype($1) IS NOT NULL, obj_description(to_regtype($1), 'pg_type')"
		}
		var found bool
		var comment *string
		if err := c.QueryRow(ctx, sql, q.String()).Scan(&found, &comment); err != nil {
			return false, "", targetErr(err)
		}
		if comment == nil {
			return found, "", nil
		}
		return found, *comment, nil
	}
	return false, "", nil
}

// TableSequences implements livetransfer.Target.
func (t *Target) TableSequences(ctx context.Context, tables []string) ([]string, error) {
	c, err := t.session(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := c.Query(ctx, livetransfer.TableSequencesSQL, tables)
	if err != nil {
		return nil, targetErr(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, targetErr(err)
		}
		out = append(out, n)
	}
	return out, targetErr(rows.Err())
}

// Sequences implements livetransfer.Target.
func (t *Target) Sequences(ctx context.Context, names []string) ([]livetransfer.SequenceState, error) {
	c, err := t.session(ctx)
	if err != nil {
		return nil, err
	}
	rows := func(ctx context.Context, sql string, args ...any) ([][]string, error) {
		r, err := c.Query(ctx, sql, args...)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		var out [][]string
		for r.Next() {
			vals, err := r.Values()
			if err != nil {
				return nil, err
			}
			row := make([]string, len(vals))
			for k, v := range vals {
				if str, ok := v.(string); ok {
					row[k] = str
				} else if v != nil {
					row[k] = fmt.Sprint(v)
				}
			}
			out = append(out, row)
		}
		return out, r.Err()
	}
	out := make([]livetransfer.SequenceState, 0, len(names))
	for _, n := range names {
		st, err := livetransfer.ReadSequence(ctx, n, rows)
		if err != nil {
			return nil, targetErr(err)
		}
		out = append(out, st)
	}
	return out, nil
}

// sessionParams are the settings of every session on the other server (review F6). The statements of the structure are text of this cluster's dump, joined into one
// command: with standard_conforming_strings off on the login's role a backslash in a literal would be read differently by the server than by the tokenizer that checked
// the text, and the statements run with the login's rights. The search path holds nothing but the catalogue (every name of the structure is qualified) and no statement
// may run for ever.
func sessionParams(application string) map[string]string {
	return map[string]string{
		"application_name":            application,
		"standard_conforming_strings": "on",
		"search_path":                 "pg_catalog",
		"statement_timeout":           "300000",
	}
}
