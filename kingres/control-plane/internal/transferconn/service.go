// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package transferconn

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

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
	// Check tries a new login on the other server before it replaces the old one (design 8.1 step 2 of the credential store: the connection test); nil: none.
	// A login that it refuses is not stored.
	Check func(ctx context.Context, c Connection, s Secrets) error
	// Pending is the list of secret ids that may exist without a row that names them (see SecretPending); the zero value keeps none.
	Pending livetransfer.SecretPending
	// Warn is told, by id only, of a secret that could not be removed and stays on the list for the sweep (nil: nobody).
	Warn func(msg, secretID string)
}

func (s *Service) warn(msg, id string) {
	if s.Warn != nil {
		s.Warn(msg, id)
	}
}

// retire removes a secret that no row names and takes it off the list; a removal that fails is told by id and left on the list for the sweep.
func (s *Service) retire(ctx context.Context, id string) {
	ctx = context.WithoutCancel(ctx)
	if err := s.Store.Remove(ctx, id); err != nil {
		s.warn("a secret that no row names could not be removed; it stays on the list for the sweep", id)
		return
	}
	if err := s.Pending.Clear(ctx, id); err != nil {
		s.warn("a removed secret could not be taken off the list", id)
	}
}

// WriteLimit bounds a write of a login: the transaction that holds the row, the writes to the servers and the check on the other server all end by then (the context is
// cancelled and the transaction rolls back). A secret id that is on the list of pending ids is therefore named by an uncommitted row for at most this long, and the sweep
// waits longer than a few times this before it removes an id that no committed row names (design section 27.9).
const WriteLimit = 3 * time.Minute

