// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// killRunners kills (SIGKILL) the runner processes of the trial whose command line names the given state directory (-Dkingres.cdc.state=DIR) and returns how many it killed.
// Only java processes with that directory are matched (the trial's socket shim has the same arguments and is left alone), so a runner of another trial on the same machine is never touched.
func killRunners(t *testing.T, stateDir string) int {
	t.Helper()
	ents, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatalf("read /proc: %v", err)
	}
	want := "-Dkingres.cdc.state=" + stateDir
	killed := 0
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if err != nil {
			continue
		}
		args := strings.Split(string(b), "\x00")
		if filepath.Base(args[0]) != "java" { // the socket shim of the trial carries the same arguments and must stay
			continue
		}
		match := false
		for _, a := range args {
			match = match || a == want
		}
		if match && syscall.Kill(pid, syscall.SIGKILL) == nil {
			killed++
		}
	}
	return killed
}
