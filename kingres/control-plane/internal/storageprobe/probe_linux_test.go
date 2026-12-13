// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package storageprobe

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
)

func leftovers(t *testing.T, data string) []string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(data, probeDir, probePrefix+"*"))
	return m
}

// The verdict of 16.4 for each error of FICLONE.
func TestVerdict(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want clonesnap.Share
	}{
		{nil, clonesnap.ShareYes}, {unix.EOPNOTSUPP, clonesnap.ShareNo}, {unix.EINVAL, clonesnap.ShareNo}, {unix.EXDEV, clonesnap.ShareNo},
		{unix.ENOTSUP, clonesnap.ShareNo}, {unix.EIO, clonesnap.ShareUnknown}, {unix.ENOSPC, clonesnap.ShareUnknown}, {errors.New("other"), clonesnap.ShareUnknown},
	} {
		if got := Verdict(tc.err); got != tc.want {
			t.Errorf("Verdict(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

// The probe on a real directory: it answers yes or no for this file system (never unknown on a local one), measures a speed, and leaves nothing behind; the error of
// the clone call decides the share; a probe whose context ended leaves nothing either.
func TestProbeLeavesNothingBehindAndAnswers(t *testing.T) {
	data := t.TempDir()
	r := Probe(context.Background(), data, 4<<20)
	if r.Share != clonesnap.ShareYes && r.Share != clonesnap.ShareNo {
		t.Errorf("share %q on a local file system", r.Share)
	}
	if r.CopyBytesPerSecond <= 0 || r.At.IsZero() {
		t.Errorf("no speed or no time: %+v", r)
	}
	if l := leftovers(t, data); len(l) != 0 {
		t.Errorf("the probe left %v", l)
	}
	for err, want := range map[error]clonesnap.Share{nil: clonesnap.ShareYes, unix.EOPNOTSUPP: clonesnap.ShareNo, unix.EIO: clonesnap.ShareUnknown} {
		old := cloneFile
		cloneFile = func(dst, src *os.File) error { return err }
		got := Probe(context.Background(), data, 0)
		cloneFile = old
		if got.Share != want || got.CopyBytesPerSecond != 0 {
			t.Errorf("clone error %v: %+v, want share %q and no speed", err, got, want)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if r := Probe(ctx, data, 4<<20); r.Share != clonesnap.ShareUnknown || r.CopyBytesPerSecond != 0 {
		t.Errorf("a cancelled probe: %+v", r)
	}
	if l := leftovers(t, data); len(l) != 0 {
		t.Errorf("the probes left %v", l)
	}
}

// CleanStale removes the files of a probe that was killed and nothing else.
func TestCleanStaleRemovesOnlyProbeFiles(t *testing.T) {
	data := t.TempDir()
	dir := filepath.Join(data, probeDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"kingres_probe_1_a", "kingres_probe_1_b", "kingres_probe_77_samplea", "pgsql_tmp123.0", "mine.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if n := CleanStale(data); n != 3 {
		t.Errorf("removed %d, want 3", n)
	}
	left, _ := os.ReadDir(dir)
	var names []string
	for _, e := range left {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != "mine.txt,pgsql_tmp123.0" {
		t.Errorf("left %v", names)
	}
	if n := CleanStale(filepath.Join(data, "missing")); n != 0 {
		t.Errorf("a directory that is not there: %d", n)
	}
}

// StatFS: the numbers of a directory, and the same device for two directories of one file system.
func TestStatFS(t *testing.T) {
	d := t.TempDir()
	sub := filepath.Join(d, "x")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	a, err := StatFS(d)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := StatFS(sub)
	if a.TotalBytes <= 0 || a.FreeBytes < 0 || a.FreeBytes > a.TotalBytes || !strings.HasPrefix(a.Type, "0x") || a.Device == "" || a.Device != b.Device {
		t.Errorf("%+v %+v", a, b)
	}
	if _, err := StatFS(filepath.Join(d, "missing")); err == nil {
		t.Error("a directory that is not there")
	}
}

// C03: a sample that cannot be written inside the budget stops early and without an error, and the whole file is written when there is time.
func TestFillStopsAtItsDeadline(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "fill")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if n, err := fill(context.Background(), f, 256<<20, time.Now().Add(-time.Second)); err != nil || n != 0 {
		t.Fatalf("an elapsed deadline: %d bytes, %v", n, err)
	}
	if n, err := fill(context.Background(), f, 70<<20, time.Time{}); err != nil || n != 70<<20 {
		t.Fatalf("no deadline: %d bytes, %v", n, err)
	}
}
