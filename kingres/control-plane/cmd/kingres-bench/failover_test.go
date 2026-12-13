// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"sort"
	"strings"
	"testing"
)

func TestLbHostsGivesOneStringPerHostWithoutTheLibpqParameter(t *testing.T) {
	in := "postgresql://kingresd@a:5432,b:5432,c:5432/bench?sslmode=require&load_balance_hosts=random"
	for i := 0; i < 20; i++ {
		out := lbHosts(in)
		if len(out) != 3 {
			t.Fatalf("want 3 strings, got %v", out)
		}
		var hosts []string
		for _, s := range out {
			if strings.Contains(s, "load_balance_hosts") || !strings.HasSuffix(s, "/bench?sslmode=require") || !strings.HasPrefix(s, "postgresql://kingresd@") {
				t.Fatalf("bad string %s", s)
			}
			hosts = append(hosts, strings.TrimSuffix(strings.TrimPrefix(s, "postgresql://kingresd@"), "/bench?sslmode=require"))
		}
		sort.Strings(hosts)
		if strings.Join(hosts, ",") != "a:5432,b:5432,c:5432" {
			t.Fatalf("hosts changed: %v", hosts)
		}
	}
	if got := lbHosts("postgresql://u@a:5432/d?sslmode=require"); len(got) != 1 || got[0] != "postgresql://u@a:5432/d?sslmode=require" {
		t.Fatalf("a single host must not change: %v", got)
	}
}
