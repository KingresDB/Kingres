// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package standby

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// rewoundAndStuck is the old primary after a rebuild by pg_rewind whose instance runs and never becomes consistent.
func rewoundAndStuck(t *testing.T, primaryHas bool, asked *[]string) *formerRig {
	t.Helper()
	r := standbyInFirstInstance(t)
	data, _ := r.m.DataDir(1)
	if err := os.MkdirAll(filepath.Join(data, "pg_wal"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.a.AskRecovery = func(context.Context, int) (bool, error) {
		return false, &pgconn.PgError{Code: "57P03", Message: "the database system is not yet accepting connections"}
	}
	r.a.PrimaryRemoved = func(_ context.Context, _ Entry, segment string) (bool, error) {
		*asked = append(*asked, segment)
		return !primaryHas, nil
	}
	return r
}

// The repeated call of a rebuild does not answer success for an instance that runs and is not consistent: the leader
// would record it as ready and never rebuild it again.
func TestAStandbyThatIsNotConsistentIsNotReportedAsRebuilt(t *testing.T) {
	var asked []string
	r := rewoundAndStuck(t, true, &asked)
	r.slots = 0
	_, err := r.a.rebuild(context.Background(), r.e, true, 3)
	if !errors.Is(err, ErrStandbyNotConsistent) {
		t.Fatalf("got %v", err)
	}
	if c := r.calls(); strings.Contains(c, "pg_basebackup") || strings.Contains(c, " stop ") {
		t.Errorf("the primary holds the WAL, nothing is to be done:\n%s", c)
	}
	if len(asked) != 1 || asked[0] != "0000000000000006" {
		t.Errorf("asked for %v", asked)
	}
	if r.slots != 1 {
		t.Errorf("the slot was looked at %d times: without it the instance never becomes consistent", r.slots)
	}
}

// When the primary no longer holds the WAL the instance needs, the next call of the rebuild copies it again.
func TestAStandbyWhoseWALIsGoneIsCopiedAgain(t *testing.T) {
	var asked []string
	r := rewoundAndStuck(t, false, &asked)
	r.a.AskRecovery = func() func(context.Context, int) (bool, error) {
		stuck := r.a.AskRecovery
		return func(ctx context.Context, id int) (bool, error) {
			if strings.Contains(r.calls(), "pg_basebackup") { // the new copy becomes consistent
				return true, nil
			}
			return stuck(ctx, id)
		}
	}()
	res, err := r.a.rebuild(context.Background(), r.e, true, 3)
	if err != nil {
		t.Fatal(err)
	}
	if res.InstanceID != 1 || res.OldPrimary == nil || res.OldPrimary.Method != "baseBackup" {
		t.Errorf("answer %+v %+v", res, res.OldPrimary)
	}
	if c := r.calls(); !strings.Contains(c, "pg_basebackup") || strings.Contains(c, "pg_rewind") {
		t.Errorf("calls:\n%s", c)
	}
	r.whole(t)
}

// Without the proof by its files (standby.signal) the data are never replaced.
func TestAStandbyWithoutItsSignalFileIsNotCopiedAgain(t *testing.T) {
	var asked []string
	r := rewoundAndStuck(t, false, &asked)
	data, _ := r.m.DataDir(1)
	if err := os.Remove(filepath.Join(data, "standby.signal")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.a.rebuild(context.Background(), r.e, true, 3); err == nil {
		t.Fatal("no error")
	}
	if c := r.calls(); strings.Contains(c, "pg_basebackup") {
		t.Errorf("calls:\n%s", c)
	}
}

// A record that an earlier release marked ready while its instance was stuck gets a rebuild with a newer generation
// once its slot is dropped. The instance runs and cannot be asked; it is copied again, not refused for ever.
func TestAStuckStandbyOfANewerGenerationIsCopiedAgain(t *testing.T) {
	var asked []string
	r := rewoundAndStuck(t, false, &asked)
	stuck := r.a.AskRecovery
	r.a.AskRecovery = func(ctx context.Context, id int) (bool, error) {
		if strings.Contains(r.calls(), "pg_basebackup") {
			return true, nil
		}
		return stuck(ctx, id)
	}
	r.e.Generation = 2
	if _, err := r.a.rebuild(context.Background(), r.e, false, 0); err != nil {
		t.Fatal(err)
	}
	if c := r.calls(); !strings.Contains(c, "pg_basebackup") {
		t.Errorf("calls:\n%s", c)
	}
	r.whole(t)
}

// After a rebuild call that failed the record stays "rebuilding" and the leader asks to create the standby: the same
// proof and the same copy, for a repeat of the same generation and for a newer one.
func TestCreateCopiesAStuckStandbyAgain(t *testing.T) {
	for _, newer := range []int{0, 1} {
		var asked []string
		r := rewoundAndStuck(t, false, &asked)
		stuck := r.a.AskRecovery
		r.a.AskRecovery = func(ctx context.Context, id int) (bool, error) {
			if strings.Contains(r.calls(), "pg_basebackup") {
				return true, nil
			}
			return stuck(ctx, id)
		}
		r.e.Generation += int64(newer)
		res, err := r.a.Create(context.Background(), r.e)
		if err != nil {
			t.Fatalf("newer by %d: %v", newer, err)
		}
		if res.InstanceID != 1 {
			t.Errorf("newer by %d: answer %+v", newer, res)
		}
		if c := r.calls(); !strings.Contains(c, "pg_basebackup") {
			t.Errorf("newer by %d: calls:\n%s", newer, c)
		}
		r.whole(t)
	}
}

// After pg_rewind the control file has the checkpoint of the source; recovery starts where backup_label says, and that
// is the WAL that is asked for.
func TestTheWALOfTheBackupLabelIsAskedFor(t *testing.T) {
	var asked []string
	r := rewoundAndStuck(t, true, &asked)
	data, _ := r.m.DataDir(1)
	label := "START WAL LOCATION: 0/4004180 (file 000000010000000000000004)\nCHECKPOINT LOCATION: 0/4004180\nBACKUP FROM: standby\n"
	if err := os.WriteFile(filepath.Join(data, "backup_label"), []byte(label), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.a.rebuild(context.Background(), r.e, true, 3); !errors.Is(err, ErrStandbyNotConsistent) {
		t.Fatalf("got %v", err)
	}
	if len(asked) != 1 || asked[0] != "0000000000000004" {
		t.Errorf("asked for %v", asked)
	}
}

// walFile writes a WAL file: the first written bytes of it are pages with the position of the segment at, the next stale bytes pages of an older segment, and the
// rest is zeros.
func walFile(t *testing.T, path string, at, size, written, stale uint64) {
	t.Helper()
	const page = 8192
	b := make([]byte, size)
	for o := uint64(0); o < written+stale; o += page {
		pos := at*size + o
		if o >= written {
			pos -= 3 * size
		}
		binary.NativeEndian.PutUint16(b[o:], 0xD118)
		binary.NativeEndian.PutUint32(b[o+4:], 1)
		binary.NativeEndian.PutUint64(b[o+8:], pos)
		b[o+100] = 7 // a part of a record
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// numberOf is the number of the segment in the name of a WAL file.
func numberOf(t *testing.T, name string, size uint64) uint64 {
	t.Helper()
	hi, herr := strconv.ParseUint(name[8:16], 16, 32)
	lo, lerr := strconv.ParseUint(name[16:24], 16, 32)
	if herr != nil || lerr != nil {
		t.Fatalf("%s: %v %v", name, herr, lerr)
	}
	return hi*(1<<32/size) + lo
}

// A file counts for what its pages hold, not for its name: PostgreSQL gives old files the names of segments to come.
func TestAWALFileCountsForItsPages(t *testing.T) {
	const size, page = 1 << 20, 8192
	record := func(info, rmgr byte, offset int) func([]byte) {
		return func(b []byte) {
			clear(b[13*page+walPageHeader : 14*page])
			r := b[13*page+offset:]
			binary.NativeEndian.PutUint32(r, 24)
			binary.NativeEndian.PutUint64(r[8:], 0x5000028)
			r[16], r[17] = info, rmgr
			binary.NativeEndian.PutUint32(r[20:], 0xC0FFEE00)
		}
	}
	for _, tc := range []struct {
		name           string
		written, stale uint64
		change         func([]byte)
		cut            int64
		want           bool
	}{
		{name: "whole", written: size, want: true},
		{name: "recycled", stale: size},
		{name: "recycled and written in part", written: 14 * page, stale: size - 14*page},
		{name: "all but the last page", written: size - page, stale: page},
		{name: "new and not written"},
		{name: "new and written in part", written: 14 * page},
		{name: "a WAL switch", written: 14 * page, change: record(0x40, 0, 200), want: true},
		{name: "a WAL switch at the end of a page", written: 14 * page, change: record(0x40, 0, page-24), want: true},
		{name: "another record of the same kind number", written: 14 * page, change: record(0x40, 10, 200)},
		{name: "a checkpoint", written: 14 * page, change: record(0x10, 0, 200)},
		{name: "old pages behind a WAL switch", written: 14 * page, stale: page, change: record(0x40, 0, 200)},
		{name: "a short file", written: size, cut: size - page},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "000000010000000000000005")
			walFile(t, path, 5, size, tc.written, tc.stale)
			if tc.change != nil {
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				tc.change(b)
				if err := os.WriteFile(path, b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.cut != 0 {
				if err := os.Truncate(path, tc.cut); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := segmentWritten(path, 5*size, size, page); err != nil || got != tc.want {
				t.Errorf("got %v %v, want %v", got, err, tc.want)
			}
		})
	}
	if _, err := segmentWritten(filepath.Join(t.TempDir(), "gone"), 0, size, page); err == nil {
		t.Error("a file that is not there is no answer")
	}
}

// The state of the fault: the segment of the rewind is written up to a point, and recycled files have the names of the segments after it.
func TestRecycledFilesDoNotHideAHole(t *testing.T) {
	const size = 1 << 20
	dir := t.TempDir()
	walFile(t, filepath.Join(dir, "00000001000000000000004D"), 0x4D, size, size, 0)
	walFile(t, filepath.Join(dir, "00000001000000000000004E"), 0x4E, size, 30*8192, size-30*8192)
	for _, n := range []uint64{0x4F, 0x50, 0x51} {
		walFile(t, filepath.Join(dir, "0000000100000000000000"+strings.ToUpper(strconv.FormatUint(n, 16))), n, size, 0, size)
	}
	if got, err := firstMissingSegment(dir, "00000001000000000000004D", size, 8192); err != nil || got != "000000000000004E" {
		t.Errorf("got %q %v", got, err)
	}
}

// The walk through pg_wal: from where recovery starts to the first segment that is not there.
func TestTheFirstMissingSegment(t *testing.T) {
	const mb = 1 << 20
	for _, tc := range []struct {
		name, start, history, want string
		size                       uint64
		files                      []string
	}{
		{name: "nothing", start: "000000010000000000000005", size: 16 * mb, want: "0000000000000005"},
		{name: "a run", start: "000000010000000000000005", size: 16 * mb, want: "0000000000000007",
			files: []string{"000000010000000000000005", "000000010000000000000006", "000000010000000000000007.partial", "000000010000000000000009"}},
		{name: "over the end of a log file", start: "0000000100000000000000FF", size: 16 * mb, want: "0000000100000001",
			files: []string{"0000000100000000000000FF", "000000010000000100000000"}},
		{name: "small segments", start: "000000010000000000000FFF", size: mb, want: "0000000100000000",
			files: []string{"000000010000000000000FFF"}},
		// Timeline 2 begins inside segment 6: the file of timeline 1 ends there.
		{name: "the older file of the fork", start: "000000010000000000000005", size: 16 * mb, history: "1\t0/6000100\treason\n", want: "0000000000000006",
			files: []string{"000000010000000000000005", "000000010000000000000006", "000000020000000000000007"}},
		{name: "the newer file of the fork", start: "000000010000000000000005", size: 16 * mb, history: "1\t0/6000100\treason\n", want: "0000000000000008",
			files: []string{"000000010000000000000005", "000000020000000000000006", "000000020000000000000007"}},
		{name: "a change at a boundary", start: "000000010000000000000005", size: 16 * mb, history: "1\t0/6000000\treason\n", want: "0000000000000007",
			files: []string{"000000010000000000000005", "000000020000000000000006"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, f := range tc.files {
				walFile(t, filepath.Join(dir, f), numberOf(t, f, tc.size), tc.size, tc.size, 0)
			}
			if tc.history != "" {
				if err := os.WriteFile(filepath.Join(dir, "00000002.history"), []byte(tc.history), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := firstMissingSegment(dir, tc.start, tc.size, 8192)
			if err != nil || got != tc.want {
				t.Errorf("got %q %v, want %q", got, err, tc.want)
			}
		})
	}
}

// A standby that replays its own WAL after a crash is not consistent, and its primary has removed where the replay
// starts. What it does not hold itself the primary still has: it is left alone. With a hole on both sides it is copied.
func TestAStandbyThatReplaysItsOwnWALIsLeftAlone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		oldest string // the oldest segment of the primary
		copied bool
	}{
		{"the primary has what follows", "0000000000000008", false},
		{"the primary has removed it too", "000000000000000A", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked []string
			r := rewoundAndStuck(t, true, &asked)
			r.a.PrimaryRemoved = func(_ context.Context, _ Entry, segment string) (bool, error) {
				asked = append(asked, segment)
				return segment < tc.oldest, nil
			}
			stuck := r.a.AskRecovery
			r.a.AskRecovery = func(ctx context.Context, id int) (bool, error) {
				if strings.Contains(r.calls(), "pg_basebackup") {
					return true, nil
				}
				return stuck(ctx, id)
			}
			data, _ := r.m.DataDir(1)
			if err := os.MkdirAll(filepath.Join(data, "pg_wal"), 0o700); err != nil {
				t.Fatal(err)
			}
			for _, f := range []string{"000000020000000000000006", "000000020000000000000007"} {
				walFile(t, filepath.Join(data, "pg_wal", f), numberOf(t, f, 16<<20), 16<<20, 16<<20, 0)
			}
			_, err := r.a.rebuild(context.Background(), r.e, true, 3)
			copied := strings.Contains(r.calls(), "pg_basebackup")
			if copied != tc.copied || (err == nil) != tc.copied {
				t.Errorf("copied %v, error %v", copied, err)
			}
			if len(asked) == 0 || asked[0] != "0000000000000008" {
				t.Errorf("asked for %v", asked)
			}
		})
	}
}
