// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"strings"
	"testing"
)

func TestDestroyingCommandsAskOnATerminalAndWarnWithout(t *testing.T) {
	asking := [][]string{
		{"backup", "expire", "main"},
		{"schema", "undistribute", "sales/app"},
		{"export", "delete", "7"},
		{"upload", "delete", "7"},
		{"upgrade", "upload", "delete", "7"},
		{"server", "failover", "s1", "--mode", "hard"},
		{"server", "drain", "s1"},
		{"failover", "restore-primaries"},
		{"upgrade", "state", "restore-primaries"},
		{"api", "call", "deleteDataExport", "--path", "exportId=7"},
	}
	// Without a terminal and without --yes the command goes on (a script of release 0.5.1 must not break) and says
	// that release 0.6.0 will want --yes.
	f := newFake(t, nil)
	e := newEnv(t, f)
	for i, args := range asking {
		code, _, errs := e.run(args...)
		if code != ExitOK || strings.Count(errs, "warning:") != 1 || !strings.Contains(errs, "0.6.0") || !strings.Contains(errs, "--yes") || strings.Count(errs, "\n") != 1 {
			t.Errorf("%v: exit %d %q, want one warning line", args, code, errs)
		}
		if f.count() != i+1 {
			t.Fatalf("%v: %d requests, want %d", args, f.count(), i+1)
		}
	}
	// --yes skips the question and the warning.
	for _, args := range asking {
		if code, _, errs := e.run(append(append([]string{}, args...), "--yes")...); code != ExitOK || errs != "" {
			t.Errorf("%v --yes: exit %d %q", args, code, errs)
		}
	}
	// On a terminal the operator is asked; "n" declines and nothing is sent.
	before := f.count()
	e.tty = true
	for _, args := range asking {
		e.stdin = "n\n"
		if code, _, errs := e.run(args...); code != ExitCanceled || !strings.Contains(errs, "Continue?") {
			t.Errorf("%v on a terminal: exit %d %q, want a question", args, code, errs)
		}
	}
	if f.count() != before {
		t.Fatalf("a call was made after the answer no (%d)", f.count()-before)
	}
	e.tty = false
	// The emergency switch and the cancel of a task do not ask, with or without a terminal.
	for _, args := range [][]string{{"atomic-visibility", "kill"}, {"task", "cancel", "7"}} {
		if code, _, errs := e.run(args...); code != ExitOK || errs != "" {
			t.Errorf("%v: exit %d %q, want no question", args, code, errs)
		}
	}
	// A dry run only checks (in the query or in the body) and a GET changes nothing: no question, no warning.
	for _, args := range [][]string{
		{"backup", "expire", "main", "--dry-run"},
		{"failover", "restore-primaries", "--dry-run"},
		{"api", "call", "expireBackups", "--path", "repositoryId=main", "--query", "dryRun=true"},
		{"api", "call", "getServer", "--path", "serverId=s1"},
	} {
		if code, out, errs := e.run(args...); code != ExitOK || errs != "" {
			t.Errorf("%v: exit %d\n%s%s", args, code, out, errs)
		}
	}
}

// The commands that are new in release 0.5.2 and destroy something refuse without a terminal and without --yes:
// no script of an earlier release runs them.
func TestNewDestroyingCommandsRefuseWithoutATerminal(t *testing.T) {
	f := newFake(t, nil)
	e := newEnv(t, f)
	for _, args := range [][]string{
		{"ledger", "signing-key", "create"},
		{"ledger", "anchor-target", "delete", "3"},
		{"ca-escrow", "rotate"},
	} {
		if code, _, errs := e.run(args...); code != ExitUsage || !strings.Contains(errs, "--yes") {
			t.Errorf("%v: exit %d %q, want a question", args, code, errs)
		}
	}
	if f.count() != 0 {
		t.Fatalf("a call was made without confirmation (%d)", f.count())
	}
}
