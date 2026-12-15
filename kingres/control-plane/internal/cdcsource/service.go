// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package cdcsource is the service of the sources of mirrors (phase 25, design sections 14 and 16, rules C12 and F4): the record in the system database and the secret in the
// shared credential store (kind cdc-source), written under one transaction so that no record names a secret that was not stored and no secret is left without a record.
// The address rule of the live transfer applies (a loopback, link-local or cluster address is refused), a change of the address or the account needs the secret again, and no
// answer holds a secret.
package cdcsource

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

// OwnerKind is the owner kind that the sources register with the credential store.
const OwnerKind = "cdcSource"

// The names of the secret members of a source.
const (
	SecretPassword        = secretstore.FieldPassword
	SecretClientKey       = secretstore.FieldClientKey
	SecretClientCert      = secretstore.FieldClientCert
	SecretRootCertificate = secretstore.FieldRootCertificate
)

// Secrets are the members of a login, by name.
type Secrets map[string][]byte

// SystemRootsDigest stands in the binding for "no root certificate is pinned, the system roots decide" (a binding cannot name an empty digest).
var SystemRootsDigest = transferconn.SystemRootsDigest

// BindingOf is the binding of a source: where its login may be sent.
func BindingOf(s cdcstore.Source) secretstore.SourceBinding {
	d := s.CADigest
	if d == "" {
		d = SystemRootsDigest
	}
	return secretstore.SourceBinding{Engine: s.Kind, Host: s.Host, Port: s.Port, Database: s.Database, Container: s.Container, Instance: s.Instance, User: s.User, SSLMode: s.SSLMode, RootCertDigest: d}
}

// Vault is the leader's side of the credential store (credsvc.Service satisfies it).
type Vault interface {
	Stage(ctx context.Context, req credsvc.StageRequest) (credsvc.Staged, error)
	Activate(ctx context.Context, actor, id string, gen int64) (credsvc.Record, error)
	Discard(ctx context.Context, actor, id string, gen int64) (credsvc.Record, error)
	Delete(ctx context.Context, actor, id string) (credsvc.Deleted, error)
}

// Opener is the read of a secret on this server (credsvc.Local satisfies it).
type Opener interface {
	Open(id string, kind secretstore.Kind, want secretstore.Binding) (secretstore.Doc, error)
}

// Service is the store of the source records and of their secrets.
type Service struct {
	Records cdcstore.Records
	Vault   Vault
	Local   Opener
	// NotReady lists the servers of the audience that cannot hold or open a secret now (nil: none is ready, so nothing can be stored).
	NotReady func(ctx context.Context) ([]string, error)
	Guard    *transferconn.Guard
	Pending  Pending
	// Warn is told, by id only, of a secret that could not be removed and stays on the list for the sweep.
	Warn func(msg, secretID string)
}

// WriteLimit bounds one write: the transaction, the writes to the servers.
const WriteLimit = 3 * time.Minute

// Input is a request to create or to change a source. Secrets holds what was given; an empty map keeps the stored login.
type Input struct {
	cdcstore.SourceInput
	Secrets Secrets
}

func fieldErr(f, msg, code string) problem.FieldError {
	return problem.FieldError{Field: f, Message: msg, Code: code}
}

// maxLengths are the maxLength members of CdcSourceCreate and CdcSourceUpdate, counted in characters.
var maxLengths = []struct {
	field string
	max   int
	of    func(in Input) string
}{
	{"/host", 253, func(in Input) string { return in.Host }},
	{"/databaseName", 128, func(in Input) string { return in.Database }},
	{"/container", 128, func(in Input) string { return in.Container }},
	{"/instance", 128, func(in Input) string { return in.Instance }},
	{"/userName", 128, func(in Input) string { return in.User }},
}

func (in Input) validate(create bool) []problem.FieldError {
	var errs []problem.FieldError
	if create && !cdcstore.NameRE.MatchString(in.Name) {
		errs = append(errs, fieldErr("/name", "must match ^[a-z0-9][a-z0-9_-]{0,62}$", "pattern"))
	}
	for _, m := range maxLengths {
		if utf8.RuneCountInString(m.of(in)) > m.max {
			errs = append(errs, fieldErr(m.field, "must be at most "+strconv.Itoa(m.max)+" characters", "out_of_range"))
		}
	}
	if utf8.RuneCount(in.Secrets[SecretPassword]) > 1024 {
		errs = append(errs, fieldErr("/password", "must be at most 1024 characters", "out_of_range"))
	}
	has := func(n string) bool { return len(in.Secrets[n]) > 0 }
	if create && !has(SecretPassword) && !(has(SecretClientKey) && has(SecretClientCert)) {
		errs = append(errs, fieldErr("/password", "a password, or a client certificate with its key, is required", "required"))
	}
	if has(SecretClientKey) != has(SecretClientCert) {
		errs = append(errs, fieldErr("/clientKey", "the client key and the client certificate come together", "required"))
	}
	for n, v := range in.Secrets {
		if len(v) > 64<<10 {
			errs = append(errs, fieldErr("/"+n, "is too long", "too_long"))
		}
	}
	return errs
}

