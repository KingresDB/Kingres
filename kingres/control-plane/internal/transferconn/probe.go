// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package transferconn

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The codes of a test of a connection: the first check that fails, or ok. They are the whole of what a test says about the other server;
// the text of its errors is never kept, shown or logged (rule R4, DXR-03).
const (
	CodeOK                 = "ok"
	CodeAddressRefused     = "address_refused"
	CodeUnreachable        = "unreachable"
	CodeTLSFailed          = "tls_failed"
	CodeAuthFailed         = "auth_failed"
	CodeNoDatabase         = "no_database"
	CodeVersionUnsupported = "version_unsupported"
	CodeWalLevel           = "wal_level_not_logical"
	CodeRoleLacks          = "role_lacks_rights"
)

// The versions that each purpose supports: a source of 15 to 19 (T-c) and a push target of 16 to 19 (R-P24-2).
const (
	MinSourceVersion = 150000
	MinTargetVersion = 160000
	MaxVersion       = 199999
)

// Check is one step of a test, in the order that the test makes them.
type Check struct {
	Name string
	OK   bool
}

// ProbeResult is what a test found. Code is the first check that failed, or CodeOK; Version is server_version_num when the login worked.
type ProbeResult struct {
	Code    string
	Version int
	Checks  []Check
}

// Names of the checks, in order.
const (
	CheckAddress  = "address"
	CheckConnect  = "connect"
	CheckTLS      = "tls"
	CheckLogin    = "login"
	CheckDatabase = "database"
	CheckVersion  = "version"
	CheckWalLevel = "wal_level"
	CheckRole     = "role"
)

// tlsConfig builds the TLS settings of a connection. verify-full checks the name and the chain; verify-ca checks the chain only. The roots
// are the pinned root certificate, or those of the system when none is pinned. A client certificate is presented when there is one.
func tlsConfig(c Connection, s Secrets) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: c.Host}
	if root := s[SecretRootCertificate]; len(root) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(root) {
			return nil, errors.New("the root certificate holds no certificate")
		}
		cfg.RootCAs = pool
	}
	if cert, key := s[SecretClientCertificate], s[SecretClientKey]; len(cert) > 0 && len(key) > 0 {
		kp, err := tls.X509KeyPair(cert, key)
		if err != nil {
			return nil, errors.New("the client certificate does not match its key")
		}
		cfg.Certificates = []tls.Certificate{kp}
	}
	if c.SSLMode == SSLVerifyCA {
		// The chain is verified, the name is not: the standard check with the name left out.
		cfg.InsecureSkipVerify = true //nolint:gosec // the chain is verified below, which is what verify-ca means
		cfg.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("the server sent no certificate")
			}
			certs := make([]*x509.Certificate, 0, len(raw))
			for _, r := range raw {
				x, err := x509.ParseCertificate(r)
				if err != nil {
					return err
				}
				certs = append(certs, x)
			}
			inter := x509.NewCertPool()
			for _, x := range certs[1:] {
				inter.AddCert(x)
			}
			_, err := certs[0].Verify(x509.VerifyOptions{Roots: cfg.RootCAs, Intermediates: inter})
			return err
		}
	}
	return cfg, nil
}

// classify maps the error of a connection attempt to a code of the contract, by what kind of error it is and never by its text.
func classifyError(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch pe.Code {
		case "28P01", "28000":
			return CodeAuthFailed
		case "3D000":
			return CodeNoDatabase
		}
		return CodeUnreachable
	}
	if _, ok := IsRefused(err); ok {
		return CodeAddressRefused
	}
	var ua x509.UnknownAuthorityError
	var hn x509.HostnameError
	var ci x509.CertificateInvalidError
	var rh tls.RecordHeaderError
	var ce *tls.CertificateVerificationError
	if errors.As(err, &ua) || errors.As(err, &hn) || errors.As(err, &ci) || errors.As(err, &rh) || errors.As(err, &ce) {
		return CodeTLSFailed
	}
	// pgconn wraps a failed handshake and a server that does not offer TLS in errors of its own whose type is not exported.
	if m := err.Error(); strings.Contains(m, "tls error") || strings.Contains(m, "server refused TLS") || strings.Contains(m, "certificate") {
		return CodeTLSFailed
	}
	var ne net.Error
	if errors.As(err, &ne) || errors.Is(err, context.DeadlineExceeded) {
		return CodeUnreachable
	}
	return CodeUnreachable
}

