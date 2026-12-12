// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package auth

import (
	"context"
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scram"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Errors returned by an Authenticator.
var (
	// ErrInvalidCredentials means PostgreSQL rejected the user name or the
	// password (or the role cannot log in). The two cases are not told apart.
	ErrInvalidCredentials = errors.New("invalid credentials")
	// ErrUnavailable means PostgreSQL could not be reached or failed.
	ErrUnavailable = errors.New("authentication backend unavailable")
	// ErrNoClusterRole means the password of the role was verified and the role is in no cluster role: it may not connect to the system database, so PostgreSQL
	// refused it after the password (42501). It is only returned once the password is proved, so it does not tell whether a role exists.
	ErrNoClusterRole = errors.New("the role has no cluster role")
)

// Authenticator verifies a PostgreSQL role and returns its cluster roles.
type Authenticator interface {
	// Authenticate returns the built-in cluster roles of the role, or
	// ErrInvalidCredentials or ErrUnavailable. The password is used for this
	// call only.
	Authenticate(ctx context.Context, username, password string) ([]string, error)
	// CurrentRoles tells, without a password, whether the role may still sign
	// in (ErrInvalidCredentials when it was dropped, can no longer log in or
	// has expired) and what its cluster roles are now.
	CurrentRoles(ctx context.Context, username string) ([]string, error)
}

// memberSQL lists the built-in cluster roles the current role is a member of,
// directly or through other roles. It walks pg_auth_members explicitly
// instead of using pg_has_role, because pg_has_role answers true for every
// role when the caller is a superuser, which would silently grant
// kingres_admin to superusers.
const memberSQL = `
WITH RECURSIVE m(roleid) AS (
    SELECT a.roleid FROM pg_auth_members a
    WHERE a.member = (SELECT oid FROM pg_roles WHERE rolname = current_user) AND a.inherit_option
  UNION
    SELECT a.roleid FROM pg_auth_members a JOIN m ON a.member = m.roleid WHERE a.inherit_option
)
SELECT r.rolname FROM pg_roles r
WHERE r.oid IN (SELECT roleid FROM m)
  AND r.rolname IN ('kingres_admin', 'kingres_ops', 'kingres_readonly', 'kingres_stats')`

// Postgres authenticates by opening a PostgreSQL connection as the role.
// Password verification is therefore done by PostgreSQL itself (SCRAM-SHA-256
// by the driver), with the server's pg_hba.conf and role attributes
// applying. kingresd never sees or stores a password hash.
type Postgres struct {
	mu      sync.RWMutex
	base    *pgx.ConnConfig
	timeout time.Duration
	// verifierSource reads stored password verifiers (see SetVerifierSource).
	verifierSource func(ctx context.Context, username string) (string, error)
	// Log receives the warning about a role that still uses MD5 (nil: the default logger); md5Warned remembers the roles that were warned about.
	Log        *slog.Logger
	md5Warned  sync.Map
	permWarned sync.Once
}

// NewPostgres builds an authenticator from the DSN of the local instance.
// Only host, port, database, TLS and similar settings of the DSN are used;
// its user and password are replaced by the credentials of each login.
func NewPostgres(dsn string, timeout time.Duration) (*Postgres, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		// The error of ParseConfig redacts the password.
		return nil, fmt.Errorf("parsing PostgreSQL DSN: %w", err)
	}
	return &Postgres{base: cfg, timeout: timeout}, nil
}

// SetDSN replaces the connection settings (host, port, database), for
// example after the control plane created the managed instance.
func (p *Postgres) SetDSN(dsn string) error {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return fmt.Errorf("parsing PostgreSQL DSN: %w", err)
	}
	p.mu.Lock()
	p.base = cfg
	p.mu.Unlock()
	return nil
}

func (p *Postgres) config() *pgx.ConnConfig {
	p.mu.RLock()
	defer p.mu.RUnlock()
	// The search path is fixed in the startup parameters (cluster.SafeSession): a database setting cannot change what the statements below resolve to.
	cfg := p.base.Copy()
	cluster.SafeSession(cfg)
	return cfg
}