func (s *Service) warn(msg, id string) {
	if s.Warn != nil {
		s.Warn(msg, id)
	}
}

func (s *Service) retire(ctx context.Context, id string) {
	ctx = context.WithoutCancel(ctx)
	if _, err := s.Vault.Delete(ctx, "system", id); err != nil && !errors.Is(err, credsvc.ErrNotFound) && !errors.Is(err, credsvc.ErrDeleted) {
		s.warn("a secret that no row names could not be removed; it stays on the list for the sweep", id)
		return
	}
	if err := s.Pending.Clear(ctx, id); err != nil {
		s.warn("a removed secret could not be taken off the list", id)
	}
}

func (s *Service) checkAddress(ctx context.Context, host string) error {
	if s.Guard == nil {
		return nil
	}
	if _, err := s.Guard.Check(ctx, host); err != nil {
		if r, ok := transferconn.IsRefused(err); ok {
			return problem.New(problem.AddressRefused, "The cluster does not connect to this address ("+r.Reason+").")
		}
		return err
	}
	return nil
}

func (s *Service) needReady(ctx context.Context) error {
	if s.NotReady == nil || s.Vault == nil {
		return problem.New(problem.CredentialSealUnavailable, "This server has no credential store, so the login of a source cannot be stored.")
	}
	bad, err := s.NotReady(ctx)
	if err != nil {
		return err
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return problem.New(problem.CredentialSealUnavailable,
			"Every server that can lead the cluster needs a readable key for the credential store before the login of a source can be stored. Not ready: "+strings.Join(bad, ", ")+".")
	}
	return nil
}

func storeFields(in Secrets) secretstore.Fields {
	f := secretstore.Fields{}
	for k, v := range in {
		if len(v) > 0 {
			f[k] = secretstore.NewSecret(v)
		}
	}
	return f
}

// Problem turns an error of the store of records or of the credential store into the answer of the contract (nil stays nil, an unknown error stays as it is).
func Problem(err error) error {
	var ce *cdcstore.Error
	var se *credsvc.ServersError
	var re *credsvc.ReferencedError
	var pe *problem.Problem
	switch {
	case err == nil, errors.As(err, &pe):
		return err
	case errors.As(err, &ce):
		return recordProblem(ce)
	case errors.As(err, &se):
		return problem.New(problem.ServiceUnavailable, "The credential store could not reach "+strings.Join(se.Servers, ", ")+": the login was not changed. Try again when they answer.").WithRetryAfter(10)
	case errors.As(err, &re):
		return problem.New(problem.SourceInUse, "Something still uses the stored login of this source.")
	case errors.Is(err, secretstore.ErrKindUnavailable), errors.Is(err, credsvc.ErrKindUnavailable):
		return problem.New(problem.CredentialSealUnavailable, "The credential store of this cluster does not hold the logins of sources yet.")
	case errors.Is(err, secretstore.ErrBindingMismatch):
		return problem.New(problem.Conflict, "The stored login does not belong to this address. Enter the secret again.")
	case errors.Is(err, secretstore.ErrUnreadable), errors.Is(err, secretstore.ErrKeyLost), errors.Is(err, secretstore.ErrNotFound):
		return problem.New(problem.ServiceUnavailable, "The stored login of this source cannot be read on this server.").WithRetryAfter(5)
	}
	return err
}

// RecordProblem maps a refusal of the store of records to the answer of the contract.
func RecordProblem(err error) error {
	var ce *cdcstore.Error
	if errors.As(err, &ce) {
		return recordProblem(ce)
	}
	return err
}

