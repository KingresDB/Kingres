// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgstore

import "testing"

func TestVerificationStateOfTheLastRun(t *testing.T) {
	id := int64(7)
	other := int64(8)
	cases := []struct {
		name       string
		state      string
		last       *int64
		failed, un []int64
		want       string
	}{
		{"clean", "clean", &id, nil, nil, "passed"},
		{"clean, no link known", "clean", nil, nil, nil, "passed"},
		{"extension says problems", "problems", &id, nil, nil, "failed"},
		{"clean but the digest check failed", "clean", &id, []int64{7}, nil, "failed"},
		{"another run failed its digest", "clean", &id, []int64{8}, nil, "passed"},
		{"clean but its task is not finished", "clean", &id, nil, []int64{7}, "running"},
		{"another run is unfinished", "clean", &id, nil, []int64{8}, "passed"},
		{"unfinished beats failed", "clean", &other, []int64{8}, []int64{8}, "running"},
	}
	for _, c := range cases {
		if got := verificationStateOf(c.state, c.last, c.failed, c.un); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
