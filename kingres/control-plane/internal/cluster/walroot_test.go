// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
)

// The WAL root at the setup and the join (phase 20): the one accepted path, the size, the check and the preparation.

type tHost struct {
	mounted bool
	files   map[string]string
	probes  int
}

func (tHost) InContainer() bool { return false }
func (h *tHost) Open(string) (walcheck.Facts, bool, error) {
	return walcheck.Facts{IsDir: true, Dev: 2, ParentDev: 1, Mode: 0o700, FsType: "ext4", FreeBytes: 1 << 40}, true, nil
}
func (h *tHost) Mounts() ([]walcheck.Mount, error) {
	if !h.mounted {
		return nil, nil
	}
	return []walcheck.Mount{{Point: walcheck.Root, Source: "/dev/sdb1", FsType: "ext4"}}, nil
}
func (h *tHost) List(string) ([]string, error) {
	var out []string
	for n := range h.files {
		out = append(out, n)
	}
	return out, nil
}
func (h *tHost) ReadFile(p string) ([]byte, error) {
	if v, ok := h.files[p[len(walcheck.Root)+1:]]; ok {
		return []byte(v), nil
	}
	return nil, errors.New("absent")
}
func (h *tHost) Probe(string) error  { h.probes++; return nil }
func (tHost) SELinuxEnforcing() bool { return false }
func (tHost) ServiceUID() int        { return 0 }

func TestOnlyTheWalRootIsAcceptedAtTheSetupAndTheJoin(t *testing.T) {
	root, other := walcheck.Root, "/mnt/fast"
	req := api.InitClusterRequest{ClusterName: "c", Admin: api.AdminAccount{Username: "admin", Password: "a-long-password-1"}, MemoryQuota: api.MemoryQuota{TotalMegabytes: 1024}}
	req.DataPaths.DataDirectory = t.TempDir()
	has := func(errs []FieldError) bool {
		for _, e := range errs {
			if e.Field == "/dataPaths/walDirectory" {
				return true
			}
		}
		return false
	}
	req.DataPaths.WalDirectory = &root
	if has(ValidateInit(req, req.DataPaths.DataDirectory)) {
		t.Fatal("the WAL root is refused")
	}
	req.DataPaths.WalDirectory = &other
	errs := ValidateInit(req, req.DataPaths.DataDirectory)
	if !has(errs) {
		t.Fatal("another directory is accepted")
	}
	for _, e := range errs {
		if e.Field == "/dataPaths/walDirectory" && e.Code != "outside_wal_root" {
			t.Fatalf("code %q", e.Code)
		}
	}
	jr := api.JoinClusterRequest{ExistingNodeAddress: "10.0.0.1:8080", Admin: api.AdminAccount{Username: "admin", Password: "x"}}
	jr.DataPaths.DataDirectory = req.DataPaths.DataDirectory
	jr.DataPaths.WalDirectory = &other
	if !has(ValidateJoin(jr, jr.DataPaths.DataDirectory)) {
		t.Fatal("the join accepts another directory")
	}
	jr.DataPaths.WalDirectory = &root
	if has(ValidateJoin(jr, jr.DataPaths.DataDirectory)) {
		t.Fatal("the join refuses the WAL root")
	}
}

func TestTheSizeTheSetupNeeds(t *testing.T) {
	const gib = int64(1) << 30
	// one instance: its max_wal_size, the slot of one standby (4 GiB) and one max_wal_size as the margin
	if got, want := SetupWalNeed(1), 1*gib+4*gib+1*gib; got != want {
		t.Fatalf("one standby: %d, want %d", got, want)
	}
	if got, want := SetupWalNeed(0), 2*gib; got != want {
		t.Fatalf("no standby: %d, want %d", got, want)
	}
	if SetupWalNeed(2) <= SetupWalNeed(1) {
		t.Fatal("more standbys must need more")
	}
}

func TestTheSetupChecksTheRootAndPreparesItOnce(t *testing.T) {
	h := &tHost{mounted: false, files: map[string]string{}}
	s := &Service{cfg: Config{ServerHost: "s1"}}
	s.SetWalLocal(walcheck.Local{Host: h, Write: func(p string, b []byte) error { h.files[p[len(walcheck.Root)+1:]] = string(b); return nil }})
	r := s.CheckWalDirectory(walcheck.Root, 1)
	if r.OK || len(r.Reasons) == 0 || r.Reasons[0].Code != walcheck.NotAMountPoint {
		t.Fatalf("nothing is mounted: %+v", r)
	}
	if h.probes != 0 {
		t.Fatal("a file was written in a directory that was refused")
	}
	if r := s.CheckWalDirectory("/mnt/x", 1); r.OK || r.Reasons[0].Code != walcheck.OutsideWalRoot {
		t.Fatalf("outside the root: %+v", r)
	}
	h.mounted = true
	if r := s.CheckWalDirectory(walcheck.Root, 1); !r.OK || r.MountSource != "/dev/sdb1" {
		t.Fatalf("mounted: %+v", r)
	}
	dev, err := s.prepareWalRoot("c1", 1)
	if err != nil || dev != "/dev/sdb1 ext4" {
		t.Fatalf("prepare: %q %v", dev, err)
	}
	if h.files[walcheck.RootMarker] != walcheck.MarkerText("c1", "s1") {
		t.Fatalf("marker: %q", h.files[walcheck.RootMarker])
	}
	// a second preparation of the same cluster changes nothing; another cluster's marker is refused (a root that holds files of somebody else)
	h.files["1"] = "an instance directory of another cluster"
	if _, err := s.prepareWalRoot("c1", 1); err == nil {
		t.Fatal("a root that holds something that is not ours was prepared")
	}
}

// The join counts the allowance of other features that the leader sends for the one instance it creates.
func TestSetupWalNeedWithCountsTheAllowance(t *testing.T) {
	if got, want := SetupWalNeedWith(1, 1<<30), SetupWalNeed(1)+1<<30; got != want {
		t.Fatalf("%d want %d", got, want)
	}
	if SetupWalNeedWith(1, 0) != SetupWalNeed(1) {
		t.Fatal("no allowance: the same")
	}
}
