// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package hostfacts

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCdcHostReport(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "cdc")
	pk := filepath.Join(root, "share", "packages")
	mem := filepath.Join(dir, "meminfo")
	r := Reader{CdcDir: pk, CdcRoot: root, CdcSocket: filepath.Join(dir, "none.sock"), Meminfo: mem}
	got := r.CdcHost()
	if got.PackageVersion != nil || got.Runtime != nil || got.Socket != nil || got.FreeMemoryBytes != nil || len(got.Drivers) != 0 || got.Runners == nil {
		t.Fatalf("nothing installed must report nulls, not values: %+v", got)
	}
	write(t, filepath.Join(pk, "kingres-cdc.json"), `{"name":"kingres-cdc","version":"0.5.3+pg18-1"}`)
	write(t, filepath.Join(root, "jre", "release"), "JAVA_VERSION=\"21.0.5\"\nOS_NAME=\"Linux\"\n")
	write(t, filepath.Join(root, "drivers.manifest"), "mysql\tc.jar\t12\tabcd\t9.1\textra\nbad line\n")
	write(t, mem, "MemTotal:  100 kB\nMemAvailable:   2048 kB\n")
	got = r.CdcHost()
	if got.PackageVersion == nil || *got.PackageVersion != "0.5.3+pg18-1" {
		t.Fatalf("%+v", got)
	}
	if got.Runtime == nil || got.Runtime.Version != "21.0.5" || len(got.Runtime.Digest) != 64 {
		t.Fatalf("%+v", got.Runtime)
	}
	if len(got.Drivers) != 1 || got.Drivers[0].Kind != "mysql" || got.Drivers[0].File != "c.jar" || got.Drivers[0].Digest != "abcd" || got.Drivers[0].Version != "9.1" {
		t.Fatalf("%+v", got.Drivers)
	}
	if got.FreeMemoryBytes == nil || *got.FreeMemoryBytes != 2048*1024 {
		t.Fatalf("%+v", got.FreeMemoryBytes)
	}
	if got.Socket != nil {
		t.Fatal("a missing socket was reported")
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatal(err)
	}
}
