// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// writeManagedUse matches a call, a call with a space before the bracket and a method value (`f := m.WriteManaged`).
var writeManagedUse = regexp.MustCompile(`\.WriteManaged\b`)

// The managed settings have several writers (the backup block, the memory settings, the standby and the failover paths, the local settings, the cluster trust). WriteManaged replaces the whole record with
// the caller's copy, so a caller that read the settings earlier writes back what it read and drops what another writer set in between. Every writer outside this
// package therefore uses Modify (or ModifyOrCreate), which changes the fields it names on the settings as they are. This test fails when production code outside
// the package uses WriteManaged again; nothing is allowed.
func TestNoWriterOutsideThePackageWritesBackWhatItRead(t *testing.T) {
	root := filepath.Join("..", "..") // the control plane: internal/instance is the working directory of the test
	for _, d := range []string{"cmd", "internal"} {
		if st, err := os.Stat(filepath.Join(root, d)); err != nil || !st.IsDir() {
			// A prebuilt test binary that run-integration.ps1 runs outside the tree (KINGRES_TEST_BIN is set) has no source to scan: the
			// unit run of the package, in the tree, is where this check is made. Anywhere else a missing tree is an error, never a pass.
			if os.Getenv("KINGRES_TEST_BIN") != "" {
				t.Skipf("a prebuilt test binary outside the source tree (KINGRES_TEST_BIN): the unit run in the tree makes this check")
			}
			t.Fatalf("the source tree is not where the test expects it: %s is missing below %s", d, root)
		}
	}
	var found []string
	for _, d := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, d), func(p string, e os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			if e.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || strings.HasPrefix(rel, "internal/instance/") {
				return nil
			}
			b, rerr := os.ReadFile(p) //nolint:gosec // the source tree
			if rerr != nil {
				return rerr
			}
			if writeManagedUse.Match(b) {
				found = append(found, rel)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(found) > 0 {
		t.Fatalf("these files use WriteManaged and drop what another writer set meanwhile: use Modify or ModifyOrCreate: %v", found)
	}
}
