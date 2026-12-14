// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"context"
	"errors"
	"testing"
)

type cannedRunner string

func (c cannedRunner) Run(context.Context, []string) ([]byte, error) { return []byte(c), nil }

// The main package of 0.5.0 names the optional packages in its Breaks, so dpkg keeps an entry for
// each of them in the state "unknown ok not-installed" even when none was ever installed. Such an
// entry, like one removed down to its configuration files, is not a half-installed package.
func TestDpkgEntriesWithoutFilesAreNotHalfInstalled(t *testing.T) {
	out := "kingres\tinstall ok installed\t0.5.0+pg18-1\n" +
		"kingres-dev\tunknown ok not-installed\t\n" +
		"kingres-jit\tunknown ok not-installed\t\n" +
		"kingres-plperl\tunknown ok config-files\t0.5.0+pg18-1\n" +
		"kingres-plpython\tdeinstall ok config-files\t0.5.0+pg18-1\n" +
		"kingres-old\tpurge ok not-installed\t\n" +
		"kingres-cdc\tunknown ok not-installed\t\n"
	inv, err := Dpkg{R: cannedRunner(out)}.Installed(context.Background())
	if err != nil {
		t.Fatalf("Installed: %v", err)
	}
	if inv.Main.Name != "kingres" || len(inv.Parts) != 0 {
		t.Fatalf("inventory %+v, want the main package only", inv)
	}
	for _, st := range []string{"install ok unpacked", "install ok half-configured", "install reinstreq half-installed",
		"deinstall ok half-installed", "deinstall reinstreq half-installed", "deinstall ok unpacked", "deinstall ok half-configured",
		"purge reinstreq half-installed", "purge ok triggers-pending", "hold ok half-configured"} {
		_, err := Dpkg{R: cannedRunner("kingres\t" + st + "\t0.5.0+pg18-1\n")}.Installed(context.Background())
		if !errors.Is(err, ErrHalfInstalled) {
			t.Fatalf("state %q: err %v, want ErrHalfInstalled", st, err)
		}
	}
}
