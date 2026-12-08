// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

const walSeg = 16 << 20

// fillExpireRepo writes two chains into the repository of the rig, as the native engine's own test does (a full backup and an incremental one on day 0 and 1, another
// pair on day 20 and 21 of January 2026, twelve WAL segments), and records them in the catalogue.
func fillExpireRepo(t *testing.T, r *rig, eng *native.Engine) []catalog.Backup {
	t.Helper()
	ctx := context.Background()
	lr := r.tasks.local(r.spec)
	if err := os.MkdirAll(r.spec.Directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := eng.RepositoryInit(ctx, lr, engine.Identity{ClusterID: "c1"}); err != nil {
		t.Fatal(err)
	}
	lin := repo.Lineage{GroupID: 0, SystemIdentifier: "42"}
	st, err := eng.Store(lr)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cat, err := catalog.EnsureLineage(ctx, r.sys, r.repoID, lin, "t")
	if err != nil {
		t.Fatal(err)
	}
	var out []catalog.Backup
	mk := func(day int, incr bool, parent string, startSeg int) {
		rec := repo.BackupRecord{Lineage: lin, Label: repo.NewLabel(base.AddDate(0, 0, day), incr), Kind: repo.KindFull, ParentLabel: parent, PGMajor: 18, Timeline: 1,
			WALSegmentSize: walSeg, Files: 1, StartLSN: repo.FormatLSN(uint64(startSeg) * walSeg), EndLSN: repo.FormatLSN(uint64(startSeg)*walSeg + walSeg/2),
			WALRanges: []repo.WALRange{{Timeline: 1, StartLSN: repo.FormatLSN(uint64(startSeg) * walSeg), EndLSN: repo.FormatLSN(uint64(startSeg)*walSeg + walSeg/2)}}}
		if incr {
			rec.Kind = repo.KindIncremental
		}
		if _, err := st.Put(ctx, repo.BackupDataKey(lin, rec.Label, "backup_manifest"), strings.NewReader("m"), repo.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := repo.WriteBackupComplete(ctx, st, rec); err != nil {
			t.Fatal(err)
		}
		b, err := catalog.UpsertBackup(ctx, r.sys, cat.ID, nil, rec, "t")
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	mk(0, false, "", 2)
	mk(1, true, out[0].Label, 4)
	mk(20, false, "", 8)
	mk(21, true, out[2].Label, 10)
	for n := 1; n <= 12; n++ {
		w, _ := repo.ParseWALName(fmt.Sprintf("00000001%08X%08X", 0, n))
		if _, err := st.Put(ctx, repo.ArchiveKey(lin, w, ".gz"), strings.NewReader("w"), repo.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.sys.Exec(ctx, `INSERT INTO kingres_cp.backup_retention (repository_id, policy, actor) VALUES ($1, '{"fullCount":1,"fullDays":5}'::jsonb, 't')`, r.repoID); err != nil {
		t.Fatal(err)
	}
	return out
}

func states(t *testing.T, r *rig) map[string]string {
	t.Helper()
	m := map[string]string{}
	for _, b := range r.backups() {
		m[b.Label] = b.State
	}
	return m
}

// The expiry deletes the oldest chain whole, tail first, records it, and never touches what a verified backup or a running backup needs or what follows a failed
// verification (design 11.3). The dry run says the same and changes nothing.
func TestTheExpiryAppliesTheRetentionAndHoldsAfterAFailedVerification(t *testing.T) {
	ne := native.New(native.Options{})
	fake := engine.NewFake()
	r := newRig(t, fake, fake, ne, map[int]string{0: "a"})
	ctx := context.Background()
	bs := fillExpireRepo(t, r, ne)
	f1, i1, f2, i2 := bs[0], bs[1], bs[2], bs[3]
	in := ExpireInput{RepositoryID: r.repoID}

	// the dry run
	var plan ExpirePlan
	if err := r.tasks.Sys(ctx, func(c *pgx.Conn) error {
		var err error
		plan, err = ExpireRepository(ctx, c, ne, r.spec, r.tasks.local(r.spec), time.Now(), true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(plan.Expired) != 2 || plan.Expired[0] != i1.Label || plan.Expired[1] != f1.Label || len(plan.Kept) != 2 || plan.WALDeleted != 7 || plan.Reasons[f2.Label] == "" {
		t.Fatalf("%+v", plan)
	}
	for _, s := range states(t, r) {
		if s != "complete" {
			t.Fatalf("a dry run changed the catalogue: %v", states(t, r))
		}
	}

	// the newest verified backup stays with its chain, whatever the numbers say
	if err := catalog.SetBackupState(ctx, r.sys, i1.ID, "verified"); err != nil {
		t.Fatal(err)
	}
	if err := r.tasks.Sys(ctx, func(c *pgx.Conn) error {
		var err error
		plan, err = ExpireRepository(ctx, c, ne, r.spec, r.tasks.local(r.spec), time.Now(), true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(plan.Expired) != 0 || len(plan.Kept) != 4 {
		t.Fatalf("a verified backup was expired: %+v", plan)
	}
	if err := catalog.SetBackupState(ctx, r.sys, i1.ID, "complete"); err != nil {
		t.Fatal(err)
	}

	// a failed verification holds the expiry for half an hour: the old backups are the evidence
	if err := catalog.SetBackupState(ctx, r.sys, i2.ID, "verify_failed"); err != nil {
		t.Fatal(err)
	}
	tk := r.run(KindExpire, SubjectExpire, "1", in)
	if tk.State != task.Done || !strings.Contains(tk.Detail, "verification failed") || !strings.Contains(tk.Detail, "expired 0") {
		t.Fatalf("%s %+v %q", tk.State, tk.Error, tk.Detail)
	}
	if got, _ := ne.List(ctx, engine.Lineage{Repository: r.tasks.local(r.spec), GroupID: 0, SystemIdentifier: "42"}); len(got) != 4 {
		t.Fatalf("the expiry deleted during the hold: %d backups left", len(got))
	}
	// ... and after the hold it goes on
	if _, err := r.sys.Exec(ctx, `UPDATE kingres_cp.backup_backup SET state = 'complete', updated_at = now() - interval '1 hour' WHERE id = $1`, i2.ID); err != nil {
		t.Fatal(err)
	}
	tk = r.run(KindExpire, SubjectExpire, "1", in)
	if tk.State != task.Done || !strings.Contains(tk.Detail, "expired 2") {
		t.Fatalf("%s %+v %q", tk.State, tk.Error, tk.Detail)
	}
	st := states(t, r)
	if st[f1.Label] != "expired" || st[i1.Label] != "expired" || st[f2.Label] != "complete" || st[i2.Label] != "complete" {
		t.Fatalf("%v", st)
	}
	got, _ := ne.List(ctx, engine.Lineage{Repository: r.tasks.local(r.spec), GroupID: 0, SystemIdentifier: "42"})
	if len(got) != 2 || got[0].Label != f2.Label {
		t.Fatalf("%+v", got)
	}
	// a second expiry has nothing to do
	if tk = r.run(KindExpire, SubjectExpire, "1", in); tk.State != task.Done || !strings.Contains(tk.Detail, "expired 0") {
		t.Fatalf("%s %q", tk.State, tk.Detail)
	}
}

// stubVerify answers the verification with a fixed result.
type stubVerify struct {
	*engine.Fake
	res   engine.VerifyResult
	err   error
	label string
	level engine.VerifyLevel
}

func (s *stubVerify) Verify(_ context.Context, _ engine.Lineage, ref engine.BackupRef, level engine.VerifyLevel) (engine.VerifyResult, error) {
	s.label, s.level = ref.Label, level
	return s.res, s.err
}

func TestAVerificationRecordsItsResultOnTheBackup(t *testing.T) {
	ne := native.New(native.Options{})
	stub := &stubVerify{Fake: engine.NewFake(), res: engine.VerifyResult{Level: 2, OK: true, Proves: "the backup restores and answers queries"}}
	r := newRig(t, stub, stub, stub, map[int]string{0: "a"})
	ctx := context.Background()
	bs := fillExpireRepo(t, r, ne)
	b := bs[2]
	verify := func(level int) task.Task {
		return r.run(KindVerify, SubjectVerify, fmt.Sprint(b.ID), VerifyInput{BackupID: b.ID, Level: level})
	}
	count := func() (n int) {
		_ = r.sys.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.backup_verification WHERE backup_id = $1`, b.ID).Scan(&n)
		return n
	}

	tk := verify(2)
	if tk.State != task.Done || states(t, r)[b.Label] != "verified" || stub.label != b.Label || stub.level != 2 || count() != 1 || !strings.Contains(tk.Detail, "restores") {
		t.Fatalf("%s %+v %v %q %d", tk.State, tk.Error, states(t, r), stub.label, stub.level)
	}
	var verifiedAt *time.Time
	_ = r.sys.QueryRow(ctx, `SELECT verified_at FROM kingres_cp.backup_backup WHERE id = $1`, b.ID).Scan(&verifiedAt)
	if verifiedAt == nil {
		t.Fatal("a verified backup has no verification time")
	}

	// a failed check ends the task and the backup is verify_failed, with the first failed step in the record
	stub.res = engine.VerifyResult{Level: 1, OK: false, Failure: "object data/base/1 does not match its digest"}
	tk = verify(1)
	if tk.State != task.Failed || tk.Error == nil || tk.Error.Code != "verify_failed" || !strings.Contains(tk.Error.Message, "digest") || states(t, r)[b.Label] != "verify_failed" || count() != 2 {
		t.Fatalf("%s %+v %v", tk.State, tk.Error, states(t, r))
	}
	// an engine error is a failed verification too, never a pass
	stub.res, stub.err = engine.VerifyResult{OK: true}, errors.New("the scratch instance did not start")
	if tk = verify(2); tk.State != task.Failed || states(t, r)[b.Label] != "verify_failed" {
		t.Fatalf("%s %+v %v", tk.State, tk.Error, states(t, r))
	}
	// a level that does not exist and a backup that does not exist
	stub.err = nil
	if tk = verify(7); tk.State != task.Failed || tk.Error.Code != "bad_input" {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	if tk = r.run(KindVerify, SubjectVerify, "999", VerifyInput{BackupID: 999, Level: 1}); tk.State != task.Failed || tk.Error.Code != "not_found" {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	// a verification that was cancelled puts the backup back to complete
	if err := catalog.SetBackupState(ctx, r.sys, b.ID, "verifying"); err != nil {
		t.Fatal(err)
	}
	in, _ := json.Marshal(VerifyInput{BackupID: b.ID, Level: 2})
	r.tasks.verifyOnFail(ctx, task.Task{Kind: KindVerify, Input: in})
	if states(t, r)[b.Label] != "complete" {
		t.Fatalf("%v", states(t, r))
	}
}
