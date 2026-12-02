// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package transferconn

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// SecretStore keeps the secrets of the connections: the shared credential store of the cluster (sealed under the passphrase file of
// each server, rule R4). The store is built by phase 16 and is not in this tree yet; the service takes it as an interface so that
// nothing here depends on how it seals. A cluster without it passes NoStore.
type SecretStore interface {
	// SealedEverywhere reports whether every server of the cluster holds a passphrase file, so that a secret is never written in clear.
	SealedEverywhere(ctx context.Context) (bool, error)
	// Put stores the secrets under id (a new id, or a new generation of an existing one) and returns the generation.
	Put(ctx context.Context, id string, s Secrets) (generation int64, err error)
	// Get returns the secrets of id.
	Get(ctx context.Context, id string) (Secrets, error)
	// Delete removes the secrets of id on every server; removing what is not there is not an error.
	Delete(ctx context.Context, id string) error
}

// NoStore is the store of a cluster that has no credential store: it never seals, so no connection can be saved and nothing is stored.
type NoStore struct{}

// SealedEverywhere implements SecretStore.
func (NoStore) SealedEverywhere(context.Context) (bool, error) { return false, nil }

var errNoStore = errors.New("transferconn: there is no credential store")

// Put implements SecretStore.
func (NoStore) Put(context.Context, string, Secrets) (int64, error) { return 0, errNoStore }

// Get implements SecretStore.
func (NoStore) Get(context.Context, string) (Secrets, error) { return nil, errNoStore }

// Delete implements SecretStore.
func (NoStore) Delete(context.Context, string) error { return nil }

// Actor is the role that makes a change, by name and by OID (a role that was dropped and made again under the same name has another
// OID and does not inherit the record).
type Actor struct {
	Name string
	OID  int64
}

// Service is the store of the connection records and of their secrets.
type Service struct {
	Records livetransfer.Records
	Store   SecretStore
	Guard   *Guard
}

func newSecretID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "lt-conn-" + hex.EncodeToString(b[:]), nil
}

const connColumns = `connection_id, name, purpose, single_use, host, port, database_name, user_name, sslmode, has_password, has_client_cert,
	coalesce(ca_digest, ''), created_by, created_at, updated_at, last_test_at, last_test_code, last_test_version, last_used_at`

func scanConn(row pgx.Row) (Connection, error) {
	var c Connection
	err := row.Scan(&c.ID, &c.Name, &c.Purpose, &c.SingleUse, &c.Host, &c.Port, &c.Database, &c.User, &c.SSLMode, &c.HasPassword, &c.HasClientCertificate,
		&c.RootCertificateDigest, &c.CreatedBy, &c.CreatedAt, &c.UpdatedAt, &c.LastTestAt, &c.LastTestCode, &c.LastTestVersion, &c.LastUsedAt)
	return c, err
}

func notFound(id int64) error {
	return problem.New(problem.NotFound, fmt.Sprintf("There is no connection %d.", id))
}

// checkAddress applies the rule R3 to the host of a connection, as an answer of the contract.
func (s *Service) checkAddress(ctx context.Context, host string) error {
	if _, err := s.Guard.Check(ctx, host); err != nil {
		if r, ok := IsRefused(err); ok {
			return problem.New(problem.AddressRefused, "The cluster does not connect to this address ("+r.Reason+").")
		}
		return err
	}
	return nil
}

func (s *Service) needSeal(ctx context.Context) error {
	ok, err := s.Store.SealedEverywhere(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return problem.New(problem.CredentialSealUnavailable,
			"Every server of the cluster needs a passphrase file before the login of another server can be stored: without one it would be written in clear.")
	}
	return nil
}

// Create validates a request, checks the address and the seal, stores the secrets, then the record. A failure after the secrets were
// stored removes them again; no row ever names secrets that were not stored.
func (s *Service) Create(ctx context.Context, by Actor, in Input) (Connection, error) {
	if errs := in.Validate(true); len(errs) > 0 {
		return Connection{}, problem.Validation("The connection is not valid.", errs...)
	}
	if err := s.checkAddress(ctx, in.Host); err != nil {
		return Connection{}, err
	}
	if err := s.needSeal(ctx); err != nil {
		return Connection{}, err
	}
	id, err := newSecretID()
	if err != nil {
		return Connection{}, err
	}
	gen, err := s.Store.Put(ctx, id, in.Secrets)
	if err != nil {
		return Connection{}, err
	}
	var out Connection
	err = s.Records.Run(ctx, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `INSERT INTO kingres_cp.transfer_connection
			(name, purpose, single_use, host, port, database_name, user_name, sslmode, ca_digest, secret_id, secret_generation, has_password, has_client_cert, created_by, created_by_oid)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NULLIF($9, ''), $10, $11, $12, $13, $14, $15) RETURNING `+connColumns,
			in.Name, in.Purpose, in.SingleUse, in.Host, in.Port, in.Database, in.User, in.SSLMode, RootDigest(in.Secrets[SecretRootCertificate]),
			id, gen, len(in.Secrets[SecretPassword]) > 0, len(in.Secrets[SecretClientCertificate]) > 0, by.Name, by.OID)
		var e error
		out, e = scanConn(row)
		return e
	})
	if err != nil {
		_ = s.Store.Delete(context.WithoutCancel(ctx), id)
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return Connection{}, problem.New(problem.AlreadyExists, "A connection of this name exists.")
		}
		return Connection{}, err
	}
	return out, nil
}

