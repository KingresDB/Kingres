// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/tablerestore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// Design 7 and 12: verification.maxGigabytes, verification.amcheckRelations, restore.keepScratchOnFailure (and restore.scratchPerServer, which the gate test covers) change what
// a verification and a restore of a table do. The limits travel in the context.
func TestTheLimitsOfAVerificationAndOfAScratchRestore(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	admin := r.conn()
	r.exec(admin, `CREATE DATABASE withamcheck`, `CREATE DATABASE without`)
	have, err := pgx.Connect(ctx, r.in.DSN("withamcheck"))
	if err != nil {
		t.Fatal(err)
	}
	defer have.Close(ctx)
	r.exec(have, `CREATE EXTENSION amcheck`, `CREATE TABLE big (id int PRIMARY KEY, v text)`, `INSERT INTO big SELECT g, repeat('x', 100) FROM generate_series(1, 5000) g`,
		`CREATE TABLE small (id int PRIMARY KEY)`, `INSERT INTO small SELECT g FROM generate_series(1, 10) g`)
	r.exec(admin, `CHECKPOINT`)
	full, err := r.eng.Backup(ctx, r.inst, r.lin, engine.Full, r.opts())
	if err != nil {
		t.Fatal(err)
	}
	r.exec(admin, `SELECT pg_switch_wal()`)

	t.Run("a backup above verification.maxGigabytes is not restored", func(t *testing.T) {
		res, err := r.eng.Verify(engine.WithLimits(ctx, engine.Limits{MaxBytes: 1}), r.lin, full, engine.VerifyRestore)
		if err != nil {
			t.Fatal(err)
		}
		if res.OK || !strings.Contains(res.Failure, "size limit") || !strings.Contains(res.Failure, "verification.maxGigabytes") {
			t.Fatalf("%+v", res)
		}
		if stepOf(res, "restore into a scratch directory") != nil {
			t.Fatal("a backup above the limit was restored")
		}
		if entries, _ := os.ReadDir(filepath.Join(r.in.Root, "sc")); len(entries) != 0 {
			t.Fatalf("a scratch directory was made: %v", entries)
		}
	})

	t.Run("a backup within the limit is restored, and the limit is in the report", func(t *testing.T) {
		res, err := r.eng.Verify(engine.WithLimits(ctx, engine.Limits{MaxBytes: 1 << 40}), r.lin, full, engine.VerifyRestore)
		if err != nil || !res.OK {
			t.Fatalf("%+v %v", res, err)
		}
		if s := stepOf(res, "size limit"); s == nil || !s.OK || !strings.Contains(s.Detail, "within the limit") {
			t.Fatalf("%+v", res.Steps)
		}
	})

	t.Run("amcheck looks at the databases that have it and says so for the others", func(t *testing.T) {
		res, err := r.eng.Verify(engine.WithLimits(ctx, engine.Limits{AmcheckRelations: 1}), r.lin, full, engine.VerifyRestore)
		if err != nil || !res.OK {
			t.Fatalf("%+v %v", res, err)
		}
		s := stepOf(res, "amcheck of the 1 largest")
		if s == nil || !s.OK {
			t.Fatalf("%+v", res.Steps)
		}
		// one relation of the database that has the extension (the largest of its tables), the catalogs, and the others named as not checked
		if !strings.Contains(s.Detail, "1 relation(s) of withamcheck") || !strings.Contains(s.Detail, "not checked") || !strings.Contains(s.Detail, "without") {
			t.Fatalf("the detail does not say what was and what was not checked: %q", s.Detail)
		}
	})

	t.Run("amcheck at zero is off", func(t *testing.T) {
		res, err := r.eng.Verify(ctx, r.lin, full, engine.VerifyRestore)
		if err != nil || !res.OK {
			t.Fatalf("%+v %v", res, err)
		}
		for _, s := range res.Steps {
			if strings.HasPrefix(s.Name, "amcheck") {
				t.Fatalf("amcheck ran with no limit set: %+v", s)
			}
		}
	})

	run := &tablerestore.Runner{Eng: r.eng, BinDir: pgtest.BinDir(), ScratchRoot: filepath.Join(r.in.Root, "sc-table")}
	live := liveTarget{r}
	point := engine.RecoveryTarget{Kind: engine.TargetLatest}
	missing := tablerestore.Object{Schema: "public", Table: "no_such_table"}
	scratchDirs := func() []string {
		var out []string
		entries, _ := os.ReadDir(filepath.Join(r.in.Root, "sc-table"))
		for _, e := range entries {
			out = append(out, e.Name())
		}
		return out
	}

	t.Run("a restore that fails removes its scratch directory", func(t *testing.T) {
		_, err := run.RestoreTable(ctx, r.lin, full, point, "withamcheck", missing, tablerestore.Object{Schema: "public", Table: "back"}, live, "withamcheck")
		if err == nil {
			t.Fatal("the restore of a table that does not exist succeeded")
		}
		if strings.Contains(err.Error(), "kept at") || len(scratchDirs()) != 0 {
			t.Fatalf("a failed restore kept its directory by default: %v %v", err, scratchDirs())
		}
	})

	t.Run("restore.keepScratchOnFailure keeps it and names it", func(t *testing.T) {
		kctx := engine.WithLimits(ctx, engine.Limits{KeepScratchOnFailure: true})
		_, err := run.RestoreTable(kctx, r.lin, full, point, "withamcheck", missing, tablerestore.Object{Schema: "public", Table: "back"}, live, "withamcheck")
		if err == nil || !strings.Contains(err.Error(), "the scratch directory is kept at") {
			t.Fatalf("%v", err)
		}
		kept := scratchDirs()
		if len(kept) != 1 {
			t.Fatalf("kept directories: %v", kept)
		}
		if _, serr := os.Stat(filepath.Join(r.in.Root, "sc-table", kept[0], "pgdata", "PG_VERSION")); serr != nil {
			t.Fatalf("what was kept is not the restored directory: %v", serr)
		}
		if !strings.Contains(err.Error(), filepath.Join(r.in.Root, "sc-table", kept[0])) {
			t.Fatalf("the error does not name the directory: %v", err)
		}
	})
}

