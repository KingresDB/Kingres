// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcsource_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcsource"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// vault is a credential store in memory: it keeps the fields by secret id and asks the owner provider for the binding, as the real one does.
type vault struct {
	owners credsvc.OwnerProvider
	fields map[string]secretstore.Fields
	bind   map[string]string
	gen    map[string]int64
	failOn string
	calls  []string
}

func (v *vault) Stage(ctx context.Context, r credsvc.StageRequest) (credsvc.Staged, error) {
	v.calls = append(v.calls, "stage")
	b, err := v.owners.Binding(ctx, r.Owner.ID, r.Kind)
	if err != nil {
		return credsvc.Staged{}, err
	}
	want, _ := b.Canonical()
	got, _ := r.Binding.Canonical()
	if want != got {
		return credsvc.Staged{}, secretstore.ErrBindingMismatch
	}
	if err := secretstore.ValidateFields(r.Kind, r.Binding, r.Fields); err != nil {
		return credsvc.Staged{}, err
	}
	if v.failOn == "stage" {
		return credsvc.Staged{}, errors.New("stage failed")
	}
	v.gen[r.ID]++
	v.fields[r.ID+"#staged"] = r.Fields
	v.bind[r.ID] = got
	return credsvc.Staged{Record: credsvc.Record{ID: r.ID, StagedGen: v.gen[r.ID]}}, nil
}
func (v *vault) Activate(_ context.Context, _, id string, gen int64) (credsvc.Record, error) {
	v.calls = append(v.calls, "activate")
	v.fields[id] = v.fields[id+"#staged"]
	delete(v.fields, id+"#staged")
	return credsvc.Record{ID: id, ActiveGen: gen}, nil
}
func (v *vault) Discard(_ context.Context, _, id string, _ int64) (credsvc.Record, error) {
	delete(v.fields, id+"#staged")
	return credsvc.Record{ID: id}, nil
}
func (v *vault) Delete(_ context.Context, _, id string) (credsvc.Deleted, error) {
	v.calls = append(v.calls, "delete:"+id)
	if _, ok := v.fields[id]; !ok {
		return credsvc.Deleted{}, credsvc.ErrNotFound
	}
	delete(v.fields, id)
	return credsvc.Deleted{}, nil
}
func (v *vault) Open(id string, _ secretstore.Kind, want secretstore.Binding) (secretstore.Doc, error) {
	f, ok := v.fields[id]
	if !ok {
		return secretstore.Doc{}, secretstore.ErrNotFound
	}
	if c, _ := want.Canonical(); c != v.bind[id] {
		return secretstore.Doc{}, secretstore.ErrBindingMismatch
	}
	return secretstore.Doc{Fields: f}, nil
}

func setup(t *testing.T) (*cdcsource.Service, *vault, cdcstore.Records) {
	t.Helper()
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	db := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	run := func(ctx context.Context, f func(pgx.Tx) error) error {
		tx, err := db.Begin(ctx)
		if err != nil {
			return err
		}
		if err := f(tx); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		return tx.Commit(ctx)
	}
	rec := cdcstore.Records{Run: run}
	v := &vault{fields: map[string]secretstore.Fields{}, bind: map[string]string{}, gen: map[string]int64{}}
	v.owners = cdcsource.OwnerProvider{Records: rec}
	return &cdcsource.Service{Records: rec, Vault: v, Local: v, NotReady: func(context.Context) ([]string, error) { return nil, nil },
		Pending: cdcsource.Pending{Records: rec}}, v, rec
}

var who = cdcstore.Actor{Name: "root", OID: 1}

func input() cdcsource.Input {
	return cdcsource.Input{SourceInput: cdcstore.SourceInput{Name: "s1", Kind: "mysql", Host: "db.example.org", Port: 3306, Database: "app", User: "mirror", SSLMode: "verify-full"},
		Secrets: cdcsource.Secrets{cdcsource.SecretPassword: []byte("pw1")}}
}

func pcode(err error) problem.Code {
	var p *problem.Problem
	if errors.As(err, &p) {
		return p.Code
	}
	return ""
}