// Authenticate implements Authenticator.
func (p *Postgres) Authenticate(ctx context.Context, username, password string) ([]string, error) {
	cfg := p.config()
	cfg.User = username
	// libpq folds the password with SASLprep before the SCRAM exchange and the client of pgx does not: without this a password with a compatibility character
	// (U+FB01, full-width digits) is refused by PostgreSQL for the right password.
	cfg.Password = scram.SASLprep(password)
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	cfg.RuntimeParams["application_name"] = "kingresd-login"

	cctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	conn, err := pgx.ConnectConfig(cctx, cfg)
	if err != nil {
		classified := classifyConnectError(err)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42501" && !p.noSource() {
			// The password was accepted by the rule (or the rule trusts the address) and the role may not connect to the system database, which only the cluster roles
			// may. A rule that trusts the address accepts any password, so the verifier decides: only a role that proves its password is told it has no cluster role.
			if verr := p.checkVerifier(cctx, username, password); verr != nil {
				return nil, verr
			}
			return nil, ErrNoClusterRole
		}
		return nil, classified
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	// The connection only proves that the first matching rule of pg_hba.conf accepted the password: for a rule by ldap or pam that is the password of the
	// directory or of the system, which must not sign a role in to the console (phase 16, decision Q6; security review of increment 11, M1). The console takes
	// the password of the role itself: it has to match the SCRAM verifier stored in PostgreSQL, and a role without one is refused like a wrong password.
	if err := p.checkVerifier(cctx, username, password); err != nil {
		return nil, err
	}
	rows, err := conn.Query(cctx, memberSQL, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		return nil, fmt.Errorf("%w: reading cluster roles: %w", ErrUnavailable, err)
	}
	roles, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("%w: reading cluster roles: %w", ErrUnavailable, err)
	}
	return Normalize(roles), nil
}

// checkVerifier returns ErrInvalidCredentials unless the role has a password verifier and password is the password it was made from. The verifier is a
// SCRAM-SHA-256 verifier, or an MD5 hash ("md5" and the hex of md5(password + role name)) of a role that was imported, restored or made before
// password_encryption was scram: refusing it would lock out an administrator after the upgrade, and the refusal would look like a wrong password (security
// review of increment 11, F2). A role that does not exist, cannot log in or has no verifier (a role of an external method) gets the same answer as a wrong
// password.
func (p *Postgres) checkVerifier(ctx context.Context, username, password string) error {
	stored, err := p.rawVerifier(ctx, username)
	if err != nil {
		// Without a verifier source the verifier is read with the connection of the DSN. A DSN role that may not read pg_authid (an external PostgreSQL that
		// kingresd does not manage: no service connection exists) cannot be asked: the check is skipped there, with a warning once, as the proof key is
		// (a managed instance always has the source, and then this is not reached).
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42501" && p.noSource() {
			p.permWarned.Do(func() {
				l := p.Log
				if l == nil {
					l = slog.Default()
				}
				l.Warn("the role of the DSN may not read the password verifiers (pg_authid): the console sign-in is checked by the connection only; this is an unmanaged PostgreSQL")
			})
			return nil
		}
		if errors.Is(err, scram.ErrNotSCRAM) {
			return ErrInvalidCredentials
		}
		return err
	}
	if isMD5Verifier(stored) {
		if !md5Matches(stored, username, password) {
			return ErrInvalidCredentials
		}
		if _, seen := p.md5Warned.LoadOrStore(username, true); !seen {
			l := p.Log
			if l == nil {
				l = slog.Default()
			}
			l.Warn("the role signed in to the console with a password stored as MD5; move it to SCRAM-SHA-256 (set the password again with password_encryption = scram-sha-256)", "role", username)
		}
		return nil
	}
	v, err := scram.Parse(stored)
	if err != nil {
		return ErrInvalidCredentials
	}
	key, err := v.ClientKey(password)
	if err != nil || subtle.ConstantTimeCompare(scram.Stored(key), v.StoredKey) != 1 {
		return ErrInvalidCredentials
	}
	return nil
}

