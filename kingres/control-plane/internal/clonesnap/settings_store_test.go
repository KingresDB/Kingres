// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clonesnap_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
)

// fakeStore is the one row of kingres_cp.cluster_setting that Load and Save touch.
type fakeStore struct {
	doc     []byte
	has     bool
	readErr error
	saveErr error
	gotKey  string
	gotSQL  string
}

type fakeRow struct{ s *fakeStore }

func (r fakeRow) Scan(dest ...any) error {
	if r.s.readErr != nil {
		return r.s.readErr
	}
	if !r.s.has {
		return pgx.ErrNoRows
	}
	*(dest[0].(*[]byte)) = r.s.doc
	return nil
}

func (f *fakeStore) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	f.gotSQL, f.gotKey = sql, args[0].(string)
	return fakeRow{f}
}

func (f *fakeStore) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	f.gotSQL, f.gotKey = sql, args[0].(string)
	if f.saveErr != nil {
		return pgconn.CommandTag{}, f.saveErr
	}
	f.doc, f.has = []byte(args[1].(string)), true
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func TestLoadGivesTheDefaultsWhenNothingIsStored(t *testing.T) {
	f := &fakeStore{}
	s, err := clonesnap.Load(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s, clonesnap.Default()) {
		t.Fatalf("got %+v, want the defaults", s)
	}
	if f.gotKey != clonesnap.Key {
		t.Fatalf("read the key %q, want %q", f.gotKey, clonesnap.Key)
	}
}

func TestLoadLaysAnOlderDocumentOverTheDefaults(t *testing.T) {
	f := &fakeStore{has: true, doc: []byte(`{"clone":{"enabled":true}}`)}
	s, err := clonesnap.Load(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	want := clonesnap.Default()
	want.Clone.Enabled = true
	if !reflect.DeepEqual(s, want) {
		t.Fatalf("a document with one member must keep every other default:\n got %+v\nwant %+v", s, want)
	}
}

func TestLoadRefusesADocumentItCannotReadAndNeverGuessesTheParts(t *testing.T) {
	for name, doc := range map[string]string{
		"a member of a newer version": `{"clone":{"enabled":true,"fromTheFuture":1}}`,
		"not json":                    `{`,
		"a wrong type":                `{"clone":{"enabled":"yes"}}`,
	} {
		f := &fakeStore{has: true, doc: []byte(doc)}
		s, err := clonesnap.Load(context.Background(), f)
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		if !strings.Contains(err.Error(), clonesnap.Key) {
			t.Errorf("%s: the error does not name the document: %v", name, err)
		}
		if !reflect.DeepEqual(s, clonesnap.Settings{}) {
			t.Errorf("%s: the settings are not the zero value: %+v", name, s)
		}
	}
}

func TestLoadReturnsTheErrorOfTheStore(t *testing.T) {
	boom := errors.New("connection reset")
	if _, err := clonesnap.Load(context.Background(), &fakeStore{readErr: boom}); !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
}

func TestSaveThenLoadKeepsEverySetting(t *testing.T) {
	f := &fakeStore{}
	s := clonesnap.Default()
	s.Clone.Enabled, s.DatabaseSnapshots.Enabled, s.TableSnapshots.Enabled = true, true, true
	s.DatabaseSnapshots.MaxPerDatabase = 9
	if err := clonesnap.Save(context.Background(), f, s); err != nil {
		t.Fatal(err)
	}
	if f.gotKey != clonesnap.Key || !strings.Contains(f.gotSQL, "ON CONFLICT (key) DO UPDATE") {
		t.Fatalf("the save is not an upsert of %q: %q %q", clonesnap.Key, f.gotKey, f.gotSQL)
	}
	got, err := clonesnap.Load(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, s) {
		t.Fatalf("round trip changed the settings:\n got %+v\nwant %+v", got, s)
	}
}

func TestSaveReturnsTheErrorOfTheStore(t *testing.T) {
	boom := errors.New("read-only transaction")
	if err := clonesnap.Save(context.Background(), &fakeStore{saveErr: boom}, clonesnap.Default()); !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
}