// Get returns one connection.
func (s *Service) Get(ctx context.Context, id int64) (Connection, error) {
	var out Connection
	err := s.Records.Run(ctx, func(tx pgx.Tx) error {
		var e error
		out, e = scanConn(tx.QueryRow(ctx, `SELECT `+connColumns+` FROM kingres_cp.transfer_connection WHERE connection_id = $1`, id))
		return e
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Connection{}, notFound(id)
	}
	return out, err
}

// List returns the connections by name.
func (s *Service) List(ctx context.Context) ([]Connection, error) {
	var out []Connection
	err := s.Records.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+connColumns+` FROM kingres_cp.transfer_connection ORDER BY name`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			c, err := scanConn(rows)
			if err != nil {
				return err
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

// lockedRow is a connection as it is while its row is locked, with what the record does not show: the sealed file, its generation, and
// the time of the last change that a test must not write over.
type lockedRow struct {
	Connection
	secretID   string
	generation int64
}

const lockedColumns = `connection_id, name, purpose, single_use, host, port, database_name, user_name, sslmode, has_password, has_client_cert,
	coalesce(ca_digest, ''), created_by, created_at, updated_at, last_test_at, last_test_code, last_test_version, last_used_at, coalesce(secret_id, ''), secret_generation`

func scanLocked(row pgx.Row) (lockedRow, error) {
	var l lockedRow
	err := row.Scan(&l.ID, &l.Name, &l.Purpose, &l.SingleUse, &l.Host, &l.Port, &l.Database, &l.User, &l.SSLMode, &l.HasPassword, &l.HasClientCertificate,
		&l.RootCertificateDigest, &l.CreatedBy, &l.CreatedAt, &l.UpdatedAt, &l.LastTestAt, &l.LastTestCode, &l.LastTestVersion, &l.LastUsedAt, &l.secretID, &l.generation)
	return l, err
}

// lock reads the row of a connection and holds it until the transaction ends: an update, a delete and another update of the same
// connection wait for each other, and every call that touches the store of the secrets does it under this lock.
func lock(ctx context.Context, tx pgx.Tx, id int64) (lockedRow, error) {
	l, err := scanLocked(tx.QueryRow(ctx, `SELECT `+lockedColumns+` FROM kingres_cp.transfer_connection WHERE connection_id = $1 FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return l, notFound(id)
	}
	return l, err
}

// Changed names what an update changed (members, never values), for the audit event.
type Changed []string

// Update changes the fields that are given and replaces the secrets that are given (the others stay). The purpose cannot change: a
// source and a target are two different logins. A change of the host or the port is checked like a new address, a change of the host, the
// port or the user needs the login again (reenter_secret), and any change of a secret needs the seal like a new connection does.
//
// The whole update is one transaction that holds the row: a delete and another update wait for it, so none of them can write a sealed
// secret for a row that is gone, or lose a rotation. The secret is written last and put back as it was when the row cannot be written, so
// a failure leaves the old login in place. An update that gives nothing is refused, and one that changes nothing keeps the last test.
func (s *Service) Update(ctx context.Context, id int64, in Input) (Connection, Changed, error) {
	if in.Purpose != "" {
		return Connection{}, nil, problem.Validation("The connection is not valid.", fieldErr("/purpose", "cannot be changed: make another connection", "immutable"))
	}
	if in.Name != "" {
		return Connection{}, nil, problem.Validation("The connection is not valid.", fieldErr("/name", "cannot be changed: make another connection", "immutable"))
	}
	if in.Host == "" && in.Port == 0 && in.Database == "" && in.User == "" && in.SSLMode == "" && len(in.Secrets) == 0 {
		return Connection{}, nil, problem.Validation("The connection is not valid.", fieldErr("/", "at least one member is required", "required"))
	}
	if errs := in.Validate(false); len(errs) > 0 {
		return Connection{}, nil, problem.Validation("The connection is not valid.", errs...)
	}
	var out Connection
	var changed Changed
	var restore func()
	err := s.Records.Run(ctx, func(tx pgx.Tx) error {
		restore = nil
		cur, err := lock(ctx, tx, id)
		if err != nil {
			return err
		}
		host := cur.Host
		if in.Host != "" {
			host = in.Host
		}
		if in.Host != "" || in.Port != 0 {
			if err := s.checkAddress(ctx, host); err != nil {
				return err
			}
		}
		// A stored login must not be sent to another server by a change of where it goes: when the host, the port or the user changes, the
		// password (or the certificate with its key) is given again in the same request, and so is the root certificate that was pinned.
		moved := (in.Host != "" && in.Host != cur.Host) || (in.Port != 0 && in.Port != cur.Port) || (in.User != "" && in.User != cur.User)
		if moved {
			_, pw := in.Secrets[SecretPassword]
			_, cert := in.Secrets[SecretClientCertificate]
			_, key := in.Secrets[SecretClientKey]
			if !pw && !(cert && key) {
				return problem.Validation("The connection is not valid.", fieldErr("/password", "the host, the port or the user changed: give the password, or the certificate with its key, again", "reenter_secret"))
			}
			if _, root := in.Secrets[SecretRootCertificate]; cur.RootCertificateDigest != "" && !root {
				return problem.Validation("The connection is not valid.", fieldErr("/rootCertificate", "the host, the port or the user changed: give the pinned root certificate again", "reenter_secret"))
			}
		}
		merged := Secrets(nil)
		var gen int64
		if len(in.Secrets) > 0 {
			if err := s.needSeal(ctx); err != nil {
				return err
			}
			old, err := s.Store.Get(ctx, cur.secretID)
			haveOld := err == nil
			if err != nil {
				if !moved {
					return problem.New(problem.ServiceUnavailable, "The stored login of this connection cannot be read on this server.").WithRetryAfter(5)
				}
				old = Secrets{} // a login that goes elsewhere takes nothing of the old one, so an unreadable one is not needed
			}
			merged = Secrets{}
			if !moved { // a login that goes to another place takes nothing of the old one with it
				for k, v := range old {
					merged[k] = v
				}
			}
			for k, v := range in.Secrets {
				merged[k] = v
			}
			_, pw := merged[SecretPassword]
			cert, hasCert := merged[SecretClientCertificate]
			key, hasKey := merged[SecretClientKey]
			if !pw && !(hasCert && hasKey) {
				return problem.Validation("The connection is not valid.", fieldErr("/password", "a password, or a client certificate with its key, is required", "required"))
			}
			if hasCert && hasKey {
				if _, err := tls.X509KeyPair(cert, key); err != nil {
					return problem.Validation("The connection is not valid.", fieldErr("/clientCertificate", "the certificate does not match the key that is stored with it: give both", "mismatch"))
				}
			}
			if gen, err = s.Store.Put(ctx, cur.secretID, merged); err != nil {
				return err
			}
			if gen <= cur.generation {
				// Another writer has been at the store: put back what was there and say so.
				if haveOld {
					_, _ = s.Store.Put(context.WithoutCancel(ctx), cur.secretID, old)
				}
				return problem.New(problem.Conflict, "The stored login of this connection was changed by another request. Read it again and retry.")
			}
			if haveOld {
				restore = func() { _, _ = s.Store.Put(context.WithoutCancel(ctx), cur.secretID, old) }
			}
		}
		changed = changedMembers(cur, in)
		if len(changed) == 0 {
			out = cur.Connection
			return nil
		}
		set := len(in.Secrets) > 0
		row := tx.QueryRow(ctx, `UPDATE kingres_cp.transfer_connection SET
				host = coalesce(NULLIF($2, ''), host), port = coalesce(NULLIF($3, 0), port),
				database_name = coalesce(NULLIF($4, ''), database_name), user_name = coalesce(NULLIF($5, ''), user_name),
				sslmode = coalesce(NULLIF($6, ''), sslmode),
				secret_generation = CASE WHEN $7 THEN $8 ELSE secret_generation END,
				has_password = CASE WHEN $7 THEN $9 ELSE has_password END, has_client_cert = CASE WHEN $7 THEN $10 ELSE has_client_cert END,
				ca_digest = CASE WHEN $7 THEN NULLIF($11, '') ELSE ca_digest END,
				last_test_at = NULL, last_test_code = NULL, last_test_version = NULL, updated_at = now()
			WHERE connection_id = $1 RETURNING `+connColumns,
			id, in.Host, in.Port, in.Database, in.User, in.SSLMode, set, gen,
			len(merged[SecretPassword]) > 0, len(merged[SecretClientCertificate]) > 0, RootDigest(merged[SecretRootCertificate]))
		out, err = scanConn(row)
		return err
	})
	if err != nil {
		if restore != nil {
			restore() // the row was not written (or not committed): the old login stays
		}
		return Connection{}, nil, err
	}
	return out, changed, nil
}

// changedMembers lists the members that an update really changes, by name.
func changedMembers(cur lockedRow, in Input) Changed {
	var c Changed
	add := func(name string, differs bool) {
		if differs {
			c = append(c, name)
		}
	}
	add("host", in.Host != "" && in.Host != cur.Host)
	add("port", in.Port != 0 && in.Port != cur.Port)
	add("databaseName", in.Database != "" && in.Database != cur.Database)
	add("userName", in.User != "" && in.User != cur.User)
	add("sslmode", in.SSLMode != "" && in.SSLMode != cur.SSLMode)
	for _, k := range []string{SecretPassword, SecretClientKey, SecretClientCertificate, SecretRootCertificate} {
		add(k, len(in.Secrets[k]) > 0)
	}
	return c
}

// Delete removes a connection and its secrets. It is refused while an active transfer uses it (409 connection_in_use; the foreign key
// of the table is what makes that true whatever the code does). The records of ended transfers that named it lose the name. The row is
// held, the secret is removed under the hold and before the commit: a failure of the store leaves the row, and a commit that fails after
// the secret went leaves a connection without a password, which a test reports and an update repairs.
func (s *Service) Delete(ctx context.Context, id int64) error {
	return s.Records.Run(ctx, func(tx pgx.Tx) error {
		cur, err := lock(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET connection_id = NULL WHERE connection_id = $1 AND state = ANY ($2)`, id, livetransfer.EndStates); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM kingres_cp.transfer_connection WHERE connection_id = $1`, id); err != nil {
			var pe *pgconn.PgError
			if errors.As(err, &pe) && pe.Code == "23503" {
				return problem.New(problem.ConnectionInUse, "An active transfer uses this connection.")
			}
			return err
		}
		if cur.secretID != "" {
			return s.Store.Delete(ctx, cur.secretID)
		}
		return nil
	})
}

// RecordTest keeps the result of a test of the connection: a code of the contract and the version that the test saw, never a text of the
// other server.
func (s *Service) RecordTest(ctx context.Context, id int64, code string, version int) error {
	return s.Records.Run(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE kingres_cp.transfer_connection SET last_test_at = now(), last_test_code = $2, last_test_version = NULLIF($3, 0) WHERE connection_id = $1`, id, code, version)
		if err == nil && tag.RowsAffected() == 0 {
			return notFound(id)
		}
		return err
	})
}

// Test runs the probe of a connection with the secrets of the store and keeps the code that it found (and the version that it saw) in the
// record. A test that finds a fault is a result, not an error. It works from a snapshot of the row and writes its result only if the row
// is still the one that it read (the same generation of the secret and the same time of change): a connection that was changed or
// replaced while the probe ran gets no result of a test of something else. A row that is gone is 404.
func (s *Service) Test(ctx context.Context, id int64, timeout time.Duration) (ProbeResult, error) {
	var snap lockedRow
	if err := s.Records.Run(ctx, func(tx pgx.Tx) error {
		var err error
		snap, err = scanLocked(tx.QueryRow(ctx, `SELECT `+lockedColumns+` FROM kingres_cp.transfer_connection WHERE connection_id = $1`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound(id)
		}
		return err
	}); err != nil {
		return ProbeResult{}, err
	}
	sec, err := s.Store.Get(ctx, snap.secretID)
	if err != nil {
		// The error of the store is not shown: it can name a file or a key. A connection that was deleted meanwhile is 404.
		if _, gone := s.Get(ctx, id); gone != nil {
			return ProbeResult{}, gone
		}
		return ProbeResult{}, problem.New(problem.ServiceUnavailable, "The stored login of this connection cannot be read on this server.").WithRetryAfter(5)
	}
	res := s.Guard.Probe(ctx, snap.Connection, sec, timeout)
	err = s.Records.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.transfer_connection SET last_test_at = now(), last_test_code = $4, last_test_version = NULLIF($5, 0)
			WHERE connection_id = $1 AND secret_generation = $2 AND updated_at = $3`, id, snap.generation, snap.UpdatedAt, res.Code, res.Version)
		return err
	})
	if err != nil {
		return res, err
	}
	if _, gone := s.Get(ctx, id); gone != nil {
		return ProbeResult{}, gone
	}
	return res, nil
}
