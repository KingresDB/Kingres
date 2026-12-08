// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The guard of internal/pgconninfo lists outtarget.go because the text of a subscription carries the replication password. Inside this package no other file
// may put the keyword into a connection string: the list is by file, so this test is what keeps the exception from spreading.
func TestThePasswordKeywordIsFormattedOnlyInOuttargetOfThisPackage(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		has := strings.Contains(string(b), `Key: "password"`)
		if f == "outtarget.go" {
			found = has
			continue
		}
		if has {
			t.Errorf("%s formats the keyword password into a connection string; only outtarget.go may (design 27.14)", f)
		}
	}
	if !found {
		t.Error("outtarget.go no longer formats the keyword: remove it from the list of internal/pgconninfo")
	}
}
