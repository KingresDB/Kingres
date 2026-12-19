// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clonesnap_test

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
)

const gib = clonesnap.GiB

func inst(server string, id int32, role string, bytes int64, share clonesnap.Share) clonesnap.InstanceStorage {
	return clonesnap.InstanceStorage{
		ServerID: server, InstanceID: id, GroupID: id, Role: role, DeviceID: server + "-data", WalDeviceID: server + "-data",
		DataDirTotalBytes: 1000 * gib, DataDirFreeBytes: 800 * gib, WalDirFreeBytes: 800 * gib, DatabaseBytes: bytes,
		FileCopyMethodHasClone: true, BlocksShare: share, CopyBytesPerSecond: 100 * clonesnap.MiB,
	}
}

// 16.2: clone where blocks are shared, WAL_LOG below the threshold, a file copy above it; the request and the settings override; a forced clone that copies is
// said to copy.
func TestChooseStrategy(t *testing.T) {
	d := clonesnap.Default().Clone // strategy auto, method auto, walLogBelowBytes 2 GiB
	for _, tc := range []struct {
		name      string
		in        clonesnap.InstanceStorage
		mod       func(*clonesnap.Clone)
		requested string
		strategy  string
		method    string
		warns     bool
	}{
		{"shared blocks: clone", inst("a", 1, "primary", 50*gib, clonesnap.ShareYes), nil, "", "fileCopy", "clone", false},
		{"not shared and small: walLog", inst("a", 1, "primary", 1*gib, clonesnap.ShareNo), nil, "", "walLog", "", false},
		{"unknown and small: walLog", inst("a", 1, "primary", 1*gib, clonesnap.ShareUnknown), nil, "", "walLog", "", false},
		{"not shared and big: file copy", inst("a", 1, "primary", 50*gib, clonesnap.ShareNo), nil, "", "fileCopy", "copy", false},
		{"exactly at the threshold is walLog", inst("a", 1, "primary", 2*gib, clonesnap.ShareNo), nil, "", "walLog", "", false},
		{"shared but the build has no clone", func() clonesnap.InstanceStorage {
			i := inst("a", 1, "primary", 50*gib, clonesnap.ShareYes)
			i.FileCopyMethodHasClone = false
			return i
		}(), nil, "", "fileCopy", "copy", false},
		{"the request says walLog", inst("a", 1, "primary", 50*gib, clonesnap.ShareYes), nil, "walLog", "walLog", "", false},
		{"the request says fileCopy on a small database", inst("a", 1, "primary", 1*gib, clonesnap.ShareNo), nil, "fileCopy", "fileCopy", "copy", false},
		{"the setting says fileCopy", inst("a", 1, "primary", 1*gib, clonesnap.ShareNo), func(c *clonesnap.Clone) { c.Strategy = "fileCopy" }, "", "fileCopy", "copy", false},
		{"method forced to clone where blocks are not shared copies and says so", inst("a", 1, "primary", 50*gib, clonesnap.ShareNo), func(c *clonesnap.Clone) { c.FileCopyMethod = "clone" }, "", "fileCopy", "clone", true},
		{"method forced to clone on a build without clone", func() clonesnap.InstanceStorage {
			i := inst("a", 1, "primary", 50*gib, clonesnap.ShareYes)
			i.FileCopyMethodHasClone = false
			return i
		}(), func(c *clonesnap.Clone) { c.FileCopyMethod = "clone" }, "", "fileCopy", "copy", true},
		{"method forced to copy where blocks are shared", inst("a", 1, "primary", 50*gib, clonesnap.ShareYes), func(c *clonesnap.Clone) { c.FileCopyMethod = "copy" }, "", "fileCopy", "copy", false},
	} {
		s := d
		if tc.mod != nil {
			tc.mod(&s)
		}
		c := clonesnap.ChooseStrategy(tc.in, s, tc.requested)
		if c.Strategy != tc.strategy || c.Method != tc.method || (c.Warning != "") != tc.warns || c.Why == "" {
			t.Errorf("%s: %+v", tc.name, c)
		}
	}
}

func choicesFor(in []clonesnap.InstanceStorage, s clonesnap.Clone) []clonesnap.Choice {
	out := make([]clonesnap.Choice, len(in))
	for i := range in {
		out[i] = clonesnap.ChooseStrategy(in[i], s, "")
	}
	return out
}

