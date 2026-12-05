// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"strings"
	"testing"
)

// The command line never starts the upgrade of a cluster that runs from the container image (contract 0.91.0, a placeholder revision): it has no flag for the driver, the approver
// or the digest, so a start from it is a console start and the server refuses it for a cluster of images; the help says so.
func TestTheCommandLineHasNoWayToStartAnImageRun(t *testing.T) {
	for _, s := range upgradeSpecs {
		if s.Name != "upgrade start" {
			continue
		}
		for _, f := range s.Flags {
			if f.Body == "driver" || f.Body == "approvedBy" || f.Body == "imageDigest" {
				t.Errorf("upgrade start has the flag %s", f.Name)
			}
		}
		if !strings.Contains(s.Short, "container image") {
			t.Errorf("the help does not say that a cluster of images is started by the operator: %s", s.Short)
		}
		return
	}
	t.Fatal("no upgrade start")
}
