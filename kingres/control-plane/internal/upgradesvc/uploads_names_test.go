// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc

import "testing"

// The upload of a package accepts the names of the Ubuntu package and of the Debian targets (ADR 0076, the suffix +deb12 or +deb13), and nothing near them.
func TestClassifyDebianNames(t *testing.T) {
	ok := map[string]struct {
		version string
		major   int
	}{
		"kingres_0.4.1+pg18-1_amd64.deb":           {"0.4.1", 18},
		"kingres_0.4.1+pg19-2+deb12_amd64.deb":     {"0.4.1", 19},
		"kingres_0.4.1+pg18-1+deb13_amd64.deb":     {"0.4.1", 18},
		"kingres-jit_0.4.1+pg18-1+deb12_amd64.deb": {"0.4.1", 18},
		"kingres-plpython_0.4.1+pg19-1_amd64.deb":  {"0.4.1", 19},
		"kingres-dev_0.4.1+pg18-3+deb13_amd64.deb": {"0.4.1", 18},
	}
	for name, w := range ok {
		kind, v, mj := classify(name)
		if kind != "package" || v != w.version || mj != w.major {
			t.Errorf("%s: %q %q %d", name, kind, v, mj)
		}
	}
	for _, name := range []string{
		"kingres_0.4.1+pg18-1+deb_amd64.deb",
		"kingres_0.4.1+pg18-1+deb0_amd64.deb",
		"kingres_0.4.1+pg18-1~deb12_amd64.deb",
		"kingres_0.4.1+pg18-1+deb12+deb13_amd64.deb",
		"kingres_0.4.1+pg18-1+deb1234_amd64.deb",
		"kingres_0.4.1+pg18-1+ubuntu_amd64.deb",
	} {
		if kind, _, _ := classify(name); kind != "" {
			t.Errorf("%s was taken as a %s", name, kind)
		}
	}
}
