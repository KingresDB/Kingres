// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package enable_test

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/abandon"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/enable"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// fakeInstances records what is done to the instances; no PostgreSQL is involved.
type fakeInstances struct {
	blocks   map[int]*instance.BackupBlock
	access   map[int]bool
	reloads  int
	updateFn error
}

func newFake() *fakeInstances {
	return &fakeInstances{blocks: map[int]*instance.BackupBlock{}, access: map[int]bool{}}
}

func (f *fakeInstances) UpdateManaged(_ context.Context, id int, fn func(*instance.ManagedSettings) error) error {
	if f.updateFn != nil {
		return f.updateFn
	}
	var s instance.ManagedSettings
	s.Backup = f.blocks[id]
	if err := fn(&s); err != nil {
		return err
	}
	f.blocks[id] = s.Backup
	return nil
}
func (f *fakeInstances) SetBackupAccess(id int, on bool) error { f.access[id] = on; return nil }
func (f *fakeInstances) Reload(context.Context, int) error {
	f.reloads++
	return instance.ErrNotRunning
}

func config(t *testing.T) (enable.Config, repo.Lineage) {
	t.Helper()
	dir := t.TempDir()
	return enable.Config{Helper: "/opt/kingres/bin/kingres-backup", DataDir: dir, Repository: archive.RepoRef{Kind: "directory", Path: dir + "/r"}, ClusterID: "c1", Settings: settings.Defaults()},
		repo.Lineage{GroupID: 2, SystemIdentifier: "7714"}
}

