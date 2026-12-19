// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native

import (
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

const waldumpText = "rmgr: Heap        len (rec/tot):     59/    59, tx:        740, lsn: 0/01000028, prev 0/01000000, desc: INSERT\n" +
	"rmgr: Transaction len (rec/tot):     34/    34, tx:        740, lsn: 0/01000068, prev 0/01000028, desc: COMMIT\n"

// The last record that pg_waldump printed is the target of a restore to the latest point: a program that could not run, or was killed, has printed only a part of the segment and must not be believed.
func TestLastRecordLSN(t *testing.T) {
	t.Run("a program that ended at the incomplete record (status 1) gives the last record it printed", func(t *testing.T) {
		var ee *exec.ExitError
		if runtime.GOOS != "windows" {
			ee = exitErrorOf(t, "exit 1")
		} else {
			ee = exitErrorOf(t, "exit /b 1")
		}
		lsn, err := lastRecordLSN(strings.NewReader(waldumpText), ee)
		if err != nil || lsn != "0/01000068" {
			t.Fatalf("lsn %q, err %v", lsn, err)
		}
	})
	t.Run("a clean end gives the last record", func(t *testing.T) {
		lsn, err := lastRecordLSN(strings.NewReader(waldumpText), nil)
		if err != nil || lsn != "0/01000068" {
			t.Fatalf("lsn %q, err %v", lsn, err)
		}
	})
	t.Run("a program that could not run is an error", func(t *testing.T) {
		if _, err := lastRecordLSN(strings.NewReader(waldumpText), errors.New("fork/exec: permission denied")); err == nil {
			t.Fatal("an error that is not an exit status was taken as the end of the segment")
		}
	})
	t.Run("a line too long to read is an error", func(t *testing.T) {
		if _, err := lastRecordLSN(strings.NewReader(waldumpText+strings.Repeat("x", 17<<20)+"\n"), nil); err == nil {
			t.Fatal("a scan that stopped early gave the last record that it had seen")
		}
	})
}

func exitErrorOf(t *testing.T, script string) *exec.ExitError {
	t.Helper()
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("cmd", "/c", script)
	} else {
		cmd = exec.Command("sh", "-c", script)
	}
	err := cmd.Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("the helper command did not end with an exit status: %v", err)
	}
	return ee
}

func TestIdentToken(t *testing.T) {
	for in, want := range map[string]string{"kingres": "kingres", "a b": `"a b"`, `we"ird`: `"we""ird"`, "x#y": `"x#y"`} {
		if got := identToken(in); got != want {
			t.Errorf("identToken(%q) = %q, want %q", in, got, want)
		}
	}
}