// Sweep removes the secrets that were entered before a write and that no row names, when they are older than d (design section 27.2).
func (s *Service) Sweep(ctx context.Context, d time.Duration) (removed int, failed []string, err error) {
	return livetransfer.SweepSecrets(ctx, s.Pending, d, func(ctx context.Context, e livetransfer.PendingSecret) error { return s.Store.Remove(ctx, e.ID) })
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

// needReady refuses a write while a server of the audience cannot hold or open a secret: the login would be written where it cannot be read, or not written
// there at all, and a new leader could not use it (rule R4 of the design; the store's kind of readiness, not a passphrase file).
func (s *Service) needReady(ctx context.Context) error {
	bad, err := s.Store.NotReady(ctx)
	if err != nil {
		return err
	}
	if len(bad) > 0 {
		return problem.New(problem.CredentialSealUnavailable,
			"Every server that can lead the cluster needs a readable key for the credential store before the login of another server can be stored. Not ready: "+strings.Join(bad, ", ")+".")
	}
	return nil
}

// Create validates a request, checks the address and the readiness of the store, writes the record and then the secrets under it (the store asks the record for the
// binding, so the record comes first, in the same transaction). A failure removes the secrets again and the transaction removes the record; no row ever names
// secrets that were not stored.
func (s *Service) Create(ctx context.Context, by Actor, in Input) (Connection, error) {
	if errs := in.Validate(true); len(errs) > 0 {
		return Connection{}, problem.Validation("The connection is not valid.", errs...)
	}
	if err := s.checkAddress(ctx, in.Host); err != nil {
		return Connection{}, err
	}
	if err := s.needReady(ctx); err != nil {
		return Connection{}, err
	}
	ctx, cancelWrite := context.WithTimeout(ctx, WriteLimit)
	defer cancelWrite()
	secretID, err := secretstore.NewID()
	if err != nil {
		return Connection{}, err
	}
	// The id is on the list, committed, before the secret is written: whatever happens next, a secret that no row names is found by the sweep.
	if err := s.Pending.Mark(ctx, secretID, secretstore.KindTransferConnection); err != nil {
		return Connection{}, err
	}
	var out Connection
	err = s.Records.Run(ctx, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `INSERT INTO kingres_cp.transfer_connection
			(name, purpose, single_use, host, port, database_name, user_name, sslmode, ca_digest, has_password, has_client_cert, created_by, created_by_oid)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NULLIF($9, ''), $10, $11, $12, $13) RETURNING `+connColumns,
			in.Name, in.Purpose, in.SingleUse, in.Host, in.Port, in.Database, in.User, in.SSLMode, RootDigest(in.Secrets[SecretRootCertificate]),
			len(in.Secrets[SecretPassword]) > 0, len(in.Secrets[SecretClientCertificate]) > 0, by.Name, by.OID)
		c, e := scanConn(row)
		if e != nil {
			return e
		}
		w, e := s.Store.Write(ctx, Write{ID: secretID, Owner: c.ID, Binding: BindingOf(c), Secrets: in.Secrets, Actor: by.Name})
		if e != nil {
			return StoreProblem(e)
		}
		out, e = scanConn(tx.QueryRow(ctx, `UPDATE kingres_cp.transfer_connection SET secret_id = $2, secret_generation = $3 WHERE connection_id = $1 RETURNING `+connColumns,
			c.ID, w.ID, w.Generation))
		return e
	})
	if err != nil {
		s.retire(ctx, secretID)
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return Connection{}, problem.New(problem.AlreadyExists, "A connection of this name exists.")
		}
		return Connection{}, err
	}
	if err := s.Pending.Clear(ctx, secretID); err != nil {
		s.warn("a secret that a row names could not be taken off the list; the sweep takes it off", secretID)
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
// port or the user needs the login again (reenter_secret), and any change of a secret needs the store to be ready like a new connection does.
//
// A secret is bound to the place it may be sent to (the binding: purpose, host, port, database, user, TLS mode, pinned root certificate) and never changes its
// binding. A change of any of those members is therefore a new secret under a new id: the old values are read here, merged with what is given and written
// as the new secret, the row names the new id, and the old secret is removed after the row is committed. A change of the values only is a new generation of the
// same secret, tried on the other server first when Check is set; the old values stay in force when the try is refused.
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
	// A change of the binding needs a new secret, whose id is on the list (committed) before it is written. Whether it is one is read before the row is locked and read
	// again under the lock; when the row changed in between, the attempt is made again.
	for attempt := 0; ; attempt++ {
		pre, err := s.Get(ctx, id)
		if err != nil {
			return Connection{}, nil, err
		}
		reserved, preOld := "", ""
		if next, _ := nextOf(pre, in); !sameBinding(BindingOf(pre), BindingOf(next)) {
			if reserved, err = secretstore.NewID(); err != nil {
				return Connection{}, nil, err
			}
			if err := s.Pending.Mark(ctx, reserved, secretstore.KindTransferConnection); err != nil {
				return Connection{}, nil, err
			}
			// The old secret is on the list too, before the row commits: from the commit on no row names it, and a crash after the commit must not leave it unlisted. While a
			// row still names it the sweep only takes it off the list.
			if preOld, err = s.secretIDOf(ctx, id); err != nil {
				return Connection{}, nil, err
			}
			if preOld != "" {
				if err := s.Pending.Mark(ctx, preOld, secretstore.KindTransferConnection); err != nil {
					return Connection{}, nil, err
				}
			}
		}
		out, changed, err := s.update(ctx, id, in, reserved, preOld)
		if errors.Is(err, errUpdateRetry) && attempt < 3 {
			if reserved != "" {
				_ = s.Pending.Clear(ctx, reserved)
			}
			continue
		}
		if errors.Is(err, errUpdateRetry) {
			return Connection{}, nil, problem.New(problem.Conflict, "The connection was changed by another request. Read it again and retry.")
		}
		return out, changed, err
	}
}

var errUpdateRetry = errors.New("transferconn: the row changed between the two readings")

// nextOf is the connection as the row will say it after the update, and whether the login goes to another place (the host, the port or the user changes).
func nextOf(cur Connection, in Input) (next Connection, moved bool) {
	moved = (in.Host != "" && in.Host != cur.Host) || (in.Port != 0 && in.Port != cur.Port) || (in.User != "" && in.User != cur.User)
	next = cur
	if in.Host != "" {
		next.Host = in.Host
	}
	if in.Port != 0 {
		next.Port = in.Port
	}
	if in.Database != "" {
		next.Database = in.Database
	}
	if in.User != "" {
		next.User = in.User
	}
	if in.SSLMode != "" {
		next.SSLMode = in.SSLMode
	}
	if root := in.Secrets[SecretRootCertificate]; len(root) > 0 {
		next.RootCertificateDigest = RootDigest(root)
	} else if moved {
		next.RootCertificateDigest = "" // a login that goes elsewhere takes no pinned certificate of the old place with it
	}
	return next, moved
}