// Rule 7: the worst case of every copy on a file system, summed, against the free space and the reserve; a standby keeps twice the reserve; the WAL of walLog is added
// on the device of pg_wal; instances that share need nothing; every refusal names the server and the instance and all of them are reported at once.
func TestSpaceCheck(t *testing.T) {
	s := clonesnap.Default().Clone // freeSpacePercent 15
	// two instances on one device (a primary and the standby of another group) copy 300 GiB each: 600 of 800 free leaves 200, reserve 150: allowed for the primary, and
	// the standby needs 300 GiB: refused (200 < 300)
	a := inst("a", 1, "primary", 300*gib, clonesnap.ShareNo)
	b := inst("a", 2, "standby", 300*gib, clonesnap.ShareNo)
	lines, ref := clonesnap.SpaceCheck([]clonesnap.InstanceStorage{a, b}, choicesFor([]clonesnap.InstanceStorage{a, b}, s), s)
	if lines[0].FreeBytesAfterWorstCase != 200*gib || lines[1].FreeBytesBefore != 800*gib {
		t.Errorf("lines %+v", lines)
	}
	if len(ref) != 1 || ref[0].Code != "insufficient_disk" || ref[0].ServerID != "a" || ref[0].Instance != 2 || !strings.Contains(ref[0].Detail, "instance 2") {
		t.Errorf("only the standby is short: %+v", ref)
	}
	// the same two on different devices are fine
	b.DeviceID, b.WalDeviceID = "other", "other"
	if _, ref := clonesnap.SpaceCheck([]clonesnap.InstanceStorage{a, b}, choicesFor([]clonesnap.InstanceStorage{a, b}, s), s); len(ref) != 0 {
		t.Errorf("two devices: %+v", ref)
	}
	// instances that share blocks need nothing at the copy
	c := inst("c", 3, "primary", 790*gib, clonesnap.ShareYes)
	if lines, ref := clonesnap.SpaceCheck([]clonesnap.InstanceStorage{c}, choicesFor([]clonesnap.InstanceStorage{c}, s), s); len(ref) != 0 || lines[0].FreeBytesAfterWorstCase != 800*gib {
		t.Errorf("a shared copy: %+v %+v", lines, ref)
	}
	// walLog writes the database twice on the data device when pg_wal is on it (1 GiB: 2 GiB), and the WAL a lagging standby retains is added
	w := inst("w", 4, "standby", 1*gib, clonesnap.ShareNo)
	w.ReplayLagBytes = 700 * gib
	lines, ref = clonesnap.SpaceCheck([]clonesnap.InstanceStorage{w}, choicesFor([]clonesnap.InstanceStorage{w}, s), s)
	if want := (800 - 1 - 1 - 700) * gib; lines[0].FreeBytesAfterWorstCase != want {
		t.Errorf("walLog on one device: free after %d, want %d", lines[0].FreeBytesAfterWorstCase, want)
	}
	if len(ref) != 1 {
		t.Errorf("a standby with a long lag is refused: %+v", ref)
	}
	// pg_wal on its own device: the data device is charged the copy, the WAL device the WAL
	w.WalDeviceID, w.WalDirFreeBytes = "w-wal", 10*gib
	w.ReplayLagBytes = 0
	lines, ref = clonesnap.SpaceCheck([]clonesnap.InstanceStorage{w}, choicesFor([]clonesnap.InstanceStorage{w}, s), s)
	if lines[0].FreeBytesAfterWorstCase != 799*gib || lines[0].WalFreeBytesAfterWorstCase != 9*gib {
		t.Errorf("two devices: %+v", lines[0])
	}
	if len(ref) != 0 && !strings.Contains(ref[0].Detail, "pg_wal") {
		t.Errorf("%+v", ref)
	}
	w.WalDirFreeBytes = 0
	if _, ref := clonesnap.SpaceCheck([]clonesnap.InstanceStorage{w}, choicesFor([]clonesnap.InstanceStorage{w}, s), s); len(ref) != 1 || !strings.Contains(ref[0].Detail, "pg_wal") {
		t.Errorf("a full pg_wal device is refused: %+v", ref)
	}
}

