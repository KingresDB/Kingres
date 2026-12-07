// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package repocredstest makes a store of secrets for the tests of the code that uses the credentials of a repository: a real secretstore in a directory of the test, with
// the secrets of a repository installed as active files (what the leader's push does on a server). No test of another package writes a sealed file by hand.
package repocredstest

import (
	"context"
	"strconv"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// Store is a store of a test.
type Store struct {
	S *secretstore.Store
}

// New opens a store in dir (the directory of the test; the key is made at the first write).
func New(t testing.TB, dir string) Store {
	t.Helper()
	s, err := secretstore.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return Store{S: s}
}

// Source is the store as the Source of the code under test.
func (s Store) Source() repocreds.Source { return repocreds.StoreSource{Store: s.S} }

// Install writes the active file of a secret at a generation.
func (s Store) Install(t testing.TB, id string, gen int64, b secretstore.Binding, f secretstore.Fields) {
	t.Helper()
	tok, err := secretstore.VersionToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.S.Put(secretstore.PutRequest{ID: id, Kind: b.SecretKind(), Slot: secretstore.SlotActive, Gen: gen, Binding: b, Fields: f, Token: tok}); err != nil {
		t.Fatal(err)
	}
}

// InstallS3 installs the keys of a bucket for a repository and returns the id of the secret.
func (s Store) InstallS3(t testing.TB, id string, gen int64, place repocreds.S3Place, c repocreds.Credentials) {
	t.Helper()
	b, err := repocreds.S3Binding(place)
	if err != nil {
		t.Fatal(err)
	}
	s.Install(t, id, gen, b, c.S3Fields())
}

// InstallKey installs the key of an encrypted repository.
func (s Store) InstallKey(t testing.TB, id string, gen int64, repositoryID int64, mode string, c repocreds.Credentials) {
	t.Helper()
	s.Install(t, id, gen, repocreds.KeyBinding(repositoryID, mode), c.KeyFields())
}

// ID makes a valid secret id for the test number n.
func ID(n int) string { return "s-test" + strconv.Itoa(n) }

type oneServer struct{ self string }

func (o oneServer) Servers(context.Context) (credsvc.Servers, error) {
	return credsvc.Servers{All: []string{o.self}, MapGroup: []string{o.self}}, nil
}

// OneServer is the store of a cluster of one server: the leader's service and the local side over the store of the test, records in memory, the gates of the kinds of the
// backup feature open. The owners are registered by the test (the service of the backup feature gives the provider of its repositories).
func (s Store) OneServer(t testing.TB, owners *credsvc.OwnerRegistry) (*credsvc.Service, *credsvc.Local) {
	t.Helper()
	recs := credsvc.NewMemRecords()
	local := &credsvc.Local{Store: s.S, ServerID: "s1", Records: recs}
	for _, k := range []secretstore.Kind{secretstore.KindBackupS3, secretstore.KindBackupRepoKey} {
		restore := secretstore.SetKindAvailable(k, true)
		t.Cleanup(restore)
	}
	return &credsvc.Service{Self: "s1", Local: local, Peers: credsvc.NoPeers{}, Dir: oneServer{self: "s1"}, Records: recs, Owners: owners}, local
}