// update is one attempt of Update. reserved is the id of the new secret when the binding changes (and empty when it does not).
func (s *Service) update(ctx context.Context, id int64, in Input, reserved, preOld string) (Connection, Changed, error) {
	ctx, cancelWrite := context.WithTimeout(ctx, WriteLimit)
	defer cancelWrite()
	var out Connection
	var changed Changed
	var restore func()
	var newID, oldID string // a new secret that must go when the row is not written, and the old one that goes when it is
	err := s.Records.Run(ctx, func(tx pgx.Tx) error {
		restore, newID, oldID = nil, "", ""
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
		// What the row will say after the update, and so what the secret is bound to.
		next, _ := nextOf(cur.Connection, in)
		curBinding, nextBinding := BindingOf(cur.Connection), BindingOf(next)
		rebind := !sameBinding(curBinding, nextBinding)
		if rebind != (reserved != "") || (rebind && cur.secretID != preOld) {
			return errUpdateRetry
		}
		given := len(in.Secrets) > 0
		merged := Secrets(nil)
		var written Written
		if given || rebind {
			if err := s.needReady(ctx); err != nil {
				return err
			}
			var old Secrets
			haveOld := false
			var oldErr error
			if cur.secretID != "" {
				old, oldErr = s.Store.Read(ctx, cur.secretID, curBinding)
				haveOld = oldErr == nil
			} else {
				oldErr = errors.New("no secret")
			}
			// A login that cannot be read (the store was restored, the key is gone) is entered again: what is given replaces it, and nothing of it is carried over. That
			// needs the whole login in the request, and the pinned root certificate again when one is pinned (the record keeps only its digest). Without a login in the
			// request there is nothing to put in its place, and the answer says that the stored one cannot be read.
			fresh := moved || !haveOld
			if !haveOld && !moved {
				if !given {
					return StoreProblem(errOrMissing(oldErr))
				}
				if _, root := in.Secrets[SecretRootCertificate]; cur.RootCertificateDigest != "" && !root {
					return problem.Validation("The connection is not valid.", fieldErr("/rootCertificate", "the stored login cannot be read: give the pinned root certificate again with the password", "reenter_secret"))
				}
			}
			merged = Secrets{}
			if !fresh { // a login that goes to another place, or that cannot be read, takes nothing of the old one with it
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
			w := Write{Owner: cur.ID, Binding: nextBinding, Secrets: merged, Actor: in.Actor}
			w.ID = cur.secretID
			if rebind {
				w.ID, newID = reserved, reserved
			}
			if given && s.Check != nil {
				w.Check = func(ctx context.Context, sec Secrets) error { return s.Check(ctx, next, sec) }
			}
			written, err = s.Store.Write(ctx, w)
			if err != nil {
				return StoreProblem(err)
			}
			if rebind {
				oldID = cur.secretID
			} else if haveOld {
				restore = func() {
					_, _ = s.Store.Write(context.WithoutCancel(ctx), Write{ID: cur.secretID, Owner: cur.ID, Binding: curBinding, Secrets: old})
				}
			}
		}
		changed = changedMembers(cur, in)
		if len(changed) == 0 {
			out = cur.Connection
			return nil
		}
		set := written.ID != ""
		row := tx.QueryRow(ctx, `UPDATE kingres_cp.transfer_connection SET
				host = coalesce(NULLIF($2, ''), host), port = coalesce(NULLIF($3, 0), port),
				database_name = coalesce(NULLIF($4, ''), database_name), user_name = coalesce(NULLIF($5, ''), user_name),
				sslmode = coalesce(NULLIF($6, ''), sslmode),
				secret_id = CASE WHEN $7 THEN $8 ELSE secret_id END,
				secret_generation = CASE WHEN $7 THEN $9 ELSE secret_generation END,
				has_password = CASE WHEN $7 THEN $10 ELSE has_password END, has_client_cert = CASE WHEN $7 THEN $11 ELSE has_client_cert END,
				ca_digest = CASE WHEN $7 THEN NULLIF($12, '') ELSE ca_digest END,
				last_test_at = NULL, last_test_code = NULL, last_test_version = NULL, updated_at = now()
			WHERE connection_id = $1 RETURNING `+connColumns,
			id, in.Host, in.Port, in.Database, in.User, in.SSLMode, set, written.ID, written.Generation,
			len(merged[SecretPassword]) > 0, len(merged[SecretClientCertificate]) > 0, next.RootCertificateDigest)
		out, err = scanConn(row)
		return err
	})
	if err != nil {
		if restore != nil {
			restore() // the row was not written (or not committed): the old login stays
		}
		if newID != "" {
			s.retire(ctx, newID) // the new secret has no row
		}
		return Connection{}, nil, err
	}
	if newID != "" {
		if err := s.Pending.Clear(ctx, newID); err != nil {
			s.warn("a secret that a row names could not be taken off the list; the sweep takes it off", newID)
		}
	}
	if oldID != "" && oldID != newID {
		// the row names the new secret now: the old one goes (it has been on the list since before the commit)
		s.retire(ctx, oldID)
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
			// the row is gone in this transaction: the store must not count it as a reference to the secret that goes with it
			return StoreProblem(s.Store.Remove(withOwnerDeleting(ctx, id), cur.secretID))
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
	sec, err := s.Store.Read(ctx, snap.secretID, BindingOf(snap.Connection))
	if err != nil {
		// The error of the store is not shown: it can name a file or a key. A connection that was deleted meanwhile is 404.
		if _, gone := s.Get(ctx, id); gone != nil {
			return ProbeResult{}, gone
		}
		return ProbeResult{}, StoreProblem(err)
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

// Use is the read of a transfer: the connection as its row says now and its secrets, opened on this server for exactly that row (the binding of the sealed file
// is compared with the row, so a row that was edited outside the console cannot send the stored login to another place). The time of the use is kept for the
// alert of an unused login. A secret that cannot be opened is the answer of StoreProblem, which a transfer reports as credential_missing.
func (s *Service) Use(ctx context.Context, id int64) (Connection, Secrets, error) {
	return s.use(ctx, id, true)
}

// Peek is Use that only looks: the binding is checked and the secrets are opened, nothing is written (no time of use) and nothing else is connected to. A transfer that
// was paused for its secret is taken back by this look, and the full Use happens when its run really resumes.
func (s *Service) Peek(ctx context.Context, id int64) (Connection, Secrets, error) {
	return s.use(ctx, id, false)
}

func (s *Service) secretIDOf(ctx context.Context, id int64) (string, error) {
	var out string
	err := s.Records.Run(ctx, func(tx pgx.Tx) error {
		l, err := scanLocked(tx.QueryRow(ctx, `SELECT `+lockedColumns+` FROM kingres_cp.transfer_connection WHERE connection_id = $1`, id))
		out = l.secretID
		return err
	})
	return out, err
}

func (s *Service) use(ctx context.Context, id int64, touch bool) (Connection, Secrets, error) {
	var snap lockedRow
	if err := s.Records.Run(ctx, func(tx pgx.Tx) error {
		var err error
		snap, err = scanLocked(tx.QueryRow(ctx, `SELECT `+lockedColumns+` FROM kingres_cp.transfer_connection WHERE connection_id = $1`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound(id)
		}
		return err
	}); err != nil {
		return Connection{}, nil, err
	}
	if snap.secretID == "" {
		return Connection{}, nil, fmt.Errorf("%w: %w", livetransfer.ErrCredentialMissing, problem.New(problem.ServiceUnavailable, "This connection holds no stored login.").WithRetryAfter(5))
	}
	sec, err := s.Store.Read(ctx, snap.secretID, BindingOf(snap.Connection))
	if err != nil {
		return Connection{}, nil, usable(err)
	}
	if !touch {
		return snap.Connection, sec, nil
	}
	err = s.Records.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.transfer_connection SET last_used_at = now() WHERE connection_id = $1`, id)
		return err
	})
	return snap.Connection, sec, err
}

// usable is the error of a use that could not open its secret: the answer of the contract, with the reason that a transfer pauses for (credential_missing or
// binding_mismatch) in the chain.
func usable(err error) error {
	p := StoreProblem(err)
	c := livetransfer.ClassifyCredential(err)
	switch {
	case errors.Is(c, livetransfer.ErrCredentialBinding):
		return fmt.Errorf("%w: %w", livetransfer.ErrCredentialBinding, p)
	case errors.Is(c, livetransfer.ErrCredentialMissing):
		return fmt.Errorf("%w: %w", livetransfer.ErrCredentialMissing, p)
	}
	return p
}

// errOrMissing is the error of a read, or the one that says there was nothing to read.
func errOrMissing(err error) error {
	if err == nil {
		return secretstore.ErrNotFound
	}
	return err
}
