// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"flag"
	"testing"
)

// A --limit that was given is sent as given, so that the server refuses 0 instead of the command answering as if there were no limit.
func TestALimitOfZeroIsSent(t *testing.T) {
	spec := Spec{Name: "x list", Op: "listWarmupDatabases", Paged: true}
	for _, c := range []struct {
		args []string
		want string
	}{{nil, ""}, {[]string{"--limit", "0"}, "0"}, {[]string{"--limit", "7"}, "7"}} {
		fs := flag.NewFlagSet("x", flag.ContinueOnError)
		b := spec.bind(fs)
		if err := fs.Parse(c.args); err != nil {
			t.Fatal(err)
		}
		req, err := b.request(&Ctx{App: &App{}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := req.Query.Get("limit"); got != c.want || req.Query.Has("limit") != (c.want != "") {
			t.Errorf("%v: limit %q, want %q", c.args, got, c.want)
		}
	}
}