// An instance made after the switch-on is staged from the file of the server (design 9.3), exactly once, and a primary and a standby differ only in the summarizer.
func TestProvisionStagesAnInstanceFromTheFileOfTheServer(t *testing.T) {
	cfg, lin := config(t)
	ctx := context.Background()
	m := newFake()
	prov := func(id int, primary bool) (bool, error) {
		return enable.Provision(ctx, m, cfg.DataDir, enable.Instance{ID: id, Primary: primary, Lineage: lin})
	}

	// a server that is switched off stages nothing
	if ok, err := prov(5, true); ok || err != nil || len(m.blocks) != 0 {
		t.Fatalf("a server without the file: %v %v %v", ok, err, m.blocks)
	}
	// the switch-on of a server with no instance writes the file and nothing else
	if res, err := enable.Enable(ctx, m, cfg, nil, nil); err != nil || len(res) != 0 || len(m.blocks) != 0 {
		t.Fatalf("%v %v %v", res, err, m.blocks)
	}
	if ok, err := prov(5, true); !ok || err != nil {
		t.Fatalf("the primary: %v %v", ok, err)
	}
	if ok, err := prov(6, false); !ok || err != nil {
		t.Fatalf("the standby: %v %v", ok, err)
	}
	for id, summarize := range map[int]bool{5: true, 6: false} {
		b := m.blocks[id]
		if b == nil || b.Instance != id || b.Helper != cfg.Helper || b.DataDir != cfg.DataDir || b.Summarize != summarize || !m.access[id] {
			t.Errorf("instance %d: %+v access %v", id, b, m.access[id])
		}
		st, err := archive.ReadState(archive.StatePath(cfg.DataDir, false, id))
		if err != nil || st.State != archive.StateActive || st.Lineage != lin || st.ClusterID != "c1" || st.Compression != "gzip" || st.Repository.Path != cfg.Repository.Path {
			t.Errorf("instance %d: %+v %v", id, st, err)
		}
	}
	if m.reloads != 0 {
		t.Errorf("a provision reloaded an instance %d times: it is about to start", m.reloads)
	}

	// a second start writes nothing: the block is what it was, even when the file of the server has changed
	before := *m.blocks[5]
	cfg.Settings.Archive.TimeoutSeconds = 99
	if _, err := enable.Enable(ctx, m, cfg, nil, nil); err != nil {
		t.Fatal(err)
	}
	if ok, err := prov(5, true); ok || err != nil || *m.blocks[5] != before {
		t.Fatalf("a repeated start: %v %v %+v", ok, err, m.blocks[5])
	}

	// an abandoned instance stays abandoned
	st, _ := archive.ReadState(archive.StatePath(cfg.DataDir, false, 6))
	st.State, st.Abandoned = archive.StateOff, true
	if err := archive.WriteState(archive.StatePath(cfg.DataDir, false, 6), st); err != nil {
		t.Fatal(err)
	}
	if err := abandon.Append(cfg.DataDir, abandon.Entry{Instance: 6, Kind: abandon.KindArchive, Lineage: lin}); err != nil {
		t.Fatal(err)
	}
	if ok, err := prov(6, false); ok || err != nil {
		t.Fatalf("an abandoned instance: %v %v", ok, err)
	}
	if st, _ = archive.ReadState(archive.StatePath(cfg.DataDir, false, 6)); st.State != archive.StateOff || !st.Abandoned {
		t.Fatalf("%+v", st)
	}

	// after the switch-off an instance made later is not staged
	if _, err := enable.Disable(ctx, m, cfg.DataDir, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(enable.ConfigPath(cfg.DataDir)); err == nil {
		t.Fatal("the switch-off left the file of the server")
	}
	if ok, err := prov(7, true); ok || err != nil || m.blocks[7] != nil {
		t.Fatalf("after the switch-off: %v %v %+v", ok, err, m.blocks[7])
	}
}

// A failure is an error, never a silent start without the archive; a lineage that is not valid is refused before anything is written.
func TestProvisionRefusesWhatItCannotStage(t *testing.T) {
	cfg, lin := config(t)
	ctx := context.Background()
	m := newFake()
	if _, err := enable.Enable(ctx, m, cfg, nil, nil); err != nil {
		t.Fatal(err)
	}
	if ok, err := enable.Provision(ctx, m, cfg.DataDir, enable.Instance{ID: 5, Lineage: repo.Lineage{GroupID: 1, SystemIdentifier: "not a number"}}); ok || err == nil {
		t.Fatalf("a bad lineage: %v %v", ok, err)
	}
	if _, err := os.Stat(archive.StatePath(cfg.DataDir, false, 5)); err == nil {
		t.Fatal("a refused instance has a state file")
	}
	m.updateFn = errors.New("the managed settings cannot be written")
	if ok, err := enable.Provision(ctx, m, cfg.DataDir, enable.Instance{ID: 5, Lineage: lin}); ok || err == nil {
		t.Fatalf("a failing write: %v %v", ok, err)
	}
	// a file of the server that cannot be read is an error and not "the feature is off"
	if err := os.WriteFile(enable.ConfigPath(cfg.DataDir), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := enable.Provision(ctx, newFake(), cfg.DataDir, enable.Instance{ID: 9, Lineage: lin}); err == nil {
		t.Fatal("a broken file of the server was taken for a server that is switched off")
	}
}

// A change of archive.timeoutSeconds reaches the block of every instance that archives, and only the instances whose value changed are reloaded (issue 72).
func TestApplyArchiveTimeoutChangesOnlyWhatDiffers(t *testing.T) {
	ctx := context.Background()
	m := newFake()
	m.blocks[1] = &instance.BackupBlock{Instance: 1, TimeoutSeconds: 300}
	m.blocks[2] = &instance.BackupBlock{Instance: 2, TimeoutSeconds: 60}
	m.blocks[3] = &instance.BackupBlock{Instance: 3, TimeoutSeconds: 300, Off: true}
	got, err := enable.ApplyArchiveTimeout(ctx, m, []int{1, 2, 3, 4}, 60)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != 1 {
		t.Fatalf("changed %v, want [1]", got)
	}
	if m.blocks[1].TimeoutSeconds != 60 || m.blocks[3].TimeoutSeconds != 300 || m.blocks[4] != nil {
		t.Errorf("blocks %+v %+v %+v", m.blocks[1], m.blocks[3], m.blocks[4])
	}
	if m.reloads != 1 {
		t.Errorf("reloads %d, want 1", m.reloads)
	}
	if got, _ := enable.ApplyArchiveTimeout(ctx, m, []int{1, 2}, 60); len(got) != 0 || m.reloads != 1 {
		t.Errorf("repeated: %v %d", got, m.reloads)
	}
}

// A leader of release 0.4.0 does not send archive.timeoutSeconds (0): the follower keeps the value it has (review of 0.4.1, M1).
func TestApplyArchiveTimeoutIgnoresAnAbsentValue(t *testing.T) {
	m := newFake()
	m.blocks[1] = &instance.BackupBlock{Instance: 1, TimeoutSeconds: 300}
	for _, v := range []int{0, -5} {
		got, err := enable.ApplyArchiveTimeout(context.Background(), m, []int{1}, v)
		if err != nil || len(got) != 0 || m.blocks[1].TimeoutSeconds != 300 || m.reloads != 0 {
			t.Fatalf("value %d: %v %v %+v reloads %d", v, got, err, m.blocks[1], m.reloads)
		}
	}
}

// An instance whose group is not known is staged awaiting its group, with the block in its managed file, and CompleteGroup makes it active once; a changed system identifier
// is refused.
func TestProvisionAwaitsTheGroupAndCompleteGroupActivates(t *testing.T) {
	cfg, lin := config(t)
	ctx := context.Background()
	m := newFake()
	if _, err := enable.Enable(ctx, m, cfg, nil, nil); err != nil {
		t.Fatal(err)
	}
	waiting := enable.Instance{ID: 8, Primary: true, GroupUnknown: true, Lineage: repo.Lineage{SystemIdentifier: lin.SystemIdentifier}}
	if ok, err := enable.Provision(ctx, m, cfg.DataDir, waiting); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	st, err := archive.ReadState(archive.StatePath(cfg.DataDir, false, 8))
	if err != nil || st.State != archive.StateAwaitGroup || m.blocks[8] == nil || !m.access[8] {
		t.Fatalf("%+v %v %+v", st, err, m.blocks[8])
	}
	if ok, err := enable.CompleteGroup(cfg.DataDir, enable.Instance{ID: 8, Lineage: repo.Lineage{GroupID: 3, SystemIdentifier: "999"}}); ok || err == nil {
		t.Fatalf("another system identifier: %v %v", ok, err)
	}
	if ok, err := enable.CompleteGroup(cfg.DataDir, enable.Instance{ID: 8, Lineage: repo.Lineage{GroupID: 3, SystemIdentifier: lin.SystemIdentifier}}); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	if st, err = archive.ReadState(archive.StatePath(cfg.DataDir, false, 8)); err != nil || st.State != archive.StateActive || st.Lineage.GroupID != 3 {
		t.Fatalf("%+v %v", st, err)
	}
	if ok, err := enable.CompleteGroup(cfg.DataDir, enable.Instance{ID: 8, Lineage: repo.Lineage{GroupID: 3, SystemIdentifier: lin.SystemIdentifier}}); ok || err != nil {
		t.Fatalf("a second completion: %v %v", ok, err)
	}
}
