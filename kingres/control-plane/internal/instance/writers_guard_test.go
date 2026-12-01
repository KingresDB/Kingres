// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The managed settings have several writers (the backup block, the memory settings, the standby and the failover paths, the local settings). WriteManaged replaces
// the whole record with the caller's copy, so a caller that read the settings earlier writes back what it read and drops what another writer set in between. Every
// writer outside this package therefore uses Modify, which changes the fields it names on the settings as they are. This test fails when production code outside the
// package calls WriteManaged again, except the one place that has nothing to read (an instance made before the settings were recorded).
func TestNoWriterOutsideThePackageWritesBackWhatItRead(t *testing.T) {
	root := "../"
	if _, err := os.Stat(filepath.Join(root, "instance")); err != nil {
		t.Skip("the source tree is not beside the test binary")
	}
	allowed := map[string]bool{"cluster/member.go": true}
	var found []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || strings.HasPrefix(rel, "instance/") {
			return nil
		}
		b, rerr := os.ReadFile(p) //nolint:gosec // the source tree
		if rerr != nil {
			return rerr
		}
		if strings.Contains(string(b), ".WriteManaged(") && !allowed[rel] {
			found = append(found, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) > 0 {
		t.Fatalf("these files call WriteManaged and drop what another writer set meanwhile: use Modify: %v", found)
	}
}
