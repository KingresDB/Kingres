// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package abandon_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/abandon"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

type fakeInst struct {
	blk     instance.BackupBlock
	reloads int
	err     error
}

func (f *fakeInst) UpdateManaged(_ context.Context, _ int, fn func(*instance.ManagedSettings) error) error {
	s := instance.ManagedSettings{Backup: &f.blk}
	if err := fn(&s); err != nil {
		return err
	}
	f.blk = *s.Backup
	return nil
}
func (f *fakeInst) Reload(context.Context, int) error { f.reloads++; return f.err }

func setup(t *testing.T) (string, *fakeInst) {
	dir := t.TempDir()
	st := archive.State{Instance: 3, State: archive.StateActive, Repository: archive.RepoRef{Kind: "directory", Path: "/r"}, ClusterID: "c", Lineage: repo.Lineage{GroupID: 2, SystemIdentifier: "77"}}
	if err := archive.WriteState(archive.StatePath(dir, false, 3), st); err != nil {
		t.Fatal(err)
	}
	return dir, &fakeInst{blk: instance.BackupBlock{Instance: 3, Summarize: true}}
}

func TestTheTypedConfirmationAndTheReasonAreRequired(t *testing.T) {
	dir, m := setup(t)
	now := time.Now()
	for _, r := range []abandon.Request{
		{Instance: 3, Confirm: "", Reason: "x"},
		{Instance: 3, Confirm: "abandon", Reason: "x"},
		{Instance: 3, Confirm: "4 abandon", Reason: "x"},
		{Instance: 3, Confirm: "3 summaries-off", Reason: "x"},
		{Instance: 3, Confirm: "3 abandon", Reason: " "},
	} {
		if _, did, err := abandon.Archive(context.Background(), m, dir, r, now); err == nil || did {
			t.Errorf("%+v was accepted", r)
		}
	}
	if st, _ := archive.ReadState(archive.StatePath(dir, false, 3)); st.State != archive.StateActive || m.reloads != 0 {
		t.Fatalf("a refused request changed something: %+v", st)
	}
	if es, _ := abandon.ReadJournal(dir); len(es) != 0 {
		t.Fatalf("a refused request wrote the journal: %+v", es)
	}
	if _, _, err := abandon.SummariesOff(context.Background(), m, dir, abandon.Request{Instance: 3, Confirm: "3 abandon", Reason: "x"}, now); err == nil {
		t.Fatal("the summaries exit took the confirmation of the abandon")
	}
}