func recordProblem(e *cdcstore.Error) error {
	if e.Code == cdcstore.CodeBadInput {
		return problem.Validation("The request is not valid.", problem.FieldError{Field: "/", Message: e.Detail, Code: "invalid"})
	}
	code := map[string]problem.Code{
		cdcstore.CodeNotFound: problem.NotFound, cdcstore.CodeSourceInUse: problem.SourceInUse, cdcstore.CodeDuplicate: problem.AlreadyExists, "secret_rebind_required": problem.SecretRebindRequired, "mirror_active": problem.MirrorActive, "settings_not_applicable": problem.SettingsNotApplicable,
		"resnapshot_required": problem.ResnapshotRequired, "cutover_open": problem.CutoverOpen, "finish_committed": problem.FinishCommitted, "not_blocked_by_truncate": problem.NotBlockedByTruncate,
		"cutover_not_ready": problem.CutoverNotReady, "invalid_state": problem.MirrorActive, "table_blocked": problem.MirrorActive,
	}[e.Code]
	if code == "" {
		code = problem.Conflict
	}
	return problem.New(code, e.Detail)
}

// Create validates the request, checks the address and the readiness of the store, writes the record and then the secret under it. A failure removes the secret again and
// the transaction removes the record.
func (s *Service) Create(ctx context.Context, by cdcstore.Actor, in Input) (cdcstore.Source, error) {
	if errs := in.validate(true); len(errs) > 0 {
		return cdcstore.Source{}, problem.Validation("The source is not valid.", errs...)
	}
	if err := s.checkAddress(ctx, in.Host); err != nil {
		return cdcstore.Source{}, err
	}
	if err := s.needReady(ctx); err != nil {
		return cdcstore.Source{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, WriteLimit)
	defer cancel()
	secretID, err := secretstore.NewID()
	if err != nil {
		return cdcstore.Source{}, err
	}
	if err := s.Pending.Mark(ctx, secretID); err != nil {
		return cdcstore.Source{}, err
	}
	in.CADigest = digestOf(in.Secrets)
	in.SecretID = ""
	var out cdcstore.Source
	err = s.Records.Run(ctx, func(tx pgx.Tx) error {
		src, e := cdcstore.InsertSourceTx(ctx, tx, in.SourceInput, by)
		if e != nil {
			return e
		}
		id, gen, e := s.write(ctx, src, secretID, in.Secrets, by.Name)
		if e != nil {
			return e
		}
		out, e = cdcstore.SetSourceSecretTx(ctx, tx, src.ID, id, gen)
		return e
	})
	if err != nil {
		s.retire(ctx, secretID)
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return cdcstore.Source{}, problem.New(problem.AlreadyExists, "A source of this name exists.")
		}
		return cdcstore.Source{}, Problem(err)
	}
	if err := s.Pending.Clear(ctx, secretID); err != nil {
		s.warn("a secret that a row names could not be taken off the list; the sweep takes it off", secretID)
	}
	return out, nil
}

func digestOf(sec Secrets) string {
	if len(sec[SecretRootCertificate]) == 0 {
		return ""
	}
	return transferconn.RootDigest(sec[SecretRootCertificate])
}

// write stages and activates the secret of a source whose record (with the binding to be) is src. The store asks the owner provider for the binding, which reads it from the
// context while the row is not committed.
func (s *Service) write(ctx context.Context, src cdcstore.Source, id string, sec Secrets, actor string) (string, int64, error) {
	b := BindingOf(src)
	ctx = withOwnerBinding(ctx, src.ID, b)
	st, err := s.Vault.Stage(ctx, credsvc.StageRequest{ID: id, Kind: secretstore.KindCDCSource, Owner: credsvc.OwnerRef{Kind: OwnerKind, ID: strconv.FormatInt(src.ID, 10)},
		Binding: b, Fields: storeFields(sec), Actor: actor})
	gen := st.Record.StagedGen
	if err != nil {
		if id != "" && gen > 0 {
			_, _ = s.Vault.Discard(context.WithoutCancel(ctx), actor, id, gen)
		}
		return st.Record.ID, 0, err
	}
	rec, err := s.Vault.Activate(ctx, actor, st.Record.ID, gen)
	if err != nil {
		return st.Record.ID, 0, err
	}
	return st.Record.ID, rec.ActiveGen, nil
}

// Changed lists the members that an update changed (names only).
type Changed []string