// Probe tests a connection with its secrets: the address, the connection, TLS and the login, the database, the version of the server and,
// by purpose, the settings and the rights that a transfer needs. It makes one connection through the dial of the guard, with a time limit,
// in a session that cannot write (default_transaction_read_only), and closes it. Nothing is created on the other server.
func (g *Guard) Probe(ctx context.Context, c Connection, s Secrets, timeout time.Duration) ProbeResult {
	var res ProbeResult
	step := func(name string, ok bool) bool {
		res.Checks = append(res.Checks, Check{Name: name, OK: ok})
		return ok
	}
	fail := func(code string) ProbeResult {
		res.Code = code
		return res
	}
	if _, err := g.Check(ctx, c.Host); err != nil {
		step(CheckAddress, false)
		if _, ok := IsRefused(err); ok {
			return fail(CodeAddressRefused)
		}
		return fail(CodeUnreachable)
	}
	step(CheckAddress, true)
	tcfg, err := tlsConfig(c, s)
	if err != nil {
		step(CheckTLS, false)
		return fail(CodeTLSFailed)
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	dsn, err := pgconninfo.Format(pgconninfo.Pair{Key: "host", Value: "x"}, pgconninfo.Pair{Key: "port", Value: strconv.Itoa(c.Port)}, pgconninfo.Pair{Key: "dbname", Value: "x"}, pgconninfo.Pair{Key: "user", Value: "x"})
	if err != nil {
		return fail(CodeUnreachable)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return fail(CodeUnreachable)
	}
	cfg.Host, cfg.Port, cfg.Database, cfg.User = c.Host, uint16(c.Port), c.Database, c.User
	cfg.Password = string(s[SecretPassword])
	cfg.TLSConfig = tcfg
	cfg.Fallbacks = nil
	cfg.DialFunc = g.DialContext
	cfg.ConnectTimeout = timeout
	cfg.RuntimeParams = map[string]string{"application_name": "kingres-transfer-test", "default_transaction_read_only": "on", "statement_timeout": "10000"}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		switch code := classifyError(err); code {
		case CodeTLSFailed:
			step(CheckConnect, true)
			step(CheckTLS, false)
			return fail(code)
		case CodeAuthFailed:
			step(CheckConnect, true)
			step(CheckTLS, true)
			step(CheckLogin, false)
			return fail(code)
		case CodeNoDatabase:
			step(CheckConnect, true)
			step(CheckTLS, true)
			step(CheckLogin, true)
			step(CheckDatabase, false)
			return fail(code)
		default:
			step(CheckConnect, false)
			return fail(code)
		}
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	step(CheckConnect, true)
	step(CheckTLS, true)
	step(CheckLogin, true)
	step(CheckDatabase, true)
	var vnum string
	if err := conn.QueryRow(ctx, "SHOW server_version_num").Scan(&vnum); err != nil {
		return fail(CodeUnreachable)
	}
	res.Version, _ = strconv.Atoi(vnum)
	min := MinSourceVersion
	if c.Purpose == PurposeTarget {
		min = MinTargetVersion
	}
	if !step(CheckVersion, res.Version >= min && res.Version <= MaxVersion) {
		return fail(CodeVersionUnsupported)
	}
	var super, repl, create, subscribe bool
	if err := conn.QueryRow(ctx, `SELECT r.rolsuper, r.rolreplication, has_database_privilege(current_database(), 'CREATE') FROM pg_roles r WHERE r.rolname = current_user`).Scan(&super, &repl, &create); err != nil {
		return fail(CodeRoleLacks)
	}
	if c.Purpose == PurposeTarget {
		// The predefined role exists from PostgreSQL 16, which the version check has made sure of.
		if err := conn.QueryRow(ctx, `SELECT pg_has_role(current_user, 'pg_create_subscription', 'MEMBER')`).Scan(&subscribe); err != nil {
			return fail(CodeRoleLacks)
		}
	}
	if c.Purpose == PurposeSource {
		var wal string
		if err := conn.QueryRow(ctx, "SHOW wal_level").Scan(&wal); err != nil {
			return fail(CodeUnreachable)
		}
		if !step(CheckWalLevel, wal == "logical") {
			return fail(CodeWalLevel)
		}
		if !step(CheckRole, super || repl) {
			return fail(CodeRoleLacks)
		}
	} else if !step(CheckRole, super || (create && subscribe)) {
		return fail(CodeRoleLacks)
	}
	res.Code = CodeOK
	return res
}