// R4: no exit drops WAL without a record. The journal line comes first, so a failure after it leaves the record and a failure before it leaves the files as they were.
func TestTheJournalIsWrittenBeforeTheStateFile(t *testing.T) {
	dir, m := setup(t)
	if err := os.MkdirAll(filepath.Join(dir, "backup"), 0o700); err != nil {
		t.Fatal(err)
	}
	// the journal cannot be written: nothing else may change
	if err := os.Mkdir(abandon.JournalPath(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := abandon.Archive(context.Background(), m, dir, abandon.Request{Instance: 3, Confirm: "3 abandon", Reason: "x"}, time.Now()); err == nil {
		t.Fatal("no error")
	}
	if st, _ := archive.ReadState(archive.StatePath(dir, false, 3)); st.State != archive.StateActive || st.Abandoned || !m.blk.Summarize {
		t.Fatalf("the state changed although the journal could not be written: %+v", st)
	}
}

func TestTheAbandonAndTheSummariesExit(t *testing.T) {
	dir, m := setup(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	// the summaries first: the archive is untouched
	e, did, err := abandon.SummariesOff(ctx, m, dir, abandon.Request{Instance: 3, Confirm: "3 summaries-off", Reason: "pg_wal fills", Actor: "root"}, now)
	if err != nil || !did || e.Kind != abandon.KindSummaries || m.blk.Summarize || m.reloads != 1 {
		t.Fatalf("%+v %v %v %+v", e, did, err, m)
	}
	st, _ := archive.ReadState(archive.StatePath(dir, false, 3))
	if !st.SummariesOff || st.State != archive.StateActive || st.Abandoned {
		t.Fatalf("%+v", st)
	}
	if _, did, _ := abandon.SummariesOff(ctx, m, dir, abandon.Request{Instance: 3, Confirm: "3 summaries-off", Reason: "again"}, now); did {
		t.Fatal("repeated")
	}
	// the abandon: the state off, the instance reloaded, the lineage in the entry
	e, did, err = abandon.Archive(ctx, m, dir, abandon.Request{Instance: 3, Confirm: "3 abandon", Reason: "the repository is gone", Actor: "root"}, now)
	if err != nil || !did || e.Lineage.GroupID != 2 || e.Lineage.SystemIdentifier != "77" {
		t.Fatalf("%+v %v %v", e, did, err)
	}
	st, _ = archive.ReadState(archive.StatePath(dir, false, 3))
	if st.State != archive.StateOff || !st.Abandoned {
		t.Fatalf("%+v", st)
	}
	es, _ := abandon.ReadJournal(dir)
	if len(es) != 2 || es[0].Kind != abandon.KindSummaries || es[1].Kind != abandon.KindArchive {
		t.Fatalf("%+v", es)
	}
	// the helper now drops and counts (R4)
	src := filepath.Join(t.TempDir(), "000000020000000000000005")
	_ = os.WriteFile(src, []byte("x"), 0o600)
	if code := (&archive.Helper{DataDir: dir}).Push(ctx, 3, src); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if st, _ = archive.ReadState(archive.StatePath(dir, false, 3)); st.Dropped != 1 {
		t.Fatalf("%+v", st)
	}
	// the summaries come back only when asked
	if err := abandon.ResumeSummaries(dir, 3); err != nil {
		t.Fatal(err)
	}
	if st, _ = archive.ReadState(archive.StatePath(dir, false, 3)); st.SummariesOff {
		t.Fatal("still off")
	}
}

func TestAnInstanceThatIsNotRunningTakesTheFileAtItsStart(t *testing.T) {
	dir, m := setup(t)
	m.err = instance.ErrNotRunning
	if _, did, err := abandon.Archive(context.Background(), m, dir, abandon.Request{Instance: 3, Confirm: "3 abandon", Reason: "x"}, time.Now()); err != nil || !did || m.blk.Summarize {
		t.Fatalf("%v %v", did, err)
	}
	dir2, m2 := setup(t)
	m2.err = errors.New("pg_ctl reload: boom")
	e, did, err := abandon.Archive(context.Background(), m2, dir2, abandon.Request{Instance: 3, Confirm: "3 abandon", Reason: "x"}, time.Now())
	if err == nil || !did || e.Kind != abandon.KindArchive {
		t.Fatalf("a failed reload must be reported, with the abandon recorded: %v %v", did, err)
	}
}

type alerts struct{ raised, cleared []string }

func (a *alerts) Raise(_ context.Context, kind, sev, subject, msg string) error {
	a.raised = append(a.raised, kind+"|"+sev+"|"+subject)
	return nil
}
func (a *alerts) Clear(_ context.Context, kind, subject string) error {
	a.cleared = append(a.cleared, kind+"|"+subject)
	return nil
}

func TestTheJournalIsHandledOnceAndAcknowledgedEntryByEntry(t *testing.T) {
	dir := t.TempDir()
	lin := repo.Lineage{GroupID: 2, SystemIdentifier: "77"}
	for i := 0; i < 3; i++ {
		if err := abandon.Append(dir, abandon.Entry{Instance: 3, Kind: abandon.KindSummaries, Actor: "a", Reason: "r", Lineage: lin}); err != nil {
			t.Fatal(err)
		}
	}
	al := &alerts{}
	var audited int
	failAt := 2
	h := &abandon.Handler{Alerts: al, Host: "s1", Audit: func(context.Context, abandon.Entry) error {
		audited++
		if audited == failAt {
			return errors.New("the audit log is down")
		}
		return nil
	}}
	done, err := h.Reconcile(context.Background(), dir)
	if err == nil || len(done) != 1 {
		t.Fatalf("%d %v", len(done), err)
	}
	if p, total, _ := abandon.Pending(dir); len(p) != 2 || total != 3 {
		t.Fatalf("pending %d of %d", len(p), total)
	}
	failAt = 0
	done, err = h.Reconcile(context.Background(), dir)
	if err != nil || len(done) != 2 {
		t.Fatalf("%d %v", len(done), err)
	}
	if done, _ := h.Reconcile(context.Background(), dir); len(done) != 0 {
		t.Fatal("handled again")
	}
	if len(al.raised) != 4 || al.raised[0] != "summarizerStopped|critical|server:s1|aspect:instance:3" {
		t.Fatalf("%v", al.raised)
	}
}