// Update changes the members that are given. A change of the kind, host, port, user, database, container or instance needs the secret again in the same request (rule C12),
// and so does the root certificate if one was pinned.
func (s *Service) Update(ctx context.Context, id int64, in Input) (cdcstore.Source, Changed, error) {
	if errs := in.validate(false); len(errs) > 0 {
		return cdcstore.Source{}, nil, problem.Validation("The source is not valid.", errs...)
	}
	cur, err := s.Records.GetSource(ctx, id)
	if err != nil {
		return cdcstore.Source{}, nil, RecordProblem(err)
	}
	next := cur
	merge(&next, in.SourceInput)
	moved := bindingMoved(cur, next)
	gave := len(in.Secrets) > 0
	if moved && !(len(in.Secrets[SecretPassword]) > 0 || (len(in.Secrets[SecretClientKey]) > 0 && len(in.Secrets[SecretClientCert]) > 0)) {
		return cdcstore.Source{}, nil, problem.New(problem.SecretRebindRequired, "The address or the account changed: give the secret again in the same request.")
	}
	if next.Host != cur.Host {
		if err := s.checkAddress(ctx, next.Host); err != nil {
			return cdcstore.Source{}, nil, err
		}
	}
	changed := changedMembers(cur, next, in.Secrets)
	if len(changed) == 0 {
		return cur, nil, nil
	}
	if gave {
		if err := s.needReady(ctx); err != nil {
			return cdcstore.Source{}, nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, WriteLimit)
	defer cancel()
	var newID string
	if gave && moved {
		if newID, err = secretstore.NewID(); err != nil {
			return cdcstore.Source{}, nil, err
		}
		if err := s.Pending.Mark(ctx, newID); err != nil {
			return cdcstore.Source{}, nil, err
		}
	}
	if gave && len(in.Secrets[SecretRootCertificate]) > 0 {
		next.CADigest = digestOf(in.Secrets)
	}
	var out cdcstore.Source
	var oldID string
	err = s.Records.Run(ctx, func(tx pgx.Tx) error {
		lockedCur, e := cdcstore.LockSourceTx(ctx, tx, id)
		if e != nil {
			return e
		}
		oldID = lockedCur.SecretID
		si := cdcstore.SourceInput{Name: cur.Name, Kind: next.Kind, Host: next.Host, Port: next.Port, Database: next.Database, Container: next.Container, Instance: next.Instance,
			User: next.User, SSLMode: next.SSLMode, CADigest: next.CADigest}
		upd, e := cdcstore.UpdateSourceTx(ctx, tx, id, si)
		if e != nil {
			return e
		}
		out = upd
		if !gave {
			return nil
		}
		// a binding that moved is a new secret (rule C12); a change of the secret alone is a new generation of the same one
		useID := lockedCur.SecretID
		if moved {
			useID = newID
		}
		sec := in.Secrets
		if !moved {
			sec = s.mergeStored(lockedCur, sec)
		}
		wid, gen, e := s.write(ctx, upd, useID, sec, "")
		if e != nil {
			return e
		}
		out, e = cdcstore.SetSourceSecretTx(ctx, tx, id, wid, gen)
		return e
	})
	if err != nil {
		if newID != "" {
			s.retire(ctx, newID)
		}
		return cdcstore.Source{}, nil, Problem(err)
	}
	if newID != "" {
		if err := s.Pending.Clear(ctx, newID); err != nil {
			s.warn("a secret that a row names could not be taken off the list; the sweep takes it off", newID)
		}
		if oldID != "" && oldID != newID {
			s.retire(ctx, oldID)
		}
	}
	return out, changed, nil
}

// mergeStored fills the members that were not given from the stored login, so that a change of the password alone does not lose the client certificate.
func (s *Service) mergeStored(cur cdcstore.Source, given Secrets) Secrets {
	out := Secrets{}
	if s.Local != nil && cur.SecretID != "" {
		if d, err := s.Local.Open(cur.SecretID, secretstore.KindCDCSource, BindingOf(cur)); err == nil {
			for n, v := range d.Fields {
				out[n] = append([]byte(nil), v.Bytes()...)
			}
		}
	}
	for n, v := range given {
		out[n] = v
	}
	return out
}

func merge(dst *cdcstore.Source, in cdcstore.SourceInput) {
	if in.Kind != "" {
		dst.Kind = in.Kind
	}
	if in.Host != "" {
		dst.Host = in.Host
	}
	if in.Port != 0 {
		dst.Port = in.Port
	}
	if in.Database != "" {
		dst.Database = in.Database
	}
	if in.Container != "" {
		dst.Container = in.Container
	}
	if in.Instance != "" {
		dst.Instance = in.Instance
	}
	if in.User != "" {
		dst.User = in.User
	}
	if in.SSLMode != "" {
		dst.SSLMode = in.SSLMode
	}
}

func bindingMoved(a, b cdcstore.Source) bool {
	return a.Kind != b.Kind || a.Host != b.Host || a.Port != b.Port || a.User != b.User || a.Database != b.Database || a.Container != b.Container || a.Instance != b.Instance ||
		a.SSLMode != b.SSLMode
}

func changedMembers(cur, next cdcstore.Source, sec Secrets) Changed {
	var out Changed
	add := func(c bool, n string) {
		if c {
			out = append(out, n)
		}
	}
	add(cur.Kind != next.Kind, "kind")
	add(cur.Host != next.Host, "host")
	add(cur.Port != next.Port, "port")
	add(cur.Database != next.Database, "databaseName")
	add(cur.Container != next.Container, "container")
	add(cur.Instance != next.Instance, "instance")
	add(cur.User != next.User, "userName")
	add(cur.SSLMode != next.SSLMode, "sslmode")
	for _, n := range []string{SecretPassword, SecretClientKey, SecretClientCert, SecretRootCertificate} {
		add(len(sec[n]) > 0, n)
	}
	return out
}

// Delete removes the record and then the secret from every server. 409 source_in_use while a mirror uses the source.
func (s *Service) Delete(ctx context.Context, id int64) error {
	secretID, err := s.Records.DeleteSource(ctx, id)
	if err != nil {
		return RecordProblem(err)
	}
	if secretID != "" && s.Vault != nil {
		if _, err := s.Vault.Delete(context.WithoutCancel(ctx), "system", secretID); err != nil && !errors.Is(err, credsvc.ErrNotFound) && !errors.Is(err, credsvc.ErrDeleted) {
			// the record is gone; the secret is on the list of the sweep
			s.warn("the secret of a deleted source could not be removed", secretID)
			_ = s.Pending.Mark(context.WithoutCancel(ctx), secretID)
		}
	}
	return nil
}

// Use opens the login of a source on this server (for the connection test and for the runner), after the check of the binding. The secret never goes into an error.
func (s *Service) Use(ctx context.Context, id int64) (cdcstore.Source, Secrets, error) {
	src, err := s.Records.GetSource(ctx, id)
	if err != nil {
		return src, nil, RecordProblem(err)
	}
	if src.SecretID == "" || s.Local == nil {
		return src, nil, problem.New(problem.ServiceUnavailable, "The stored login of this source cannot be read on this server.").WithRetryAfter(5)
	}
	d, err := s.Local.Open(src.SecretID, secretstore.KindCDCSource, BindingOf(src))
	if err != nil {
		return src, nil, Problem(err)
	}
	out := Secrets{}
	for n, v := range d.Fields {
		out[n] = append([]byte(nil), v.Bytes()...)
	}
	return src, out, nil
}

// ------------------------------------------------------------------ the owner record

type ownerState struct {
	source  int64
	binding *secretstore.SourceBinding
}

type ownerKey struct{}

func withOwnerBinding(ctx context.Context, id int64, b secretstore.SourceBinding) context.Context {
	return context.WithValue(ctx, ownerKey{}, ownerState{source: id, binding: &b})
}

func ownerStateOf(ctx context.Context) ownerState {
	s, _ := ctx.Value(ownerKey{}).(ownerState)
	return s
}

// OwnerProvider is what the sources give the credential store: the binding of the owner record and the references to a secret.
type OwnerProvider struct{ Records cdcstore.Records }

var _ credsvc.OwnerProvider = OwnerProvider{}

// Binding implements credsvc.OwnerProvider.
func (p OwnerProvider) Binding(ctx context.Context, ownerID string, kind secretstore.Kind) (secretstore.Binding, error) {
	if kind != secretstore.KindCDCSource {
		return nil, credsvc.ErrNoOwners
	}
	id, err := strconv.ParseInt(ownerID, 10, 64)
	if err != nil {
		return nil, credsvc.ErrNoOwners
	}
	if st := ownerStateOf(ctx); st.source == id && st.binding != nil {
		return *st.binding, nil
	}
	src, err := p.Records.GetSource(ctx, id)
	if err != nil {
		return nil, credsvc.ErrNoOwners
	}
	return BindingOf(src), nil
}

// References implements credsvc.OwnerProvider: the source whose row names the secret.
func (p OwnerProvider) References(ctx context.Context, secretID string) ([]credsvc.OwnerRef, error) {
	var out []credsvc.OwnerRef
	err := p.Records.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT source_id FROM kingres_cp.cdc_source WHERE secret_id = $1`, secretID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			out = append(out, credsvc.OwnerRef{Kind: OwnerKind, ID: strconv.FormatInt(id, 10)})
		}
		return rows.Err()
	})
	return out, err
}