// 8.5, 16.3: a copy that shares is seconds; a measured speed is divided into the bytes with the safety factor 2; no measurement is assumed (and said so) for a primary
// and refuses a standby; a standby above the bound is refused.
func TestEstimates(t *testing.T) {
	s := clonesnap.Default().Clone
	shared := inst("a", 1, "primary", 500*gib, clonesnap.ShareYes)
	if sec, b := clonesnap.CopySeconds(shared, clonesnap.ChooseStrategy(shared, s, "")); sec != clonesnap.SharedCopySeconds || b != clonesnap.BasisShared {
		t.Errorf("shared: %d %s", sec, b)
	}
	slow := inst("a", 1, "primary", 100*gib, clonesnap.ShareNo) // 100 GiB at 100 MiB/s = 1024 s, times 2
	if sec, b := clonesnap.CopySeconds(slow, clonesnap.ChooseStrategy(slow, s, "")); sec != 2048 || b != clonesnap.BasisMeasured {
		t.Errorf("measured: %d %s", sec, b)
	}
	unmeasured := slow
	unmeasured.CopyBytesPerSecond = 0
	if sec, b := clonesnap.CopySeconds(unmeasured, clonesnap.ChooseStrategy(unmeasured, s, "")); b != clonesnap.BasisAssumed || sec != 2*(100*gib/clonesnap.AssumedBytesPerSecond) {
		t.Errorf("assumed: %d %s", sec, b)
	}
	// the closed time is the slowest primary, the basis lists what it rests on, and the deadline refuses
	p2 := inst("b", 2, "primary", 10*gib, clonesnap.ShareYes)
	in := []clonesnap.InstanceStorage{slow, p2, inst("c", 3, "standby", 900*gib, clonesnap.ShareNo)}
	plan, ref := clonesnap.PlanClosure(in, choicesFor(in, s), s, true)
	if plan.EstimatedSeconds != 2048 || len(plan.EstimateBasis) != 2 || plan.DeadlineSeconds != s.MaxClosedSeconds || len(ref) != 1 || ref[0].Code != "closure_deadline" {
		t.Errorf("%+v %+v", plan, ref)
	}
	s.MaxClosedSeconds = 4000
	if plan, ref := clonesnap.PlanClosure(in, choicesFor(in, s), s, true); len(ref) != 0 || plan.EstimatedSeconds != 2048 {
		t.Errorf("%+v %+v", plan, ref)
	}
	if plan, ref := clonesnap.PlanClosure(in, choicesFor(in, s), s, false); len(ref) != 0 || plan.WillClose || plan.EstimatedSeconds != 0 {
		t.Errorf("a clone of a snapshot closes nothing: %+v %+v", plan, ref)
	}
	// the standby: refused above the bound, refused when it was not measured, fine below
	sb := inst("c", 3, "standby", 3*gib, clonesnap.ShareNo) // 3 GiB at 100 MiB/s: 31 s, times 2: 62 > 60
	s = clonesnap.Default().Clone
	if _, r := clonesnap.ReplayCheck(sb, clonesnap.ChooseStrategy(sb, s, "fileCopy"), s); r == nil || r.Code != "standby_replay_too_long" {
		t.Errorf("a long replay: %+v", r)
	}
	sb.CopyBytesPerSecond = 0
	if _, r := clonesnap.ReplayCheck(sb, clonesnap.ChooseStrategy(sb, s, "fileCopy"), s); r == nil || r.Code != "copy_speed_not_measured" || !strings.Contains(r.Detail, "not measured") {
		t.Errorf("not measured: %+v", r)
	}
	small := inst("c", 3, "standby", 1*gib, clonesnap.ShareNo)
	if sec, r := clonesnap.ReplayCheck(small, clonesnap.ChooseStrategy(small, s, "fileCopy"), s); r != nil || sec != 2*11 {
		t.Errorf("a short replay: %d %+v", sec, r)
	}
	if sec, r := clonesnap.ReplayCheck(slow, clonesnap.ChooseStrategy(slow, s, ""), s); sec != 0 || r != nil {
		t.Errorf("a primary has no replay: %d %+v", sec, r)
	}
}

// A device id is the st_dev of a file system on its own server, so two servers report the same one: their copies are not summed against each other.
func TestSpaceCheckSameDeviceIDOnTwoServers(t *testing.T) {
	s := clonesnap.Default().Clone
	a := inst("a", 1, "primary", 300*gib, clonesnap.ShareNo)
	b := inst("b", 2, "primary", 300*gib, clonesnap.ShareNo)
	a.DeviceID, a.WalDeviceID, b.DeviceID, b.WalDeviceID = "801", "801", "801", "801"
	in := []clonesnap.InstanceStorage{a, b}
	lines, ref := clonesnap.SpaceCheck(in, choicesFor(in, s), s)
	if len(ref) != 0 || lines[0].FreeBytesAfterWorstCase != 500*gib || lines[1].FreeBytesAfterWorstCase != 500*gib {
		t.Errorf("two servers, one device number: %+v %+v", lines, ref)
	}
	// the same server on the same device number is still one file system
	b.ServerID = "a"
	in = []clonesnap.InstanceStorage{a, b}
	if lines, _ := clonesnap.SpaceCheck(in, choicesFor(in, s), s); lines[0].FreeBytesAfterWorstCase != 200*gib {
		t.Errorf("one server, one device: %+v", lines)
	}
}
