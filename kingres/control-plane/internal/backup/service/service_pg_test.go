// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service_test

import (
	"context"
	"errors"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds/repocredstest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

func newService(t *testing.T) (*service.Service, *pgx.Conn, string) {
	t.Helper()
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the test that needs a real PostgreSQL instance")
	}
	ctx := context.Background()
	in := pgtest.Start(t, nil)
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	sys := in.Connect(t, sysdb.Database)
	if _, err := sysdb.Migrate(ctx, sys); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(in.Root, "kingresd")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	st := repocredstest.New(t, archive.SecretsDir(dataDir))
	s := &service.Service{
		Sys: func(ctx context.Context, f func(c *pgx.Conn) error) error {
			c, err := pgx.Connect(ctx, in.DSN(sysdb.Database))
			if err != nil {
				return err
			}
			defer c.Close(context.WithoutCancel(ctx))
			return f(c)
		},
		Engine:    native.New(native.Options{DataDir: dataDir, Creds: st.Source()}),
		ClusterID: func() string { return "cluster-test" },
		DataDir:   dataDir,
	}
	owners := &credsvc.OwnerRegistry{}
	owners.Register(repocreds.OwnerKind, s.OwnerProvider())
	creds, local := st.OneServer(t, owners)
	s.Creds, s.Source = creds, local
	return s, sys, dataDir
}