// A verification that fails after its scratch directory was made keeps the directory when restore.keepScratchOnFailure is set, and says where; without it the directory goes.
// The failure is made by a full gate: the restore into the scratch directory works, and the start of the scratch instance waits for a place that never comes.
func TestAVerificationThatFailsKeepsItsScratchDirectoryOnlyWhenAsked(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	admin := r.conn()
	r.exec(admin, `CREATE TABLE t (id int PRIMARY KEY)`, `INSERT INTO t SELECT g FROM generate_series(1, 100) g`, `CHECKPOINT`)
	full, err := r.eng.Backup(ctx, r.inst, r.lin, engine.Full, r.opts())
	if err != nil {
		t.Fatal(err)
	}
	r.exec(admin, `SELECT pg_switch_wal()`)
	release, err := native.HoldScratchPlace(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	scratchDirs := func() []string {
		var out []string
		entries, _ := os.ReadDir(filepath.Join(r.in.Root, "sc"))
		for _, e := range entries {
			out = append(out, e.Name())
		}
		return out
	}
	verify := func(keep bool) engine.VerifyResult {
		vctx, cancel := context.WithTimeout(engine.WithLimits(ctx, engine.Limits{KeepScratchOnFailure: keep, ScratchPerServer: 1}), 8*time.Second)
		defer cancel()
		res, _ := r.eng.Verify(vctx, r.lin, full, engine.VerifyRestore)
		return res
	}
	res := verify(false)
	if res.OK || stepOf(res, "start and recover") == nil {
		t.Fatalf("the verification should have failed at the start of the scratch instance: %+v", res)
	}
	if strings.Contains(res.Failure, "kept at") || len(scratchDirs()) != 0 {
		t.Fatalf("a failed verification kept its directory by default: %q %v", res.Failure, scratchDirs())
	}
	res = verify(true)
	kept := scratchDirs()
	if res.OK || len(kept) != 1 || !strings.Contains(res.Failure, "the scratch directory is kept at "+filepath.Join(r.in.Root, "sc", kept[0])) {
		t.Fatalf("%q %v", res.Failure, kept)
	}
	if _, err := os.Stat(filepath.Join(r.in.Root, "sc", kept[0], "pgdata", "PG_VERSION")); err != nil {
		t.Fatalf("what was kept is not the restored directory: %v", err)
	}
}