// isMD5Verifier tells whether a stored password is an MD5 hash: "md5" and 32 hexadecimal digits.
func isMD5Verifier(s string) bool {
	if len(s) != 35 || s[:3] != "md5" {
		return false
	}
	_, err := hex.DecodeString(s[3:])
	return err == nil
}

// md5Matches checks the MD5 hash of PostgreSQL in constant time.
func md5Matches(stored, role, password string) bool {
	sum := md5.Sum([]byte(password + role)) //nolint:gosec // the stored form of an old PostgreSQL password, checked and never made here
	want := "md5" + hex.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(want), []byte(strings.ToLower(stored))) == 1
}

// classifyConnectError maps a connection failure to ErrInvalidCredentials
// when PostgreSQL rejected the login (SQLSTATE 28xxx: invalid authorization
// specification or invalid password) and to ErrUnavailable otherwise.
func classifyConnectError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		if len(pgErr.Code) >= 2 && pgErr.Code[:2] == "28" {
			return ErrInvalidCredentials
		}
		// 42501: the password was right and the role has no CONNECT on the system database, which only the cluster roles have (cluster.HardenSystemDatabase):
		// it cannot use the console, and the answer is the one for a wrong password.
		if pgErr.Code == "42501" {
			return ErrInvalidCredentials
		}
		// Too many connections for the role, database missing, and so on.
		return fmt.Errorf("%w: SQLSTATE %s", ErrUnavailable, pgErr.Code)
	}
	return fmt.Errorf("%w: %w", ErrUnavailable, err)
}

// currentSQL tells whether a role still exists, can log in and has not passed
// VALID UNTIL, and lists the cluster roles it is a member of now. It is run
// with the service connection: the answer reflects the catalog at this
// moment, not the moment of sign-in.
const currentSQL = `
WITH RECURSIVE me AS (
    SELECT oid FROM pg_catalog.pg_roles
    WHERE rolname = $1 AND rolcanlogin AND (rolvaliduntil IS NULL OR rolvaliduntil > now())),
m(roleid) AS (
    SELECT a.roleid FROM pg_catalog.pg_auth_members a WHERE a.member = (SELECT oid FROM me) AND a.inherit_option
  UNION
    SELECT a.roleid FROM pg_catalog.pg_auth_members a JOIN m ON a.member = m.roleid WHERE a.inherit_option)
SELECT (SELECT count(*) FROM me)::int,
       coalesce((SELECT array_agg(r.rolname::text) FROM pg_catalog.pg_roles r
                 WHERE r.oid IN (SELECT roleid FROM m)
                   AND r.rolname IN ('kingres_admin', 'kingres_ops', 'kingres_readonly', 'kingres_stats')), '{}')`

// CurrentRoles implements Authenticator: the role must exist, be able to log
// in and not be expired (otherwise ErrInvalidCredentials), and its cluster
// roles are derived again from pg_auth_members.
func (p *Postgres) CurrentRoles(ctx context.Context, username string) ([]string, error) {
	cfg := p.config()
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	cfg.RuntimeParams["application_name"] = "kingresd-session"
	cctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	conn, err := pgx.ConnectConfig(cctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var n int
	var roles []string
	if err := conn.QueryRow(cctx, currentSQL, username).Scan(&n, &roles); err != nil {
		return nil, fmt.Errorf("%w: reading the role: %w", ErrUnavailable, err)
	}
	if n == 0 {
		return nil, ErrInvalidCredentials
	}
	return Normalize(roles), nil
}

// noSource tells whether the authenticator reads verifiers with its own connection.
func (p *Postgres) noSource() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.verifierSource == nil
}
