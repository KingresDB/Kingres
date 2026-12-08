// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package enable

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
)

func TestTunablesAreTheTwoSettingsTheHelperReads(t *testing.T) {
	s := settings.Defaults()
	s.Archive.PushParallelism, s.Repository.HardFloorPercentFree = 5, 3
	if got := TunablesOf(s); got.PushParallelism != 5 || got.HardFloorPercent != 3 {
		t.Fatalf("%+v", got)
	}
}

func TestRefreshStateLaysTheSettingsOverTheInstancesAndNothingElse(t *testing.T) {
	dir := t.TempDir()
	lin := repo.Lineage{GroupID: 2, SystemIdentifier: "7000000000000000001"}
	write := func(id int, state string, abandoned bool) {
		st := archive.State{Instance: id, State: state, Repository: archive.RepoRef{Kind: "directory", Path: "/repo"}, ClusterID: "c", Lineage: lin, Compression: "none", CompressionLvl: 1,
			DeadlineSeconds: 120, Abandoned: abandoned, SummariesOff: true}
		if err := archive.WriteState(archive.StatePath(dir, false, id), st); err != nil {
			t.Fatal(err)
		}
	}
	write(1, archive.StateActive, false)
	write(2, archive.StateHold, false)
	write(3, archive.StateOff, true)
	cfg := ServerConfig{Compression: "gzip", CompressionLvl: 9, DeadlineSeconds: 30, Tunables: archive.Tunables{PushParallelism: 6, HardFloorPercent: 4}}
	n, err := RefreshState(dir, cfg)
	if err != nil || n != 2 {
		t.Fatalf("changed %d: %v", n, err)
	}
	for _, id := range []int{1, 2} {
		st, _ := archive.ReadState(archive.StatePath(dir, false, id))
		if st.Compression != "gzip" || st.CompressionLvl != 9 || st.DeadlineSeconds != 30 || st.PushParallelism != 6 || st.HardFloorPercent != 4 {
			t.Errorf("instance %d: %+v", id, st)
		}
		if st.Lineage != lin || st.Repository.Path != "/repo" || st.ClusterID != "c" {
			t.Errorf("instance %d: what is not a setting was changed: %+v", id, st)
		}
	}
	if st, _ := archive.ReadState(archive.StatePath(dir, false, 2)); st.State != archive.StateHold {
		t.Errorf("the state of a held instance changed: %s", st.State)
	}
	// an abandoned instance keeps its counters and its settings: the helper writes its file
	if st, _ := archive.ReadState(archive.StatePath(dir, false, 3)); st.Compression != "none" || !st.SummariesOff || !st.Abandoned {
		t.Errorf("an instance in the state off was touched: %+v", st)
	}
	// a second call changes nothing
	if n, err := RefreshState(dir, cfg); err != nil || n != 0 {
		t.Fatalf("a repeated refresh changed %d: %v", n, err)
	}
	// no instances is not an error
	if n, err := RefreshState(t.TempDir(), cfg); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
}
