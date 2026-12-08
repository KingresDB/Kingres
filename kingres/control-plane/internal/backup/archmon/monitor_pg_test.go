// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package archmon_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/abandon"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archmon"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/enable"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

func waitSetting(t *testing.T, in *pgtest.Instance, name, want string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		var got string
		if err := in.Connect(t, "postgres").QueryRow(context.Background(), `SELECT setting FROM pg_settings WHERE name = $1`, name).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s is %s, wanted %s", name, got, want)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// Design 9.1a and 9.5 on a real instance: the monitor follows the role file with a reload, the reader reads the archiver and the summarizer through a safe session, and the
// local abandon writes the journal, the state file and the managed file and takes effect by a reload over the private socket.
func TestTheMonitorAndTheAbandonOnARealInstance(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the test that needs a real PostgreSQL instance")
	}
	ctx := context.Background()
	in := pgtest.Start(t, nil)
	m := in.Manager
	root := in.Root
	dataDir := filepath.Join(root, "kingresd")
	repoDir := filepath.Join(root, "repository")
	for _, d := range []string{dataDir, repoDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var sysid string
	if err := in.Connect(t, "postgres").QueryRow(ctx, `SELECT system_identifier::text FROM pg_control_system()`).Scan(&sysid); err != nil {
		t.Fatal(err)
	}
	d, err := repo.NewDirStore(repoDir, repo.DirOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Adopt(ctx, d, "cluster-test", ""); err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	cfg := enable.Config{Helper: exe, DataDir: dataDir, Repository: archive.RepoRef{Kind: "directory", Path: repoDir}, ClusterID: "cluster-test", Settings: settings.Defaults()}
	lin := repo.Lineage{GroupID: 0, SystemIdentifier: sysid}
	if _, err := enable.Enable(ctx, m, cfg, []enable.Instance{{ID: 1, Primary: true, Lineage: lin}}, nil); err != nil {
		t.Fatal(err)
	}
	waitSetting(t, in, "summarize_wal", "on")

	reader := &archmon.PGReader{Connect: func(ctx context.Context, id int) (archmon.Querier, func(), error) {
		c, err := pgx.Connect(ctx, in.DSN("postgres"))
		if err != nil {
			return nil, nil, archmon.ErrNotRunning
		}
		return c, func() { _ = c.Close(ctx) }, nil
	}}
	rd, err := reader.Read(ctx, 1, true)
	if err != nil {
		t.Fatal(err)
	}
	if !rd.SummarizeOn || rd.Summarizer == nil || rd.Summarizer.BehindBytes < 0 || rd.SegmentBytes != 16<<20 || rd.ArchiveMode != "off" || rd.Archiver.Failing() {
		t.Fatalf("%+v", rd)
	}
	mo := &archmon.Monitor{Host: "s1", DataDir: dataDir, Instances: m, Reader: reader, IDs: func() []int { return []int{1} },
		Settings: func(context.Context) (settings.Settings, error) { return settings.Defaults(), nil }}
	run := func() archmon.Report {
		rep, err := mo.Pass(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range rep.Errors {
			t.Errorf("pass error: %v", e)
		}
		return rep
	}
	conf := filepath.Join(root, "1", "pgdata", "kingres-managed.conf")
	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	rep0 := run()
	if len(rep0.Actions) != 0 || len(rep0.Findings) != 1 || rep0.Findings[0].Kind != archmon.AlertRestartPending || rep0.Findings[0].Severity != "info" ||
		len(rep0.Restarts) != 1 || !rep0.Restarts[0].ArchivePending || rep0.Restarts[0].Role != instance.RolePrimary {
		t.Fatalf("a primary with the summarizer on, archive_mode waiting for its restart: %+v", rep0)
	}

	// a demotion: the role file says standby; the monitor writes the file, reloads, and the summarizer stops
	if err := m.WriteRole(1, instance.Role{Group: 0, Role: instance.RoleStandby, Origin: instance.OriginOwn}); err != nil {
		t.Fatal(err)
	}
	rep := run()
	if len(rep.Actions) != 1 || rep.Actions[0].What != "summarizer-off" || len(rep.Findings) != 2 || rep.Findings[0].Kind != archmon.AlertSummarizerStandby {
		t.Fatalf("%+v", rep)
	}
	if !strings.Contains(read(conf), "summarize_wal = 'off'") {
		t.Fatalf("the managed file still has the summarizer on:\n%s", read(conf))
	}
	waitSetting(t, in, "summarize_wal", "off")
	if rep := run(); len(rep.Actions) != 0 || len(rep.Findings) != 1 {
		t.Fatalf("not stable after the flip: %+v", rep)
	}

	// a promotion: the new primary gets the summarizer from the next pass
	if err := m.WriteRole(1, instance.Role{Group: 0, Role: instance.RolePrimary, Origin: instance.OriginOwn}); err != nil {
		t.Fatal(err)
	}
	if rep := run(); len(rep.Actions) != 1 || rep.Actions[0].What != "summarizer-on" {
		t.Fatalf("%+v", rep)
	}
	waitSetting(t, in, "summarize_wal", "on")

	// the restart that an administrator takes ends the wait: the card has nothing to say and the alert is gone
	if err := m.Restart(ctx, 1); err != nil {
		t.Fatal(err)
	}
	waitSetting(t, in, "summarize_wal", "on")
	if rep := run(); len(rep.Findings) != 0 || len(rep.Restarts) != 1 || rep.Restarts[0].ArchivePending || len(rep.Restarts[0].Pending) != 0 {
		t.Fatalf("after the restart: %+v", rep)
	}

	// the local abandon (no system database): the typed confirmation, the journal before the files, the reload over the socket
	req := abandon.Request{Instance: 1, Confirm: "1 abandon", Reason: "a test of the exit", Actor: "tester"}
	if _, _, err := abandon.Archive(ctx, m, dataDir, abandon.Request{Instance: 1, Confirm: "abandon", Reason: "x"}, time.Now()); err == nil {
		t.Fatal("the abandon took a wrong confirmation")
	}
	if es, _ := abandon.ReadJournal(dataDir); len(es) != 0 {
		t.Fatalf("a refused abandon wrote the journal: %+v", es)
	}
	e, did, err := abandon.Archive(ctx, m, dataDir, req, time.Now())
	if err != nil || !did || e.Lineage != lin {
		t.Fatalf("%+v %v %v", e, did, err)
	}
	st, err := archive.ReadState(archive.StatePath(dataDir, false, 1))
	if err != nil || st.State != archive.StateOff || !st.Abandoned {
		t.Fatalf("%+v %v", st, err)
	}
	if !strings.Contains(read(conf), "summarize_wal = 'off'") {
		t.Fatalf("the summarizer is still on in the file:\n%s", read(conf))
	}
	waitSetting(t, in, "summarize_wal", "off")
	es, err := abandon.ReadJournal(dataDir)
	if err != nil || len(es) != 1 || es[0].Actor != "tester" || es[0].Reason != "a test of the exit" || es[0].Kind != abandon.KindArchive {
		t.Fatalf("%+v %v", es, err)
	}
	// repeated: nothing more is journalled
	if _, did, err := abandon.Archive(ctx, m, dataDir, req, time.Now()); err != nil || did {
		t.Fatalf("a repeated abandon: %v %v", did, err)
	}
	if es, _ := abandon.ReadJournal(dataDir); len(es) != 1 {
		t.Fatalf("%+v", es)
	}
	// the monitor leaves an abandoned instance as it is
	if rep := run(); len(rep.Actions) != 0 {
		t.Fatalf("%+v", rep)
	}
}
