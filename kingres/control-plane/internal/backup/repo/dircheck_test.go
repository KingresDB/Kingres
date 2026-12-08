// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repo

import (
	"errors"
	"runtime"
	"strings"
	"testing"
)

const sampleMountinfo = `22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw,errors=remount-ro
30 22 0:27 / /var/lib/kingres rw,relatime shared:5 - ext4 /dev/sdb1 rw
40 22 0:50 / /mnt/share\040one rw,relatime shared:9 - nfs4 srv:/export rw,vers=4.2,hard,proto=tcp
41 22 0:51 / /mnt/old rw,relatime shared:10 - nfs srv:/old rw,vers=3,hard
42 22 0:52 / /mnt/soft rw,relatime shared:11 - nfs4 srv:/s rw,vers=4.1,soft
43 22 0:53 / /mnt/tmp rw,relatime - tmpfs tmpfs rw
this line is not a mount entry
`

func TestFindMount(t *testing.T) {
	cases := map[string]struct{ mp, fs string }{
		"/var/lib/kingres/repositories/a": {"/var/lib/kingres", "ext4"},
		"/var/lib/kingres":                {"/var/lib/kingres", "ext4"},
		"/var/lib/kingresx":               {"/", "ext4"}, // not below /var/lib/kingres
		"/mnt/share one/backups":          {"/mnt/share one", "nfs4"},
		"/mnt/old":                        {"/mnt/old", "nfs"},
		"/home/x":                         {"/", "ext4"},
	}
	for p, want := range cases {
		e, ok := FindMount(strings.NewReader(sampleMountinfo), p)
		if !ok || e.MountPoint != want.mp || e.FSType != want.fs {
			t.Errorf("%s: %+v %v", p, e, ok)
		}
	}
	if _, ok := FindMount(strings.NewReader(""), "/x"); ok {
		t.Error("an empty table holds a mount")
	}
}

func TestCheckNFSOptions(t *testing.T) {
	r := strings.NewReader(sampleMountinfo)
	good, _ := FindMount(r, "/mnt/share one/x")
	if err := CheckNFSOptions(good); err != nil {
		t.Errorf("NFS 4.2 hard: %v", err)
	}
	old, _ := FindMount(strings.NewReader(sampleMountinfo), "/mnt/old")
	if err := CheckNFSOptions(old); !errors.Is(err, ErrNFSUnsafe) || !strings.Contains(err.Error(), "version 3") {
		t.Errorf("NFS 3: %v", err)
	}
	soft, _ := FindMount(strings.NewReader(sampleMountinfo), "/mnt/soft")
	if err := CheckNFSOptions(soft); !errors.Is(err, ErrNFSUnsafe) || !strings.Contains(err.Error(), "soft") {
		t.Errorf("a soft mount: %v", err)
	}
}

func TestCheckDirectory(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the checks of a directory read the file system and the mount table of Linux")
	}
	dir := t.TempDir()
	// a plain directory needs the administrator's word
	if _, err := CheckDirectory(DirCheck{Path: dir, Mountinfo: strings.NewReader("")}); !errors.Is(err, ErrPlainDirectoryNoAck) && !errors.Is(err, ErrFSUnsafe) {
		t.Fatalf("a plain directory without the acknowledgement: %v", err)
	} else if errors.Is(err, ErrFSUnsafe) {
		t.Skipf("the test directory is on a file system that the checks refuse: %v", err)
	}
	rep, err := CheckDirectory(DirCheck{Path: dir, AcknowledgePlainDirectory: true, Mountinfo: strings.NewReader("")})
	if err != nil || rep.Resolved == "" || rep.FS.Type == "" {
		t.Fatalf("%+v %v", rep, err)
	}
	// the same device as the data: a warning, not a refusal
	rep, err = CheckDirectory(DirCheck{Path: dir, AcknowledgePlainDirectory: true, DataPaths: []string{dir}, Mountinfo: strings.NewReader("")})
	if err != nil || len(rep.Warnings) != 1 || rep.Warnings[0].Code != WarnOnDataDisk {
		t.Fatalf("%+v %v", rep, err)
	}
	// an unsafe NFS mount in the table refuses the directory
	info := "50 1 0:50 / " + rep.Resolved + " rw - nfs4 srv:/x rw,vers=4.2,soft\n"
	if _, err := CheckDirectory(DirCheck{Path: dir, AcknowledgePlainDirectory: true, Mountinfo: strings.NewReader(info)}); !errors.Is(err, ErrNFSUnsafe) {
		t.Fatalf("a soft NFS mount: %v", err)
	}
	// a path outside the base
	if _, err := CheckDirectory(DirCheck{Path: dir, Base: t.TempDir(), AcknowledgePlainDirectory: true}); !errors.Is(err, ErrOutsideBase) {
		t.Fatalf("outside the base: %v", err)
	}
}
