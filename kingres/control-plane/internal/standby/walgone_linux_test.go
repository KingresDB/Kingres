// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package standby

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// rewoundAndStuck is the old primary after a rebuild by pg_rewind whose instance runs and never becomes consistent.
func rewoundAndStuck(t *testing.T, primaryHas bool, asked *[]string) *formerRig {
	t.Helper()
	r := standbyInFirstInstance(t)
	r.a.AskRecovery = func(context.Context, int) (bool, error) {
		return false, &pgconn.PgError{Code: "57P03", Message: "the database system is not yet accepting connections"}
	}
	r.a.PrimaryHasSegment = func(_ context.Context, _ Entry, segment string) (bool, error) {
		*asked = append(*asked, segment)
		return primaryHas, nil
	}
	return r
}

// The repeated call of a rebuild does not answer success for an instance that runs and is not consistent: the leader
// would record it as ready and never rebuild it again.
func TestAStandbyThatIsNotConsistentIsNotReportedAsRebuilt(t *testing.T) {
	var asked []string
	r := rewoundAndStuck(t, true, &asked)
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
