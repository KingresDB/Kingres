// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

func TestCdcRunnerReady(t *testing.T) {
	sock, v, other := "/run/kingres-cdc/runner.sock", "0.6.0", "0.5.6"
	cases := []struct {
		name    string
		s       api.CdcServer
		version string
		want    bool
	}{
		{"ready", api.CdcServer{Socket: &sock, PackageVersion: &v}, "0.6.0", true},
		{"no socket", api.CdcServer{PackageVersion: &v}, "0.6.0", false},
		{"no report", api.CdcServer{Socket: &sock}, "0.6.0", false},
		{"another version", api.CdcServer{Socket: &sock, PackageVersion: &other}, "0.6.0", false},
		{"unreported", api.CdcServer{Unreported: true, Socket: &sock, PackageVersion: &v}, "0.6.0", false},
		{"unknown own version", api.CdcServer{Socket: &sock, PackageVersion: &other}, "", true},
	}
	for _, c := range cases {
		if got := CdcRunnerReady(c.s, c.version); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}

func TestSameRelease(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"0.6.0", "0.6.0", true}, {"v0.6.0", "0.6.0", true}, {"0.6.0-pg18", "0.6.0", true}, {"0.6.0+abc", "0.6.0", true}, {"0.6.1", "0.6.0", false}, {"0.5.6", "0.6.0", false}, {"dev", "dev", true}, {"dev", "0.6.0", false}} {
		if got := SameRelease(c.a, c.b); got != c.want {
			t.Errorf("%q %q: %v", c.a, c.b, got)
		}
	}
}