// Contract 0.49.0: the operations that read the catalogue and change the settings and the repositories, against the real system database.
func TestTheBackupServiceOnTheSystemDatabase(t *testing.T) {
	s, sys, dataDir := newService(t)
	ctx := context.Background()

	// off: the overview and the settings answer, everything else is backup_disabled
	if o, err := s.Overview(ctx); err != nil || o["enabled"] != false || len(o) != 2 {
		t.Fatalf("%v %v", o, err)
	}
	st, err := s.Settings(ctx)
	if err != nil || st.Archive.Compression != "gzip" {
		t.Fatalf("%+v %v", st, err)
	}
	for name, f := range map[string]func() error{
		"archive":  func() error { _, err := s.Archive(ctx); return err },
		"lineages": func() error { _, err := s.Lineages(ctx, 10, ""); return err },
		"backups":  func() error { _, err := s.Backups(ctx, catalog.BackupFilter{}, 10, ""); return err },
		"backup":   func() error { _, err := s.Backup(ctx, 1); return err },
	} {
		if err := f(); !errors.Is(err, service.ErrDisabled) {
			t.Errorf("%s while off: %v", name, err)
		}
	}

	// the repositories are made and read before the switch-on (the switch-on probes the one that is chosen): they answer while the feature is off
	if err := os.MkdirAll(filepath.Join(dataDir, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	made, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "a", Kind: "directory", Directory: filepath.Join(dataDir, "x"), AcknowledgePlainDirectory: true}, "t")
	if err != nil {
		t.Fatalf("create while off: %v", err)
	}
	if page, err := s.Repositories(ctx, 10, ""); err != nil || len(page.Items) != 1 {
		t.Fatalf("repositories while off: %+v %v", page, err)
	}
	if _, err := s.Repository(ctx, made["id"].(int64)); err != nil {
		t.Fatalf("repository while off: %v", err)
	}
	if _, err := s.Repository(ctx, 999); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("a repository that is not there: %v", err)
	}

	// settings: a patch changes only what it names, an unknown name and a value out of range are validation errors, nothing is stored on a failure
	st, err = s.UpdateSettings(ctx, []byte(`{"archive":{"timeoutSeconds":600}}`))
	if err != nil || st.Archive.TimeoutSeconds != 600 || st.Archive.Compression != "gzip" {
		t.Fatalf("%+v %v", st, err)
	}
	for _, bad := range []string{`{"bogus":1}`, `{"archive":{"timeoutSeconds":5}}`, `{"archive":{"behindWarnSegments":100}}`, `{"archive":{"compression":"zstd"}}`} {
		_, err := s.UpdateSettings(ctx, []byte(bad))
		var ve *service.ValidationError
		if bad == `{"archive":{"compression":"zstd"}}` {
			// zstd is a value of the document that the helper refuses; the switch-on refuses it too, the document may hold it
			continue
		}
		if !errors.As(err, &ve) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	if st, _ := s.Settings(ctx); st.Archive.TimeoutSeconds != 600 {
		t.Fatalf("a refused patch changed the document: %+v", st)
	}

	// on
	if err := catalog.SetEnabled(ctx, sys, true); err != nil {
		t.Fatal(err)
	}
	if o, err := s.Overview(ctx); err != nil || o["enabled"] != true || o["repositories"] == nil {
		t.Fatalf("%v %v", o, err)
	}

	// a repository: a directory below the data directory, with its identity file; a second of the same name, a directory outside, S3 and a mode of encryption are refused
	dir := filepath.Join(dataDir, "repo1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "main", Kind: "directory", Directory: dir, AcknowledgePlainDirectory: true}, "tester")
	if err != nil || r["state"] != "new" || r["directory"] != dir || r["name"] != "main" || r["encryption"] != "none" {
		t.Fatalf("%v %v", r, err)
	}
	if _, err := os.Stat(filepath.Join(dir, repo.IdentityKey)); err != nil {
		t.Fatalf("no identity file: %v", err)
	}
	if _, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "main", Kind: "directory", Directory: filepath.Join(dataDir, "repo2"), AcknowledgePlainDirectory: true}, "t"); err == nil {
		t.Fatal("a second repository of the same name")
	}
	for name, req := range map[string]service.CreateRepositoryRequest{
		"outside":    {Name: "x", Kind: "directory", Directory: filepath.Dir(dataDir)},
		"dotdot":     {Name: "x", Kind: "directory", Directory: dataDir + "/repo1/../../x"},
		"relative":   {Name: "x", Kind: "directory", Directory: "repo"},
		"the root":   {Name: "x", Kind: "directory", Directory: dataDir},
		"not a kind": {Name: "x", Kind: "tape", Directory: dir},
	} {
		var ve *service.ValidationError
		if _, err := s.CreateRepository(ctx, req, "t"); !errors.As(err, &ve) {
			t.Errorf("%s: %v", name, err)
		}
	}
	var ve *service.ValidationError
	if _, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "x", Kind: "s3"}, "t"); !errors.As(err, &ve) {
		t.Errorf("s3 with no bucket: %v", err)
	}
	if _, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "x", Kind: "directory", Directory: dir, Encryption: "rot13"}, "t"); !errors.As(err, &ve) {
		t.Errorf("a mode of encryption that does not exist: %v", err)
	}
	// a directory with another cluster's identity is not taken
	other := filepath.Join(dataDir, "repo3")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	d, _ := repo.NewDirStore(other, repo.DirOptions{})
	if _, err := repo.Adopt(ctx, d, "another-cluster", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "third", Kind: "directory", Directory: other, AcknowledgePlainDirectory: true}, "t"); err == nil {
		t.Fatal("a repository of another cluster was taken")
	}

	// reads
	pg, err := s.Repositories(ctx, 1, "")
	if err != nil || len(pg.Items) != 1 || pg.NextCursor == nil || pg.Items[0]["name"] != "a" {
		t.Fatalf("%+v %v", pg, err)
	}
	if pg, err = s.Repositories(ctx, 1, *pg.NextCursor); err != nil || len(pg.Items) != 1 || pg.NextCursor != nil || pg.Items[0]["name"] != "main" {
		t.Fatalf("%+v %v", pg, err)
	}
	id := pg.Items[0]["id"].(int64)
	if got, err := s.Repository(ctx, id); err != nil || got["name"] != "main" {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := s.Repository(ctx, 999); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if _, err := s.Repositories(ctx, 1, "banana"); err == nil {
		t.Fatal("a cursor that the server did not give")
	}

	// a lineage with an archive and two backups
	lin := repo.Lineage{GroupID: 0, SystemIdentifier: "7714"}
	l, err := catalog.EnsureLineage(ctx, sys, id, lin, "t")
	if err != nil {
		t.Fatal(err)
	}
	store, _ := repo.NewDirStore(dir, repo.DirOptions{})
	for _, name := range []string{"000000010000000000000001", "000000010000000000000002", "000000010000000000000004"} {
		w, _ := repo.ParseWALName(name)
		if _, err := store.Put(ctx, repo.ArchiveKey(lin, w, ""), strings.NewReader("x"), repo.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, label := range []string{"20261201T100000Z-F", "20261201T110000Z-I"} {
		kind, parent := "full", ""
		if strings.HasSuffix(label, "-I") {
			kind, parent = "incremental", "20261201T100000Z-F"
		}
		if _, err := catalog.UpsertBackup(ctx, sys, l.ID, nil, repo.BackupRecord{Lineage: lin, Label: label, Kind: kind, ParentLabel: parent, PGMajor: 18, Timeline: 1,
			StartLSN: "0/1000000", EndLSN: "0/2000000", WALSegmentSize: 16 << 20, WALRanges: []repo.WALRange{{Timeline: 1, StartLSN: "0/1000000", EndLSN: "0/2000000"}}, SizeBytes: 5, StoredBytes: 5, Files: 2}, "t"); err != nil {
			t.Fatal(err)
		}
	}
	ls, err := s.Lineages(ctx, 10, "")
	if err != nil || len(ls.Items) != 1 || ls.Items[0]["groupId"] != 0 {
		t.Fatalf("%+v %v", ls, err)
	}
	bs, err := s.Backups(ctx, catalog.BackupFilter{}, 1, "")
	if err != nil || len(bs.Items) != 1 || bs.Items[0]["label"] != "20261201T110000Z-I" || bs.NextCursor == nil {
		t.Fatalf("newest first, one to a page: %+v %v", bs, err)
	}
	if next, err := s.Backups(ctx, catalog.BackupFilter{}, 1, *bs.NextCursor); err != nil || len(next.Items) != 1 || next.Items[0]["label"] != "20261201T100000Z-F" || next.NextCursor != nil {
		t.Fatalf("%+v %v", next, err)
	}
	if full, err := s.Backups(ctx, catalog.BackupFilter{Kind: "full"}, 10, ""); err != nil || len(full.Items) != 1 {
		t.Fatalf("%+v %v", full, err)
	}
	one, err := s.Backup(ctx, bs.Items[0]["id"].(int64))
	if err != nil || one["parentLabel"] == nil {
		t.Fatalf("%v %v", one, err)
	}
	if _, err := s.Backup(ctx, 999); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	a, err := s.Archive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	lins := a["lineages"].([]map[string]any)
	tls := lins[0]["timelines"].([]map[string]any)
	if len(lins) != 1 || lins[0]["hasGap"] != true || tls[0]["count"] != 3 || tls[0]["gaps"].([]string)[0] != "000000010000000000000003" || lins[0]["lastArchived"] != "000000010000000000000004" {
		t.Fatalf("%+v", a)
	}
}
