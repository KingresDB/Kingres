// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package instance

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// The writers of pg_hba.conf run at the same time in kingresd (a pushed set of rules, the switch-on of backup, the hold of a switchover, the check of the build, the copy of
// the rules to a standby). They shared one temporary file name, and the removal of stale temporary files took the file of a writer away between its creation and its rename
// ("rename pg_hba.conf.tmp: no such file or directory" in the switch-on of backup on a standby). None of them may fail, and no temporary file may stay.
func TestTheWritersOfTheAccessRulesRunAtTheSameTimeWithoutLosingTheirTemporaryFile(t *testing.T) {
	m := managedFixture(t)
	data, err := m.DataDir(1)
	if err != nil {
		t.Fatal(err)
	}
	hba := filepath.Join(data, "pg_hba.conf")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hba, []byte("local all kingresd peer\nhost all all 127.0.0.1/32 scram-sha-256\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 4000)
	run := func(n int, f func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < n; i++ {
				if err := f(); err != nil {
					errs <- err
				}
			}
		}()
	}
	ctx := context.Background()
	run(150, func() error {
		return writeAtomic(hba, []byte("local all kingresd peer\nhost all all 127.0.0.1/32 scram-sha-256\n"))
	})
	run(150, func() error { return writeAtomic(hba, []byte("local all kingresd peer\n")) })
	run(150, func() error { removeStaleHBATemps(data); return nil })
	run(100, func() error { return m.SetBackupAccess(1, true) })
	run(100, func() error { return m.SetBackupAccess(1, false) })
	run(60, func() error { return m.Quiesce(ctx, 1) })
	run(60, func() error { return m.Unquiesce(ctx, 1) })
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("a writer of the access rules failed: %v", err)
	}
	for _, n := range []string{"pg_hba.conf.tmp", hbaBackupName + ".tmp"} {
		if _, err := os.Stat(filepath.Join(data, n)); err == nil {
			t.Errorf("the temporary file %s stayed", n)
		}
	}
}
