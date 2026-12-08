// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package config

import "testing"

func TestCheckNotaryAPIAllowsPlainHTTPOnlyOnTheLoopback(t *testing.T) {
	for _, ok := range []string{"http://127.0.0.1:26658", "http://localhost:1", "http://[::1]:1", "https://notary.example:443"} {
		if err := checkNotaryAPI(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "127.0.0.1:1", "http://notary.example:26658", "http://10.0.0.5:26658", "http://127.0.0.1", "http://u@127.0.0.1:1", "ftp://127.0.0.1:1"} {
		if err := checkNotaryAPI(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