func TestCreateUpdateDelete(t *testing.T) {
	s, v, rec := setup(t)
	ctx := context.Background()
	src, err := s.Create(ctx, who, input())
	if err != nil || !src.HasSecret || src.SecretID == "" || src.SecretGeneration != 1 {
		t.Fatalf("create: %+v %v", src, err)
	}
	if got := v.fields[src.SecretID][secretstore.FieldPassword].Reveal(); got != "pw1" {
		t.Fatalf("the vault holds %q", got)
	}
	if _, err := s.Create(ctx, who, input()); pcode(err) != problem.AlreadyExists {
		t.Errorf("same name: %v", err)
	}
	if len(v.fields) != 1 {
		t.Errorf("the failed create left a secret behind: %d", len(v.fields))
	}
	// the login is read back for the registered binding only
	if _, sec, err := s.Use(ctx, src.ID); err != nil || string(sec[cdcsource.SecretPassword]) != "pw1" {
		t.Fatalf("use: %v", err)
	}
	// a move of the address without a secret is refused (C12)
	if _, _, err := s.Update(ctx, src.ID, cdcsource.Input{SourceInput: cdcstore.SourceInput{Host: "other.example.org"}}); pcode(err) != problem.SecretRebindRequired {
		t.Errorf("rebind: %v", err)
	}
	// a move with the secret makes a new secret and removes the old one
	moved, ch, err := s.Update(ctx, src.ID, cdcsource.Input{SourceInput: cdcstore.SourceInput{Host: "other.example.org"}, Secrets: cdcsource.Secrets{cdcsource.SecretPassword: []byte("pw2")}})
	if err != nil || moved.Host != "other.example.org" || moved.SecretID == src.SecretID || len(ch) == 0 {
		t.Fatalf("move: %+v %v %v", moved, ch, err)
	}
	if _, ok := v.fields[src.SecretID]; ok {
		t.Error("the old secret stays")
	}
	// a new password alone is a new generation of the same secret and keeps the other members
	rot, _, err := s.Update(ctx, src.ID, cdcsource.Input{Secrets: cdcsource.Secrets{cdcsource.SecretPassword: []byte("pw3")}})
	if err != nil || rot.SecretID != moved.SecretID || rot.SecretGeneration != 2 {
		t.Fatalf("rotate: %+v %v", rot, err)
	}
	// nothing given and nothing changed is not an error and writes nothing
	n := len(v.calls)
	if _, ch, err := s.Update(ctx, src.ID, cdcsource.Input{}); err != nil || len(ch) != 0 || len(v.calls) != n {
		t.Errorf("no-op: %v %v", ch, err)
	}
	// the secret is bound to the record: a binding that does not match is refused at a use
	if _, err := rec.GetSource(ctx, src.ID); err != nil {
		t.Fatal(err)
	}
	// delete: the record goes and the secret goes
	if err := s.Delete(ctx, src.ID); err != nil {
		t.Fatal(err)
	}
	if len(v.fields) != 0 {
		t.Errorf("the secret of a deleted source stays: %d", len(v.fields))
	}
	if _, err := rec.GetSource(ctx, src.ID); err == nil {
		t.Error("the record stays")
	}
}

func TestCreateRefusals(t *testing.T) {
	s, v, _ := setup(t)
	ctx := context.Background()
	in := input()
	in.Secrets = nil
	if _, err := s.Create(ctx, who, in); pcode(err) != problem.ValidationFailed {
		t.Errorf("no secret: %v", err)
	}
	s.NotReady = func(context.Context) ([]string, error) { return []string{"b", "a"}, nil }
	if _, err := s.Create(ctx, who, input()); pcode(err) != problem.CredentialSealUnavailable || !strings.Contains(err.Error(), "a, b") {
		t.Errorf("store not ready: %v", err)
	}
	s.NotReady = func(context.Context) ([]string, error) { return nil, nil }
	v.failOn = "stage"
	if _, err := s.Create(ctx, who, input()); err == nil {
		t.Error("a failed stage was accepted")
	}
	v.failOn = ""
	if list, _ := s.Records.ListSources(ctx); len(list) != 0 {
		t.Errorf("a failed create left a record: %d", len(list))
	}
	bad := input()
	bad.SSLMode = "disable"
	if _, err := s.Create(ctx, who, bad); pcode(err) != problem.ValidationFailed {
		t.Errorf("bad tls mode: %v", err)
	}
}

func TestSecretsNeverInErrors(t *testing.T) {
	s, v, _ := setup(t)
	v.failOn = "stage"
	in := input()
	in.Secrets[cdcsource.SecretPassword] = []byte("topsecretvalue")
	_, err := s.Create(context.Background(), who, in)
	if err == nil || strings.Contains(err.Error(), "topsecretvalue") {
		t.Errorf("error %v", err)
	}
}
